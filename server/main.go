package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/steveknoblock/hatcheck/internal/auth"
	"github.com/steveknoblock/hatcheck/internal/cas"
	"github.com/steveknoblock/hatcheck/internal/metadata"
	"github.com/steveknoblock/hatcheck/internal/share"
)

// Perm constants define the operations a capability may authorize.
const (
	PermRead  = "read"
	PermWrite = "write"
	PermAdmin = "admin"
)

// resolveEmail returns email if non-empty, otherwise backfills it from the
// principal's own capability history. RequireAuth only populates Email when
// Stytch's session validation takes its remote path (see
// internal/auth.ValidateSessionJWT) — the fast local-JWT path it uses for
// most requests has no user record to read email from, so most
// write-capability issuance would otherwise carry no email at all even
// though the same principal's login-issued read capability does (login
// always calls Stytch's remote AuthenticateMagicLink). Email carries no
// authority here regardless — this is purely a display-field backfill and
// changes nothing about who is allowed to do what.
func resolveEmail(meta *metadata.Store, principal, email string) string {
	if email != "" || principal == "" {
		return email
	}
	caps := meta.CapabilitiesForPrincipal(principal)
	for i := len(caps) - 1; i >= 0; i-- {
		if caps[i].Email != "" {
			return caps[i].Email
		}
	}
	return ""
}

// stashAndIssue stores content in the CAS, records it in the metadata log,
// issues a bound write capability for the resulting hash tied to the
// creating principal, and returns both the hash and the capability.
// It is the single point of ownership establishment for all creation operations.
func stashAndIssue(
	store *cas.Store,
	meta *metadata.Store,
	key []byte,
	content string,
	principal string,
	email string,
	expiry time.Duration,
	appendMeta func(hash string) error,
) (string, metadata.CapabilityPayload, error) {
	hash, err := store.Stash(content)
	if err != nil {
		return "", metadata.CapabilityPayload{}, fmt.Errorf("failed to stash content: %w", err)
	}

	// Content the log does not mention has no tags, name or relation, so a
	// save that cannot be recorded is a failed save.
	if err := appendMeta(hash); err != nil {
		return "", metadata.CapabilityPayload{}, fmt.Errorf("failed to record %s: %w", hash, err)
	}

	email = resolveEmail(meta, principal, email)

	expires := time.Now().UTC().Add(expiry)
	cap := metadata.SignCapability(key, hash, PermWrite, principal, email, expires)
	if err := meta.AppendCapability(cap); err != nil {
		log.Printf("warning: failed to record capability for %s: %v", hash, err)
	}

	return hash, cap, nil
}

// stashResponse is the JSON shape returned by all creation endpoints.
type stashResponse struct {
	Hash       string                     `json:"hash"`
	Capability metadata.CapabilityPayload `json:"capability"`
}

func stashHandler(w http.ResponseWriter, req *http.Request, store *cas.Store, meta *metadata.Store, key []byte, cfg Config, vr VerifiedRequest) {
	if req.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	body, err := io.ReadAll(req.Body)
	if err != nil {
		http.Error(w, "failed to read request body", http.StatusBadRequest)
		return
	}
	defer req.Body.Close()

	content := string(body)

	hash, cap, err := stashAndIssue(store, meta, key, content, vr.Principal, vr.Email, cfg.CapabilityExpiry,
		func(hash string) error {
			return meta.AppendStashAs(vr.Principal, hash, len(body), content)
		},
	)
	if err != nil {
		log.Printf("stash error: %v", err)
		http.Error(w, "failed to stash content", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(stashResponse{Hash: hash, Capability: cap})
}

func fetchHandler(w http.ResponseWriter, req *http.Request, store *cas.Store, vr VerifiedRequest) {
	if req.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	hash := req.URL.Query().Get("hash")
	if hash == "" {
		http.Error(w, "missing hash parameter", http.StatusBadRequest)
		return
	}
	if !cas.ValidHash(hash) {
		http.Error(w, "hash must be 64 lowercase hex characters", http.StatusBadRequest)
		return
	}

	// Verify the capability covers the requested hash.
	// A wildcard hash "*" grants access to all objects.
	if vr.Capability.Hash != "*" && vr.Capability.Hash != hash {
		http.Error(w, "capability does not cover this object", http.StatusForbidden)
		return
	}

	data, err := store.Fetch(hash)
	if err != nil {
		http.Error(w, "content not found", http.StatusNotFound)
		return
	}

	w.WriteHeader(http.StatusOK)
	fmt.Fprintf(w, "%s\n", data)
}

func listHandler(w http.ResponseWriter, req *http.Request, store *cas.Store, meta *metadata.Store, vr VerifiedRequest) {
	if req.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	hashes, err := store.List()
	if err != nil {
		http.Error(w, "failed to list objects", http.StatusInternalServerError)
		return
	}

	if hashes == nil {
		hashes = []string{}
	}

	type hashWithTags struct {
		Hash string   `json:"hash"`
		Tags []string `json:"tags"`
	}

	result := make([]hashWithTags, len(hashes))
	for i, hash := range hashes {
		result[i] = hashWithTags{
			Hash: hash,
			Tags: meta.TagsForHash(hash),
		}
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(result)
}

func queryHandler(w http.ResponseWriter, req *http.Request, meta *metadata.Store, vr VerifiedRequest) {
	if req.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	indexName := req.URL.Query().Get("index")
	key := req.URL.Query().Get("key")

	if indexName == "" || key == "" {
		http.Error(w, "missing index or key parameter", http.StatusBadRequest)
		return
	}

	hashes := meta.Query(indexName, key)
	// own=1 leaves out content that only arrived through an import or share.
	if req.URL.Query().Get("own") == "1" {
		own := make([]string, 0, len(hashes))
		for _, h := range hashes {
			if meta.OriginOf(h) == "" {
				own = append(own, h)
			}
		}
		hashes = own
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(hashes)
}

// namespacesHandler returns all unique namespace prefixes in the name index.
// GET /namespaces
func namespacesHandler(w http.ResponseWriter, req *http.Request, meta *metadata.Store, vr VerifiedRequest) {
	if req.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	namespaces := meta.Namespaces()
	if namespaces == nil {
		namespaces = []string{}
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(namespaces)
}

// namesHandler returns all Names in a namespace with the prefix stripped.
// GET /names?namespace=bob
func namesHandler(w http.ResponseWriter, req *http.Request, meta *metadata.Store, vr VerifiedRequest) {
	if req.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	namespace := req.URL.Query().Get("namespace")
	if namespace == "" {
		http.Error(w, "missing namespace parameter", http.StatusBadRequest)
		return
	}

	names := meta.NamesInNamespace(namespace)

	// Enrich each entry with its target's kind (stash/collection/relation)
	// so the client can tell what a name points to — e.g. show a
	// Collection with a different icon than a plain document — without
	// fetching and parsing every single one's content just to find out.
	type nameWithKind struct {
		Label string `json:"label"`
		Hash  string `json:"hash"`
		Kind  string `json:"kind,omitempty"`
		// Origin is set if the name was last changed by an import or share.
		Origin string `json:"origin,omitempty"`
	}
	result := make([]nameWithKind, len(names))
	for i, n := range names {
		result[i] = nameWithKind{
			Label:  n.Label,
			Hash:   n.Hash,
			Kind:   meta.KindOf(n.Hash),
			Origin: n.Origin,
		}
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(result)
}

// nameHandler creates or updates a Name in the metadata store.
// POST /name?label=my-document&hash=a1b2c3&namespace=bob
func nameHandler(w http.ResponseWriter, req *http.Request, meta *metadata.Store, vr VerifiedRequest) {
	if req.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	namespace := req.URL.Query().Get("namespace")
	label := req.URL.Query().Get("label")
	hash := req.URL.Query().Get("hash")

	if namespace == "" || label == "" || hash == "" {
		http.Error(w, "missing namespace, label, or hash parameter", http.StatusBadRequest)
		return
	}
	if !cas.ValidHash(hash) {
		http.Error(w, "hash must be 64 lowercase hex characters", http.StatusBadRequest)
		return
	}

	// Verify the capability covers the named hash.
	// A wildcard hash "*" grants access to all objects.
	if vr.Capability.Hash != "*" && vr.Capability.Hash != hash {
		http.Error(w, "capability does not cover this object", http.StatusForbidden)
		return
	}

	fullLabel := namespace + "/" + label

	// Having a write capability for the content is not enough: the name
	// itself must be the caller's own (see name_ownership.go), or the
	// caller must be an admin.
	if !mayChangeName(vr, fullLabel) {
		log.Printf("refused name change by %s: %s", vr.Principal, fullLabel)
		http.Error(w, "you may change only names under "+vr.Principal+"/ (admins may change any)", http.StatusForbidden)
		return
	}

	// Try to create the name. If it already exists, update it instead.
	err := meta.AppendNameCreateAs(vr.Principal, fullLabel, hash)
	if err != nil {
		err = meta.AppendNameUpdateAs(vr.Principal, fullLabel, hash)
	}
	if err != nil {
		http.Error(w, "failed to record name: "+err.Error(), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
	fmt.Fprintf(w, "%s -> %s\n", fullLabel, hash)
}

// collectionHandler stores a JSON array of hashes as a CAS object,
// records it in metadata, issues a write capability, and returns both.
// POST /collection — body is a JSON array of hashes
func collectionHandler(w http.ResponseWriter, req *http.Request, store *cas.Store, meta *metadata.Store, key []byte, cfg Config, vr VerifiedRequest) {
	if req.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	body, err := io.ReadAll(req.Body)
	if err != nil {
		http.Error(w, "failed to read request body", http.StatusBadRequest)
		return
	}
	defer req.Body.Close()

	var hashes []string
	if err := json.Unmarshal(body, &hashes); err != nil {
		http.Error(w, "body must be a JSON array of hash strings", http.StatusBadRequest)
		return
	}
	for _, h := range hashes {
		if !cas.ValidHash(h) {
			http.Error(w, "body must be a JSON array of hashes, each 64 lowercase hex characters", http.StatusBadRequest)
			return
		}
	}

	content := string(body)

	hash, cap, err := stashAndIssue(store, meta, key, content, vr.Principal, vr.Email, cfg.CapabilityExpiry,
		func(hash string) error {
			return meta.AppendCollectionAs(vr.Principal, hash, hashes)
		},
	)
	if err != nil {
		log.Printf("collection error: %v", err)
		http.Error(w, "failed to store collection", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(stashResponse{Hash: hash, Capability: cap})
}

// relationHandler stores a typed link between two hashes as a CAS object,
// records it in metadata, issues a write capability, and returns both.
// POST /relation — body is JSON {"from":"<hash>","rel":"<type>","to":"<hash>"}
func relationHandler(w http.ResponseWriter, req *http.Request, store *cas.Store, meta *metadata.Store, key []byte, cfg Config, vr VerifiedRequest) {
	if req.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	body, err := io.ReadAll(req.Body)
	if err != nil {
		http.Error(w, "failed to read request body", http.StatusBadRequest)
		return
	}
	defer req.Body.Close()

	var rel metadata.RelationPayload
	if err := json.Unmarshal(body, &rel); err != nil {
		http.Error(w, `body must be JSON: {"from":"<hash>","rel":"<type>","to":"<hash>"}`, http.StatusBadRequest)
		return
	}

	if rel.From == "" || rel.Rel == "" || rel.To == "" {
		http.Error(w, "from, rel, and to are all required", http.StatusBadRequest)
		return
	}

	content := string(body)

	hash, cap, err := stashAndIssue(store, meta, key, content, vr.Principal, vr.Email, cfg.CapabilityExpiry,
		func(hash string) error {
			return meta.AppendRelationAs(vr.Principal, hash, rel.From, rel.Rel, rel.To)
		},
	)
	if err != nil {
		log.Printf("relation error: %v", err)
		http.Error(w, "failed to store relation", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(stashResponse{Hash: hash, Capability: cap})
}

// relationsHandler returns relations, in one of two forms.
//
// GET /relations?hash=<hash>
//
//	every relation with hash on either end, as {"outgoing":[...],"incoming":[...]}.
//
// GET /relations?rel=<predicate>
//
//	every relation in the whole log with that predicate, in the order they were
//	recorded, as {"relations":[...]}. This lets a caller read a predicate-wide
//	set (e.g. all "archived" posts) in one request instead of one per hash.
//
// If both are given, the hash form is returned with each side filtered to
// that predicate.
func relationsHandler(w http.ResponseWriter, req *http.Request, meta *metadata.Store, vr VerifiedRequest) {
	if req.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	hash := req.URL.Query().Get("hash")
	rel := req.URL.Query().Get("rel")
	if hash == "" && rel == "" {
		http.Error(w, "missing hash or rel parameter", http.StatusBadRequest)
		return
	}

	if hash == "" {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(struct {
			Relations []metadata.RelationPayload `json:"relations"`
		}{Relations: meta.RelationsByPredicate(rel)})
		return
	}

	outgoing, incoming := meta.RelationsForHash(hash)
	if rel != "" {
		outgoing = filterByPredicate(outgoing, rel)
		incoming = filterByPredicate(incoming, rel)
	}

	if outgoing == nil {
		outgoing = []metadata.RelationPayload{}
	}
	if incoming == nil {
		incoming = []metadata.RelationPayload{}
	}

	type relationsResponse struct {
		Outgoing []metadata.RelationPayload `json:"outgoing"`
		Incoming []metadata.RelationPayload `json:"incoming"`
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(relationsResponse{
		Outgoing: outgoing,
		Incoming: incoming,
	})
}

// filterByPredicate returns the relations in rels whose predicate is rel,
// preserving order. It builds a new slice rather than filtering in place,
// because rels may alias the relation index's own storage.
func filterByPredicate(rels []metadata.RelationPayload, rel string) []metadata.RelationPayload {
	out := make([]metadata.RelationPayload, 0, len(rels))
	for _, r := range rels {
		if r.Rel == rel {
			out = append(out, r)
		}
	}
	return out
}

// objectMetaHandler returns per-hash metadata not otherwise available in a
// single call: tags, creation timestamp, and kind. Added for the relations
// treemap, which needs this for every direct neighbor of whatever object
// is currently open — bundling it into one endpoint avoids three separate
// round trips (tags, /query?index=created, /query?index=kind) per neighbor.
// GET /object-meta?hash=<hash>
func objectMetaHandler(w http.ResponseWriter, req *http.Request, meta *metadata.Store, vr VerifiedRequest) {
	if req.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	hash := req.URL.Query().Get("hash")
	if hash == "" {
		http.Error(w, "missing hash parameter", http.StatusBadRequest)
		return
	}

	tags := meta.TagsForHash(hash)
	if tags == nil {
		tags = []string{}
	}

	type objectMetaResponse struct {
		Tags    []string  `json:"tags"`
		Created time.Time `json:"created"`
		Kind    string    `json:"kind"`
		// Origin is the source the content was imported from, or empty if
		// it was made here (see metadata.Entry.Origin).
		Origin string `json:"origin,omitempty"`
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(objectMetaResponse{
		Tags:    tags,
		Created: meta.CreatedAt(hash),
		Kind:    meta.KindOf(hash),
		Origin:  meta.OriginOf(hash),
	})
}

// tagsHandler returns all known tag keys from the tag index.
// GET /tags
func tagsHandler(w http.ResponseWriter, req *http.Request, meta *metadata.Store, vr VerifiedRequest) {
	if req.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	tags := meta.AllTags()
	if tags == nil {
		tags = []string{}
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(tags)
}

// datesHandler returns all dates that have at least one stash entry,
// most-recent-first. Used to populate the date-browsing view in the UI —
// selecting one of these dates and querying /query?index=date&key=<date>
// is how content gets found by when it was stashed rather than by name.
// GET /dates
func datesHandler(w http.ResponseWriter, req *http.Request, meta *metadata.Store, vr VerifiedRequest) {
	if req.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	dates := meta.AllDates()
	if dates == nil {
		dates = []string{}
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(dates)
}

// exportHandler streams a tar.gz archive to the client.
// GET /export?source=bob
// GET /export?source=bob&name=my-document
// GET /export?source=bob&namespace=bob
// name and namespace are mutually exclusive; specifying both is an error.
func exportHandler(w http.ResponseWriter, req *http.Request, objPath, metaPath string, vr VerifiedRequest) {
	if req.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	source := req.URL.Query().Get("source")
	name := req.URL.Query().Get("name")
	namespace := req.URL.Query().Get("namespace")

	if source == "" {
		http.Error(w, "missing source parameter", http.StatusBadRequest)
		return
	}
	if name != "" && namespace != "" {
		http.Error(w, "name and namespace are mutually exclusive", http.StatusBadRequest)
		return
	}
	// With neither, the archive is the whole store and its whole log, which
	// holds signed capability tokens and role assignments. Reading content
	// is open to every user; those are not.
	if name == "" && namespace == "" && vr.Capability.Perm != PermAdmin {
		http.Error(w, "a full export needs an admin capability; give name= or namespace= to export part of the store", http.StatusForbidden)
		return
	}

	tmp, err := os.CreateTemp("", "hatcheck-export-*.tar.gz")
	if err != nil {
		http.Error(w, "failed to create temp file", http.StatusInternalServerError)
		return
	}
	defer os.Remove(tmp.Name())
	tmp.Close()

	if err := share.Export(objPath, metaPath, source, name, namespace, tmp.Name()); err != nil {
		http.Error(w, "export failed: "+err.Error(), http.StatusInternalServerError)
		return
	}

	filename := source + ".tar.gz"
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", "attachment; filename=\""+filename+"\"")
	http.ServeFile(w, req, tmp.Name())
}

// importHandler accepts a tar.gz archive as the request body and imports it.
// POST /import
func importHandler(w http.ResponseWriter, req *http.Request, objPath, metaPath string, vr VerifiedRequest) {
	if req.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	if vr.Principal == "" {
		http.Error(w, "missing user identity", http.StatusUnauthorized)
		return
	}

	tmp, err := os.CreateTemp("", "hatcheck-import-*.tar.gz")
	if err != nil {
		http.Error(w, "failed to create temp file", http.StatusInternalServerError)
		return
	}
	defer os.Remove(tmp.Name())

	if _, err := io.Copy(tmp, req.Body); err != nil {
		tmp.Close()
		http.Error(w, "failed to read upload", http.StatusBadRequest)
		return
	}
	tmp.Close()

	// An import over HTTP is made by a signed-in user, so it can only add
	// content, under that user's own name prefix, recorded as theirs. The
	// route does not check for an admin capability, so every caller is
	// treated this way; an administrator restoring everything uses the
	// command line, which has no such limits.
	opts := share.ImportOptions{
		Owner:       vr.Principal,
		NamePrefix:  vr.Principal + "/",
		ContentOnly: true,
	}
	if err := share.ImportWith(tmp.Name(), objPath, metaPath, opts); err != nil {
		http.Error(w, "import failed: "+err.Error(), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
	fmt.Fprintln(w, "import successful")
}

// issueHandler creates and signs a new capability for the given principal,
// records it in the log, and returns the serialized CapabilityPayload to the
// caller. Only principals with PermAdmin may issue capabilities.
// POST /capability?hash=<hash>&perm=<perm>&principal=<principal>&expires=<RFC3339>
func issueHandler(w http.ResponseWriter, req *http.Request, key []byte, meta *metadata.Store, vr VerifiedRequest) {
	if req.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	hash := req.URL.Query().Get("hash")
	perm := req.URL.Query().Get("perm")
	principal := req.URL.Query().Get("principal")
	expiresStr := req.URL.Query().Get("expires")
	email := req.URL.Query().Get("email") // optional — empty if user has not opted in

	if hash == "" || perm == "" || principal == "" || expiresStr == "" {
		http.Error(w, "missing required parameter: hash, perm, principal, expires", http.StatusBadRequest)
		return
	}

	// Validate perm is a known value.
	// Admin capabilities can only be issued via the bootstrap token (no
	// capability present in the request). Regular issuance is limited to
	// read or write to prevent privilege escalation.
	if perm != PermRead && perm != PermWrite {
		if perm == PermAdmin && vr.Capability.ID == "" {
			// Bootstrap path — admin issuance permitted.
		} else {
			http.Error(w, "perm must be read or write", http.StatusBadRequest)
			return
		}
	}

	expires, err := time.Parse(time.RFC3339, expiresStr)
	if err != nil {
		http.Error(w, "expires must be in RFC3339 format", http.StatusBadRequest)
		return
	}

	if expires.Before(time.Now().UTC()) {
		http.Error(w, "expires must be in the future", http.StatusBadRequest)
		return
	}

	cap := metadata.SignCapability(key, hash, perm, principal, email, expires)

	if err := meta.AppendCapability(cap); err != nil {
		http.Error(w, "failed to record capability: "+err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(cap)
}

// revokeHandler records the revocation of a capability and updates the live
// revocation index. The capability ID is required; reason is optional.
// POST /capability/revoke?id=<capability-id>&reason=<reason>
func revokeHandler(w http.ResponseWriter, req *http.Request, meta *metadata.Store, revoked *metadata.RevokedSet, vr VerifiedRequest) {
	if req.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	id := req.URL.Query().Get("id")
	if id == "" {
		http.Error(w, "missing id parameter", http.StatusBadRequest)
		return
	}

	reason := req.URL.Query().Get("reason")

	if err := meta.AppendCapabilityRevoke(id, reason, revoked); err != nil {
		http.Error(w, "failed to record revocation: "+err.Error(), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
	fmt.Fprintf(w, "capability %s revoked\n", id)
}

func main() {
	logBuildInfo()
	cfg := LoadConfig()

	// Initialise the CAS with a SHA-256 hash function.
	store, err := cas.New(cfg.ObjPath, func(content string) string {
		sum := sha256.Sum256([]byte(content))
		return hex.EncodeToString(sum[:])
	})
	if err != nil {
		log.Fatalf("failed to initialise object store: %v", err)
	}

	// The pure data indexes come from one shared list; the server adds the
	// access-control indexes (capabilities and roles) on top of it.
	indexes := append(metadata.DefaultIndexes(),
		metadata.NewCapabilityIndex(),
		metadata.NewRoleIndex(),
	)
	meta, err := metadata.New(cfg.MetaPath, indexes...)
	if err != nil {
		log.Fatalf("failed to load metadata store: %v", err)
	}

	// Build revocation index from log at startup.
	revoked := metadata.NewRevokedSet()
	if err := meta.BuildRevokedSet(revoked); err != nil {
		log.Fatalf("failed to build revocation index: %v", err)
	}

	cm := &CapabilityMiddleware{
		Key:            cfg.SigningKey,
		Revoked:        revoked,
		BootstrapToken: cfg.BootstrapToken,
	}

	// Initialise the Stytch auth client.
	authClient, err := auth.NewClient()
	if err != nil {
		log.Fatalf("failed to initialise auth client: %v", err)
	}

	am := &AuthMiddleware{Client: authClient, Allowed: cfg.AllowedUsers, Apps: cfg.AppKeys}
	rl := NewRateLimiters(cfg)

	registerRoutes(store, meta, am, cm, rl, authClient, cfg)

	log.Println("starting server on :8090")
	if err := http.ListenAndServe(":8090", nil); err != nil {
		log.Fatal(err)
	}
}
