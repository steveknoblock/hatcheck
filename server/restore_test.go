package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/steveknoblock/hatcheck/internal/cas"
	"github.com/steveknoblock/hatcheck/internal/metadata"
	"github.com/steveknoblock/hatcheck/internal/restore"
)

func restoreBody(t *testing.T, lines ...restore.Line) string {
	t.Helper()
	var b strings.Builder
	for _, l := range lines {
		j, err := json.Marshal(l)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(j)
		b.WriteByte('\n')
	}
	return b.String()
}

func doRestore(store *cas.Store, meta *metadata.Store, rl *RateLimitMiddleware, vr VerifiedRequest, query, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	restoreHandler(w, httptest.NewRequest(http.MethodPost, "/restore"+query, strings.NewReader(body)), store, meta, rl, vr)
	return w
}

func restoreFixture(t *testing.T, user string) []restore.Line {
	content := "restored post"
	h := hashOfString(content)
	p, _ := json.Marshal(metadata.StashPayload{Hash: h, Size: len(content), Tags: []string{"ideas"}})
	n, _ := json.Marshal(metadata.NamePayload{Label: user + "/deep/notebook/ideas", Hash: h})
	at := time.Date(2019, 3, 4, 5, 6, 7, 0, time.UTC)
	return []restore.Line{
		{Kind: restore.KindHeader, Format: restore.Format, Version: restore.Version, User: user},
		{Kind: restore.KindObject, Hash: h, Content: content},
		{Kind: restore.KindEntry, Entry: &metadata.Entry{Op: metadata.OpStash, Created: at, Owner: user, Payload: p}},
		{Kind: restore.KindEntry, Entry: &metadata.Entry{Op: metadata.OpNameCreate, Created: at, Owner: user, Payload: n}},
	}
}

func TestRestoreHandlerRoundTrip(t *testing.T) {
	store, _, _, meta := newTestEnv(t)
	vr := VerifiedRequest{Principal: "test-user"}
	body := restoreBody(t, restoreFixture(t, "test-user")...)

	// Preview first: reports, writes nothing.
	w := doRestore(store, meta, bigPool(), vr, "?dry_run=1", body)
	if w.Code != http.StatusOK {
		t.Fatalf("dry run: %d %s", w.Code, w.Body.String())
	}
	var res restore.Result
	json.Unmarshal(w.Body.Bytes(), &res)
	if !res.DryRun || res.Objects.Added != 1 || res.Entries.Added != 1 || res.Names.Added != 1 {
		t.Errorf("dry run: %+v", res)
	}
	if len(meta.Log) != 0 {
		t.Fatal("a dry run wrote to the log")
	}

	w = doRestore(store, meta, bigPool(), vr, "", body)
	if w.Code != http.StatusOK {
		t.Fatalf("restore: %d %s", w.Code, w.Body.String())
	}
	if got := meta.CreatedAt(hashOfString("restored post")); got.Year() != 2019 {
		t.Errorf("original date lost: %v", got)
	}
	n := len(meta.Log)

	// Running it again adds nothing.
	doRestore(store, meta, bigPool(), vr, "", body)
	if len(meta.Log) != n {
		t.Errorf("second restore grew the log from %d to %d", n, len(meta.Log))
	}
}

func TestRestoreHandlerRefusesAnotherAccountsBackup(t *testing.T) {
	store, _, _, meta := newTestEnv(t)
	body := restoreBody(t, restoreFixture(t, "someone-else")...)
	w := doRestore(store, meta, bigPool(), VerifiedRequest{Principal: "test-user"}, "", body)
	if w.Code != http.StatusForbidden {
		t.Fatalf("status %d, want 403", w.Code)
	}
	if len(meta.Log) != 0 {
		t.Error("a refused restore wrote to the log")
	}
}

func TestRestoreHandlerRequestChecks(t *testing.T) {
	store, _, _, meta := newTestEnv(t)
	vr := VerifiedRequest{Principal: "test-user"}
	w := httptest.NewRecorder()
	restoreHandler(w, httptest.NewRequest(http.MethodGet, "/restore", nil), store, meta, bigPool(), vr)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET: %d", w.Code)
	}
	if w := doRestore(store, meta, bigPool(), VerifiedRequest{}, "", ""); w.Code != http.StatusUnauthorized {
		t.Errorf("no principal: %d", w.Code)
	}
	if w := doRestore(store, meta, bigPool(), vr, "", "not json\n"); w.Code != http.StatusBadRequest {
		t.Errorf("bad JSON: %d", w.Code)
	}
	if w := doRestore(store, meta, bigPool(), vr, "", `{"kind":"object","hash":"x"}`+"\n"); w.Code != http.StatusBadRequest {
		t.Errorf("no header: %d", w.Code)
	}
	var many strings.Builder
	many.WriteString(restoreBody(t, restoreFixture(t, "test-user")[0]))
	for i := 0; i <= restoreMaxLines; i++ {
		many.WriteString(`{"kind":"object"}` + "\n")
	}
	if w := doRestore(store, meta, bigPool(), vr, "", many.String()); w.Code != http.StatusBadRequest {
		t.Errorf("too many lines: %d", w.Code)
	}
}

func TestRestoreHandlerIsChargedBySize(t *testing.T) {
	store, _, _, meta := newTestEnv(t)
	vr := VerifiedRequest{Principal: "test-user"}
	body := restoreBody(t, restoreFixture(t, "test-user")...) // 4 lines
	rl := NewRateLimitMiddleware(slow, 6)
	if w := doRestore(store, meta, rl, vr, "?dry_run=1", body); w.Code != http.StatusOK {
		t.Fatalf("first: %d", w.Code)
	}
	if w := doRestore(store, meta, rl, vr, "?dry_run=1", body); w.Code != http.StatusTooManyRequests {
		t.Errorf("second: %d, want 429 (4 + 4 lines against an allowance of 6)", w.Code)
	}
}

func TestRestoreRouteIsOpenToSignedInUsers(t *testing.T) {
	src := mustRead(t, "routes.go")
	i := strings.Index(src, `"/restore"`)
	if i < 0 {
		t.Fatal("/restore is not registered")
	}
	line := src[i : i+200]
	if strings.Contains(line, "PermAdmin") || strings.Contains(line, "cm.Protect") {
		t.Error("/restore must be auth-only like /import: users restore their own data")
	}
}

func hashOfString(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}
