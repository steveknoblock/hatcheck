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
	if req.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if vr.Principal == "" {
		http.Error(w, "missing user identity", http.StatusUnauthorized)
		return
	}

	q := req.URL.Query()
	dry := q.Get("dry_run") == "1" || q.Get("dry_run") == "true"

	var lines []restore.Line
	sc := bufio.NewScanner(http.MaxBytesReader(w, req.Body, restoreMaxBody))
	sc.Buffer(make([]byte, 64<<10), restore.MaxObjectBytes*2)
	for sc.Scan() {
		raw := strings.TrimSpace(sc.Text())
		if raw == "" {
			continue
		}
		if len(lines) >= restoreMaxLines {
			http.Error(w, fmt.Sprintf("at most %d lines per request", restoreMaxLines), http.StatusBadRequest)
			return
		}
		var l restore.Line
		if err := json.Unmarshal([]byte(raw), &l); err != nil {
			http.Error(w, fmt.Sprintf("line %d is not valid JSON", len(lines)+1), http.StatusBadRequest)
			return
		}
		lines = append(lines, l)
	}
	if err := sc.Err(); err != nil {
		http.Error(w, "could not read the request body (too large?)", http.StatusBadRequest)
		return
	}

	if !rl.chargeN(w, vr, len(lines)) {
		return
	}

	res, err := restore.Apply(meta, store, lines, restore.Options{
		Principal: vr.Principal,
		DryRun:    dry,
		OwnsName:  func(label string) bool { return ownsName(vr.Principal, label) },
		Continues: q["continues"],
		Toggles:   q["toggles"],
	})
	switch {
	case errors.Is(err, restore.ErrWrongAccount):
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	case errors.Is(err, restore.ErrBadBackup):
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	case err != nil:
		http.Error(w, "restore failed: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(res)
}
