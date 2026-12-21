package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/steveknoblock/hatcheck/internal/cas"
	"github.com/steveknoblock/hatcheck/internal/metadata"
)

// Bulk reads let a program copy what Hatcheck holds without making one
// request per object: backup, restore, export, and an application loading a
// whole page of posts at once.
//
//	GET  /bulk/log?after=N&limit=M   the metadata log, as NDJSON, from position N
//	POST /bulk/objects               content, date and tags for a list of hashes
//
// Both need only a read capability, like every other read. What differs is
// how much of the log you see: see isAdminRequest and contentOps.

const (
	// bulkLogMaxLimit is the most log entries one request may scan.
	bulkLogMaxLimit = 500
	// bulkObjectsMaxHashes is the most hashes one /bulk/objects request may ask for.
	bulkObjectsMaxHashes = 100
	// bulkObjectsMaxBytes is the most content one /bulk/objects response
	// carries. Hashes that would go past it come back marked "deferred" so
	// the caller asks for them again; the first object is always returned,
	// however large.
	bulkObjectsMaxBytes = 4 << 20
	// bulkRequestMaxBytes limits the size of the POST body.
	bulkRequestMaxBytes = 64 << 10
	// bulkAdminCostFactor makes an admin's bulk read cost this many times
	// as much from the bulk allowance, so a backup runs slower than, and
	// yields to, interactive use.
	bulkAdminCostFactor = 2
)

// contentOps are the log entries an ordinary user may read in bulk: the
// ones that describe content and how it is connected and named. The rest of
// the log is access control. Capability entries hold signed tokens that stay
// valid until they expire, and role entries show who the admins are, so
// neither is ever handed to anyone but an admin.
var contentOps = map[string]bool{
	metadata.OpStash:      true,
	metadata.OpCollection: true,
	metadata.OpRelation:   true,
	metadata.OpNameCreate: true,
	metadata.OpNameUpdate: true,
}

// isAdminRequest reports whether the request was made with an admin
// capability. The bootstrap token does not count: Protect accepts it only on
// admin routes, and the bulk routes are read routes, so an admin who wants a
// full backup presents an admin capability like any other client.
func isAdminRequest(vr VerifiedRequest) bool {
	return vr.Capability.Perm == PermAdmin
}

// bulkLogLine is one log entry as sent by /bulk/log.
type bulkLogLine struct {
	Pos     int             `json:"pos"`
	Op      string          `json:"op"`
	Created time.Time       `json:"created"`
	Owner   string          `json:"owner,omitempty"`
	Origin  string          `json:"origin,omitempty"`
	Payload json.RawMessage `json:"payload"`
}

// bulkLogHandler streams log entries as NDJSON, one per line, in log order.
//
// Query: after (position to start at, default 0) and limit (entries to
// scan, default and maximum 500). Response headers:
//
//	X-Hatcheck-Next   position to pass as after to continue
//	X-Hatcheck-Total  entries in the log now
//
// The reader is done when X-Hatcheck-Next equals X-Hatcheck-Total. Entries
// a non-admin may not see are skipped but still counted by limit and by
// X-Hatcheck-Next, so the cursor means the same thing to everyone and a page
// may hold fewer lines than limit, or none.
func bulkLogHandler(w http.ResponseWriter, req *http.Request, meta *metadata.Store, rl *RateLimitMiddleware, vr VerifiedRequest) {
	if req.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	q := req.URL.Query()
	after, err := intParam(q.Get("after"), 0)
	if err != nil || after < 0 {
		http.Error(w, "after must be a whole number, 0 or more", http.StatusBadRequest)
		return
	}
	limit, err := intParam(q.Get("limit"), bulkLogMaxLimit)
	if err != nil || limit < 1 {
		http.Error(w, "limit must be a whole number, 1 or more", http.StatusBadRequest)
		return
	}
	if limit > bulkLogMaxLimit {
		limit = bulkLogMaxLimit
	}

	admin := isAdminRequest(vr)
	if !rl.chargeN(w, vr, bulkCost(limit, admin)) {
		return
	}

	entries, next, total, ok := meta.EntriesFrom(after, limit)
	if !ok {
		http.Error(w, fmt.Sprintf("after=%d is past the end of the log (%d entries); start again from 0", after, total),
			http.StatusBadRequest)
		return
	}

	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("X-Hatcheck-Next", strconv.Itoa(next))
	w.Header().Set("X-Hatcheck-Total", strconv.Itoa(total))
	enc := json.NewEncoder(w)
	for i, e := range entries {
		if !admin && !contentOps[e.Op] {
			continue
		}
		if err := enc.Encode(bulkLogLine{
			Pos: after + i, Op: e.Op, Created: e.Created, Owner: e.Owner, Origin: e.Origin, Payload: e.Payload,
		}); err != nil {
			return // the client went away; nothing useful left to do
		}
	}
}

// bulkObjectRequest is the body of POST /bulk/objects.
type bulkObjectRequest struct {
	Hashes []string `json:"hashes"`
}

// bulkObject is one result of POST /bulk/objects, one JSON object per line.
type bulkObject struct {
	Hash     string    `json:"hash"`
	Found    bool      `json:"found"`
	Content  string    `json:"content,omitempty"`
	Created  time.Time `json:"created,omitempty"`
	Kind     string    `json:"kind,omitempty"`
	Origin   string    `json:"origin,omitempty"` // source it was imported from; empty if made here
	Tags     []string  `json:"tags"`
	Error    string    `json:"error,omitempty"`    // why it was not returned
	Deferred bool      `json:"deferred,omitempty"` // left out to keep the response small; ask again
}

// bulkObjectsHandler returns content, creation date, kind and tags for a
// list of hashes in one response — what /fetch and /object-meta give for
// one hash, without a round trip for each. Results come back as NDJSON, one
// line per hash, in the order asked.
//
// The same rule as /fetch applies to each hash: a capability for one hash
// covers only that hash. A hash that is not stored, or not allowed, gets a
// line saying so rather than failing the whole request.
func bulkObjectsHandler(w http.ResponseWriter, req *http.Request, store *cas.Store, meta *metadata.Store, rl *RateLimitMiddleware, vr VerifiedRequest) {
	if req.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var body bulkObjectRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, req.Body, bulkRequestMaxBytes))
	if err := dec.Decode(&body); err != nil {
		http.Error(w, "body must be JSON like {\"hashes\":[...]}", http.StatusBadRequest)
		return
	}
	if len(body.Hashes) == 0 {
		http.Error(w, "hashes is empty", http.StatusBadRequest)
		return
	}
	if len(body.Hashes) > bulkObjectsMaxHashes {
		http.Error(w, fmt.Sprintf("at most %d hashes per request", bulkObjectsMaxHashes), http.StatusBadRequest)
		return
	}
	for _, h := range body.Hashes {
		if !cas.ValidHash(h) {
			http.Error(w, "every hash must be 64 lowercase hex characters", http.StatusBadRequest)
			return
		}
	}

	if !rl.chargeN(w, vr, bulkCost(len(body.Hashes), isAdminRequest(vr))) {
		return
	}

	w.Header().Set("Content-Type", "application/x-ndjson")
	enc := json.NewEncoder(w)
	sent := 0
	for i, h := range body.Hashes {
		item := bulkObject{Hash: h, Tags: []string{}}
		switch {
		case vr.Capability.Hash != "*" && vr.Capability.Hash != h:
			item.Error = "capability does not cover this object"
		default:
			content, err := store.Fetch(h)
			if err != nil {
				item.Error = "content not found"
				break
			}
			if sent > 0 && sent+len(content) > bulkObjectsMaxBytes {
				// Too much for one response: defer this and the rest.
				for _, rest := range body.Hashes[i:] {
					enc.Encode(bulkObject{Hash: rest, Tags: []string{}, Deferred: true})
				}
				return
			}
			sent += len(content)
			item.Found = true
			item.Content = content
			item.Created = meta.CreatedAt(h)
			item.Kind = meta.KindOf(h)
			item.Origin = meta.OriginOf(h)
			if tags := meta.TagsForHash(h); tags != nil {
				item.Tags = tags
			}
		}
		if err := enc.Encode(item); err != nil {
			return
		}
	}
}

// bulkCost is what a bulk read costs from the bulk allowance: one unit per
// entry or object asked for, more for an admin.
func bulkCost(n int, admin bool) int {
	if admin {
		return n * bulkAdminCostFactor
	}
	return n
}

func intParam(s string, def int) (int, error) {
	if s == "" {
		return def, nil
	}
	return strconv.Atoi(s)
}
