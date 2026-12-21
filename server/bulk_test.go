package main

import (
	"bufio"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/time/rate"

	"github.com/steveknoblock/hatcheck/internal/cas"
	"github.com/steveknoblock/hatcheck/internal/metadata"
)

func adminVR() VerifiedRequest {
	return VerifiedRequest{
		Capability: metadata.CapabilityPayload{Hash: "*", Perm: PermAdmin},
		Principal:  "admin-1",
	}
}

func userVR() VerifiedRequest {
	return VerifiedRequest{
		Capability: metadata.CapabilityPayload{Hash: "*", Perm: PermRead},
		Principal:  "u1",
	}
}

// bigPool is a bulk pool that never refuses in these tests.
func bigPool() *RateLimitMiddleware { return NewRateLimitMiddleware(slow, 1_000_000) }

func readLog(t *testing.T, meta *metadata.Store, rl *RateLimitMiddleware, vr VerifiedRequest, query string) (lines []bulkLogLine, w *httptest.ResponseRecorder) {
	t.Helper()
	w = httptest.NewRecorder()
	bulkLogHandler(w, httptest.NewRequest(http.MethodGet, "/bulk/log"+query, nil), meta, rl, vr)
	if w.Code != http.StatusOK {
		return nil, w
	}
	sc := bufio.NewScanner(strings.NewReader(w.Body.String()))
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var l bulkLogLine
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			t.Fatalf("bad NDJSON line %q: %v", sc.Text(), err)
		}
		lines = append(lines, l)
	}
	return lines, w
}

// fillLog adds content entries and the access-control entries that must
// never reach an ordinary user. It returns the hash of the stashed content.
func fillLog(t *testing.T, store *cas.Store, meta *metadata.Store) string {
	t.Helper()
	h := stashOne(t, store, meta, "hello bulk")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(meta.AppendNameCreateAs("u1", "u1/notes/a", h))
	must(meta.AppendCapability(metadata.CapabilityPayload{
		ID: "cap-1", Hash: "*", Perm: PermRead, Principal: "u1", Sig: "SECRET-TOKEN",
	}))
	must(meta.AppendRoleAssign("u1", "admin", "boot", "test"))
	must(meta.AppendRelationAs("u1", ownerTestHash, h, "cites", ownerTestHash))
	return h
}

func TestBulkLogUserSeesOnlyContentEntries(t *testing.T) {
	store, _, _, meta := newTestEnv(t)
	fillLog(t, store, meta)

	lines, w := readLog(t, meta, bigPool(), userVR(), "")
	if len(lines) == 0 {
		t.Fatal("user got no entries")
	}
	for _, l := range lines {
		if !contentOps[l.Op] {
			t.Errorf("user was sent a %q entry", l.Op)
		}
	}
	if strings.Contains(w.Body.String(), "SECRET-TOKEN") {
		t.Fatal("a capability token reached an ordinary user")
	}
	// The cursor still counts the hidden entries, so it means the same thing
	// to everyone.
	if w.Header().Get("X-Hatcheck-Next") != w.Header().Get("X-Hatcheck-Total") {
		t.Errorf("next %s != total %s after reading everything",
			w.Header().Get("X-Hatcheck-Next"), w.Header().Get("X-Hatcheck-Total"))
	}
}

func TestBulkLogAdminSeesEverything(t *testing.T) {
	store, _, _, meta := newTestEnv(t)
	fillLog(t, store, meta)

	lines, w := readLog(t, meta, bigPool(), adminVR(), "")
	seen := map[string]bool{}
	for _, l := range lines {
		seen[l.Op] = true
	}
	for _, op := range []string{metadata.OpStash, metadata.OpNameCreate, metadata.OpCapability, metadata.OpRoleAssign, metadata.OpRelation} {
		if !seen[op] {
			t.Errorf("admin did not get a %q entry", op)
		}
	}
	if !strings.Contains(w.Body.String(), "SECRET-TOKEN") {
		t.Error("admin read left out the capability token that a restore needs")
	}
}

func TestBulkLogCarriesOwnerAndPosition(t *testing.T) {
	store, _, _, meta := newTestEnv(t)
	fillLog(t, store, meta)
	lines, _ := readLog(t, meta, bigPool(), adminVR(), "")
	for i, l := range lines {
		if l.Pos != i {
			t.Errorf("line %d has pos %d", i, l.Pos)
		}
		if l.Created.IsZero() {
			t.Errorf("line %d has no date", i)
		}
	}
	var owned bool
	for _, l := range lines {
		if l.Op == metadata.OpNameCreate && l.Owner == "u1" {
			owned = true
		}
	}
	if !owned {
		t.Error("name-create entry lost its owner")
	}
}

func TestBulkLogPagingReadsEveryEntryOnce(t *testing.T) {
	store, _, _, meta := newTestEnv(t)
	fillLog(t, store, meta)
	all, _ := readLog(t, meta, bigPool(), adminVR(), "")

	var got []bulkLogLine
	after := 0
	for pages := 0; ; pages++ {
		if pages > 20 {
			t.Fatal("paging does not finish")
		}
		lines, w := readLog(t, meta, bigPool(), adminVR(), "?limit=2&after="+strconv.Itoa(after))
		got = append(got, lines...)
		next, _ := strconv.Atoi(w.Header().Get("X-Hatcheck-Next"))
		total, _ := strconv.Atoi(w.Header().Get("X-Hatcheck-Total"))
		if next <= after && next != total {
			t.Fatalf("cursor did not advance: after=%d next=%d", after, next)
		}
		after = next
		if next == total {
			break
		}
	}
	if len(got) != len(all) {
		t.Fatalf("paged read gave %d entries, one read gave %d", len(got), len(all))
	}
	for i := range got {
		if got[i].Pos != all[i].Pos || got[i].Op != all[i].Op {
			t.Errorf("entry %d differs between paged and single read", i)
		}
	}
}

func TestBulkLogPagesOfHiddenEntriesStillAdvance(t *testing.T) {
	store, _, _, meta := newTestEnv(t)
	for i := 0; i < 5; i++ {
		if err := meta.AppendRoleAssign("p"+strconv.Itoa(i), "r", "boot", ""); err != nil {
			t.Fatal(err)
		}
	}
	_ = store
	lines, w := readLog(t, meta, bigPool(), userVR(), "?limit=3")
	if len(lines) != 0 {
		t.Errorf("user saw %d role entries", len(lines))
	}
	if w.Header().Get("X-Hatcheck-Next") != "3" {
		t.Errorf("next = %q, want 3 so a reader does not stall on a page of hidden entries",
			w.Header().Get("X-Hatcheck-Next"))
	}
}

func TestBulkLogBadParameters(t *testing.T) {
	_, _, _, meta := newTestEnv(t)
	for _, q := range []string{"?after=-1", "?after=x", "?limit=0", "?limit=abc", "?after=999"} {
		_, w := readLog(t, meta, bigPool(), userVR(), q)
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", q, w.Code)
		}
	}
	w := httptest.NewRecorder()
	bulkLogHandler(w, httptest.NewRequest(http.MethodPost, "/bulk/log", nil), meta, bigPool(), userVR())
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST: status %d, want 405", w.Code)
	}
}

func TestBulkLogLimitIsCapped(t *testing.T) {
	_, _, _, meta := newTestEnv(t)
	// limit far over the cap must not be refused and must not exceed the cap
	// in what it charges: with a burst of exactly the cap it still passes.
	rl := NewRateLimitMiddleware(slow, bulkLogMaxLimit)
	_, w := readLog(t, meta, rl, userVR(), "?limit=100000")
	if w.Code != http.StatusOK {
		t.Fatalf("status %d, want 200", w.Code)
	}
}

func postObjects(t *testing.T, store *cas.Store, meta *metadata.Store, rl *RateLimitMiddleware, vr VerifiedRequest, body string) (items []bulkObject, w *httptest.ResponseRecorder) {
	t.Helper()
	w = httptest.NewRecorder()
	bulkObjectsHandler(w, httptest.NewRequest(http.MethodPost, "/bulk/objects", strings.NewReader(body)), store, meta, rl, vr)
	if w.Code != http.StatusOK {
		return nil, w
	}
	dec := json.NewDecoder(w.Body)
	for dec.More() {
		var o bulkObject
		if err := dec.Decode(&o); err != nil {
			t.Fatal(err)
		}
		items = append(items, o)
	}
	return items, w
}

func TestBulkObjectsReturnsContentDateAndTags(t *testing.T) {
	store, _, _, meta := newTestEnv(t)
	h := fillLog(t, store, meta)
	missing := strings.Repeat("0", 64)

	items, _ := postObjects(t, store, meta, bigPool(), userVR(), `{"hashes":["`+h+`","`+missing+`"]}`)
	if len(items) != 2 {
		t.Fatalf("got %d items, want 2", len(items))
	}
	if !items[0].Found || items[0].Content != "hello bulk" || items[0].Hash != h {
		t.Errorf("first item wrong: %+v", items[0])
	}
	if items[0].Created.IsZero() || items[0].Kind != "stash" {
		t.Errorf("first item missing date or kind: %+v", items[0])
	}
	if items[1].Found || items[1].Error == "" || items[1].Hash != missing {
		t.Errorf("a missing hash should give an error line, got %+v", items[1])
	}
	if items[0].Tags == nil || items[1].Tags == nil {
		t.Error("tags must be an empty list, not null")
	}
}

func TestBulkObjectsRespectsSingleHashCapability(t *testing.T) {
	store, _, _, meta := newTestEnv(t)
	h := fillLog(t, store, meta)
	other := stashOne(t, store, meta, "someone else's")

	vr := VerifiedRequest{Capability: metadata.CapabilityPayload{Hash: h, Perm: PermRead}, Principal: "u2"}
	items, _ := postObjects(t, store, meta, bigPool(), vr, `{"hashes":["`+h+`","`+other+`"]}`)
	if !items[0].Found {
		t.Error("the covered hash was refused")
	}
	if items[1].Found || items[1].Content != "" {
		t.Errorf("a hash outside the capability was returned: %+v", items[1])
	}
}

func TestBulkObjectsValidatesRequest(t *testing.T) {
	store, _, _, meta := newTestEnv(t)
	many := make([]string, bulkObjectsMaxHashes+1)
	for i := range many {
		many[i] = `"` + strings.Repeat("a", 64) + `"`
	}
	cases := map[string]string{
		"not json":       `nope`,
		"empty list":     `{"hashes":[]}`,
		"bad hash":       `{"hashes":["../../etc/passwd"]}`,
		"uppercase hash": `{"hashes":["` + strings.Repeat("A", 64) + `"]}`,
		"too many":       `{"hashes":[` + strings.Join(many, ",") + `]}`,
	}
	for name, body := range cases {
		_, w := postObjects(t, store, meta, bigPool(), userVR(), body)
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", name, w.Code)
		}
	}
	w := httptest.NewRecorder()
	bulkObjectsHandler(w, httptest.NewRequest(http.MethodGet, "/bulk/objects", nil), store, meta, bigPool(), userVR())
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET: status %d, want 405", w.Code)
	}
}

func TestBulkObjectsDefersWhatWouldMakeTheResponseTooBig(t *testing.T) {
	store, _, _, meta := newTestEnv(t)
	chunk := strings.Repeat("x", bulkObjectsMaxBytes/2+1)
	var hashes []string
	for _, tag := range []string{"a", "b", "c"} {
		hashes = append(hashes, stashOne(t, store, meta, tag+chunk))
	}
	items, _ := postObjects(t, store, meta, bigPool(), userVR(), `{"hashes":["`+strings.Join(hashes, `","`)+`"]}`)
	if len(items) != 3 {
		t.Fatalf("got %d items, want 3 (every hash gets a line)", len(items))
	}
	if !items[0].Found || items[1].Found || !items[1].Deferred || !items[2].Deferred {
		t.Errorf("want first returned and the rest deferred, got found=%v/%v/%v deferred=%v/%v",
			items[0].Found, items[1].Found, items[2].Found, items[1].Deferred, items[2].Deferred)
	}
	// Asking again for the deferred ones makes progress.
	items, _ = postObjects(t, store, meta, bigPool(), userVR(), `{"hashes":["`+hashes[1]+`","`+hashes[2]+`"]}`)
	if !items[0].Found {
		t.Error("a deferred hash asked for again was not returned")
	}
}

func TestBulkReadsAreChargedBySize(t *testing.T) {
	store, _, _, meta := newTestEnv(t)
	h := fillLog(t, store, meta)

	// A user's allowance of 10: three objects cost 3, so the fourth and later
	// requests of three run out of it.
	rl := NewRateLimitMiddleware(slow, 10)
	body := `{"hashes":["` + h + `","` + h + `","` + h + `"]}`
	for i := 0; i < 3; i++ {
		if _, w := postObjects(t, store, meta, rl, userVR(), body); w.Code != http.StatusOK {
			t.Fatalf("request %d: status %d", i+1, w.Code)
		}
	}
	_, w := postObjects(t, store, meta, rl, userVR(), body)
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("status %d, want 429 once 9 of 10 are used and 3 more are asked", w.Code)
	}
	if w.Header().Get("Retry-After") == "" {
		t.Error("429 without Retry-After")
	}
}

func TestBulkLogAdminPaysMore(t *testing.T) {
	_, _, _, meta := newTestEnv(t)
	// limit=10 costs 10 for a user and 20 for an admin.
	userPool := NewRateLimitMiddleware(slow, 15)
	if _, w := readLog(t, meta, userPool, userVR(), "?limit=10"); w.Code != http.StatusOK {
		t.Fatalf("user: status %d", w.Code)
	}
	adminPool := NewRateLimitMiddleware(slow, 15)
	// An admin's cost (20) is cut to the burst (15), so it is allowed once...
	if _, w := readLog(t, meta, adminPool, adminVR(), "?limit=10"); w.Code != http.StatusOK {
		t.Fatalf("admin first read: status %d", w.Code)
	}
	// ...and empties the bucket, where the user's would have left 5.
	if _, w := readLog(t, meta, adminPool, adminVR(), "?limit=1"); w.Code != http.StatusTooManyRequests {
		t.Errorf("admin second read: status %d, want 429 (admin bulk reads cost double)", w.Code)
	}
	if _, w := readLog(t, meta, userPool, userVR(), "?limit=5"); w.Code != http.StatusOK {
		t.Errorf("user second read: status %d, want 200 (5 of 15 left)", w.Code)
	}
}

func TestBulkChargeAlsoUsesTheCeiling(t *testing.T) {
	_, _, _, meta := newTestEnv(t)
	rl := bigPool()
	rl.ceiling = newCeilingForTest(100)
	if _, w := readLog(t, meta, rl, userVR(), "?limit=80"); w.Code != http.StatusOK {
		t.Fatalf("first: status %d", w.Code)
	}
	// 80 of the ceiling's 100 are gone; another 80 is more than is left.
	_, w := readLog(t, meta, rl, VerifiedRequest{Capability: userVR().Capability, Principal: "u2"}, "?limit=80")
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("status %d, want 429 from the shared ceiling", w.Code)
	}
}

func TestBulkRoutesAreRegistered(t *testing.T) {
	src := mustRead(t, "routes.go")
	for _, want := range []string{`"/bulk/log"`, `"/bulk/objects"`, "PermRead", "rl.Bulk"} {
		if !strings.Contains(src, want) {
			t.Errorf("routes.go does not mention %s", want)
		}
	}
	if strings.Contains(src, `"/bulk/log", Adapt(am.RequireAuth(rl.Read.Limit(cm.Protect(PermAdmin`) {
		t.Error("bulk log must be readable by users, not admin-only (admins see more, users see content)")
	}
}

func newCeilingForTest(burst int) *rate.Limiter { return rate.NewLimiter(slow, burst) }

func mustRead(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestBulkReadsCarryOrigin(t *testing.T) {
	store, _, _, meta := newTestEnv(t)
	own := stashOne(t, store, meta, "mine")
	// A hash that only an import knows about.
	sum := "c0ffee00112233445566778899aabbcc00000000000000000000000000000000"
	p, _ := json.Marshal(metadata.StashPayload{Hash: sum, Size: 1, Tags: []string{"x"}})
	if err := meta.AppendBatch([]metadata.Entry{{Op: metadata.OpStash, Origin: "alice", Payload: p}}); err != nil {
		t.Fatal(err)
	}

	lines, _ := readLog(t, meta, bigPool(), userVR(), "")
	var sawOrigin bool
	for _, l := range lines {
		if l.Origin == "alice" {
			sawOrigin = true
		}
	}
	if !sawOrigin {
		t.Error("/bulk/log dropped the origin of an imported entry")
	}
	if meta.OriginOf(own) != "" || meta.OriginOf(sum) != "alice" {
		t.Errorf("OriginOf: own=%q imported=%q", meta.OriginOf(own), meta.OriginOf(sum))
	}
}
