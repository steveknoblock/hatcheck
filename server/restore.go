package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/steveknoblock/hatcheck/internal/cas"
	"github.com/steveknoblock/hatcheck/internal/metadata"
	"github.com/steveknoblock/hatcheck/internal/restore"
	"github.com/steveknoblock/hatcheck/internal/share"
)

const (
	// restoreMaxLines is the most lines (header included) one request may hold.
	restoreMaxLines = 500
	// restoreMaxBody bounds one request's body.
	restoreMaxBody = 24 << 20
)

// restoreHandler puts a user's own backup back, a batch at a time.
//
//	POST /restore[?dry_run=1][&continues=<predicate>]...[&toggles=<predicate>]...
//
// The body is NDJSON: a header line naming the account the backup was made
// under, then object lines and entry lines (see internal/restore and
// restore.md). A whole restore is many requests, each starting with the
// header, because a session lasts only minutes and a backup can hold tens of
// thousands of objects. dry_run reports what would happen and writes nothing.
//
// Anyone signed in may restore, but only their own backup, into their own
// area (see restore.Apply). It is charged to the Bulk allowance by the number
// of lines, and to the Write allowance as a request.
func restoreHandler(w http.ResponseWriter, req *http.Request, store *cas.Store, meta *metadata.Store, rl *RateLimitMiddleware, vr VerifiedRequest) {
	lines, dry, ok := readBackupRequest(w, req, rl, vr)
	if !ok {
		return
	}
	q := req.URL.Query()
	res, err := restore.Apply(meta, store, lines, restore.Options{
		Principal: vr.Principal,
		DryRun:    dry,
		OwnsName:  func(label string) bool { return ownsName(vr.Principal, label) },
		Continues: q["continues"],
		Toggles:   q["toggles"],
	})
	writeBackupResult(w, "restore", res, err)
}

// importBackupHandler brings in somebody else's backup file, a batch at a
// time, kept apart from the signed-in user's own data.
//
//	POST /import/backup?from=<sender name>[&dry_run=1]
//
// The body, the limits and the cost are those of /restore; see restore.md and
// restore.Import. Anyone signed in may import.
func importBackupHandler(w http.ResponseWriter, req *http.Request, store *cas.Store, meta *metadata.Store, rl *RateLimitMiddleware, vr VerifiedRequest) {
	from := req.URL.Query().Get("from")
	// The same characters an archive's source may use, and not only dots.
	if from != share.CleanOrigin(from) || strings.Trim(from, ".") == "" {
		http.Error(w, "from must name the sender using letters, digits, '.', '_' or '-' (at most 64)", http.StatusBadRequest)
		return
	}
	lines, dry, ok := readBackupRequest(w, req, rl, vr)
	if !ok {
		return
	}
	res, err := restore.Import(meta, store, lines, restore.ImportOptions{
		Principal: vr.Principal,
		From:      from,
		DryRun:    dry,
	})
	writeBackupResult(w, "import", res, err)
}

// readBackupRequest checks a /restore or /import/backup request, reads its
// lines and charges for them. It has answered the request if ok is false.
func readBackupRequest(w http.ResponseWriter, req *http.Request, rl *RateLimitMiddleware, vr VerifiedRequest) (lines []restore.Line, dry, ok bool) {
	if req.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return nil, false, false
	}
	if vr.Principal == "" {
		http.Error(w, "missing user identity", http.StatusUnauthorized)
		return nil, false, false
	}

	q := req.URL.Query()
	dry = q.Get("dry_run") == "1" || q.Get("dry_run") == "true"

	sc := bufio.NewScanner(http.MaxBytesReader(w, req.Body, restoreMaxBody))
	sc.Buffer(make([]byte, 64<<10), restore.MaxObjectBytes*2)
	for sc.Scan() {
		raw := strings.TrimSpace(sc.Text())
		if raw == "" {
			continue
		}
		if len(lines) >= restoreMaxLines {
			http.Error(w, fmt.Sprintf("at most %d lines per request", restoreMaxLines), http.StatusBadRequest)
			return nil, false, false
		}
		var l restore.Line
		if err := json.Unmarshal([]byte(raw), &l); err != nil {
			http.Error(w, fmt.Sprintf("line %d is not valid JSON", len(lines)+1), http.StatusBadRequest)
			return nil, false, false
		}
		lines = append(lines, l)
	}
	if err := sc.Err(); err != nil {
		http.Error(w, "could not read the request body (too large?)", http.StatusBadRequest)
		return nil, false, false
	}

	if !rl.chargeN(w, vr, len(lines)) {
		return nil, false, false
	}
	return lines, dry, true
}

// writeBackupResult answers with what restore or import did.
func writeBackupResult(w http.ResponseWriter, what string, res *restore.Result, err error) {
	switch {
	case errors.Is(err, restore.ErrWrongAccount):
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	case errors.Is(err, restore.ErrNameInUse):
		http.Error(w, err.Error(), http.StatusConflict)
		return
	case errors.Is(err, restore.ErrBadBackup):
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	case err != nil:
		http.Error(w, what+" failed: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(res)
}
