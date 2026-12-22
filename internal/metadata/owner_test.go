package metadata

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func openOwnerStore(t *testing.T, dir string) *Store {
	t.Helper()
	s, err := New(dir, NewTagIndex(), NewDateIndex(), NewNameIndex(), NewRelationIndex())
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	return s
}

func TestOwnerIsRecordedAndSurvivesReplay(t *testing.T) {
	dir := t.TempDir()
	s := openOwnerStore(t, dir)
	if err := s.AppendRelationAs("u1", "r1", "post1", "archived-in", "ideas:1"); err != nil {
		t.Fatal(err)
	}
	if err := s.AppendNameCreateAs("u1", "u1/deep/notebook/ideas", "h1"); err != nil {
		t.Fatal(err)
	}
	// Written by the older methods: no owner.
	if err := s.AppendRelation("r2", "post2", "archived-in", "ideas:1"); err != nil {
		t.Fatal(err)
	}

	check := func(s *Store, when string) {
		t.Helper()
		got := s.RelationsByPredicate("archived-in")
		if len(got) != 2 || got[0].Owner != "u1" || got[1].Owner != "" {
			t.Errorf("%s: owners = %+v, want u1 then none", when, got)
		}
		out, _ := s.RelationsForHash("post1")
		if len(out) != 1 || out[0].Owner != "u1" {
			t.Errorf("%s: relations for post1 = %+v", when, out)
		}
	}
	check(s, "live")
	check(openOwnerStore(t, dir), "after replay")

	data, _ := os.ReadFile(filepath.Join(dir, "log.json"))
	if n := strings.Count(string(data), `"owner":"u1"`); n != 2 {
		t.Errorf("log has %d owned entries, want 2:\n%s", n, data)
	}
	if strings.Contains(string(data), `"owner":""`) {
		t.Error("an unowned entry wrote an empty owner field")
	}
}

// A relation payload that claims an owner must not be believed: the owner is
// the entry's, set by the server from the signed-in user.
func TestPayloadOwnerCannotBeForged(t *testing.T) {
	dir := t.TempDir()
	s := openOwnerStore(t, dir)
	payload := json.RawMessage(`{"hash":"r1","from":"a","rel":"supersedes","to":"b","owner":"admin"}`)
	if err := s.AppendBatch([]Entry{{Op: OpRelation, Owner: "mallory", Payload: payload}}); err != nil {
		t.Fatal(err)
	}
	for _, s := range []*Store{s, openOwnerStore(t, dir)} {
		got := s.RelationsByPredicate("supersedes")
		if len(got) != 1 || got[0].Owner != "mallory" {
			t.Errorf("owner = %+v, want mallory (the entry's), not the payload's", got)
		}
	}
}

// Logs written before owners existed must still load, with no owner.
func TestLogWithoutOwnersStillLoads(t *testing.T) {
	dir := t.TempDir()
	line := `{"op":"relation","created":"2026-01-01T00:00:00Z","payload":{"hash":"r1","from":"a","rel":"cites","to":"b"}}`
	header := `{"format":"hatcheck-log","version":1,"created":"2026-01-01T00:00:00Z"}`
	if err := os.WriteFile(filepath.Join(dir, "log.json"), []byte(header+"\n"+line+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	got := openOwnerStore(t, dir).RelationsByPredicate("cites")
	if len(got) != 1 || got[0].Owner != "" {
		t.Errorf("got %+v, want one relation with no owner", got)
	}
}

func TestEntriesFromPagesAndReportsPastEnd(t *testing.T) {
	dir := t.TempDir()
	s, err := New(dir, NewTagIndex())
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range []string{"a", "b", "c", "d", "e"} {
		if err := s.AppendNameCreateAs("u", "u/"+l, "h"); err != nil {
			t.Fatal(err)
		}
	}
	got, next, total, ok := s.EntriesFrom(0, 2)
	if !ok || len(got) != 2 || next != 2 || total != 5 {
		t.Fatalf("first page: ok=%v len=%d next=%d total=%d", ok, len(got), next, total)
	}
	got, next, total, ok = s.EntriesFrom(4, 10)
	if !ok || len(got) != 1 || next != 5 || total != 5 {
		t.Fatalf("last page: ok=%v len=%d next=%d total=%d", ok, len(got), next, total)
	}
	got, next, _, ok = s.EntriesFrom(5, 10)
	if !ok || len(got) != 0 || next != 5 {
		t.Fatalf("at the end: ok=%v len=%d next=%d", ok, len(got), next)
	}
	if _, _, _, ok = s.EntriesFrom(6, 10); ok {
		t.Error("a position past the end was accepted")
	}
	if _, _, _, ok = s.EntriesFrom(-1, 10); ok {
		t.Error("a negative position was accepted")
	}
	// The returned slice is a copy: changing it must not change the log.
	got, _, _, _ = s.EntriesFrom(0, 1)
	got[0].Op = "tampered"
	again, _, _, _ := s.EntriesFrom(0, 1)
	if again[0].Op == "tampered" {
		t.Error("EntriesFrom returned the log's own storage")
	}
}

func TestOriginOfOwnContentWinsOverImported(t *testing.T) {
	dir := t.TempDir()
	s := openOwnerStore(t, dir)
	stash := func(origin, hash string) Entry {
		p, _ := json.Marshal(StashPayload{Hash: hash, Size: 1, Tags: []string{"t"}})
		return Entry{Op: OpStash, Created: time.Now().UTC(), Origin: origin, Payload: p}
	}
	const a, b, c = "a", "b", "c"
	if err := s.AppendBatch([]Entry{
		stash("alice", a), // only ever imported
		stash("alice", b), // imported first...
		stash("", b),      // ...then also made here
		stash("", c),      // made here first...
		stash("alice", c), // ...then imported: still own
	}); err != nil {
		t.Fatal(err)
	}
	check := func(s *Store) {
		t.Helper()
		for hash, want := range map[string]string{a: "alice", b: "", c: "", "unknown": ""} {
			if got := s.OriginOf(hash); got != want {
				t.Errorf("OriginOf(%q) = %q, want %q", hash, got, want)
			}
		}
	}
	check(s)
	// It survives a restart: the index is rebuilt from the log.
	check(openOwnerStore(t, dir))
}

func TestEntryKeyIgnoresOwnerOriginAndPayloadSpacing(t *testing.T) {
	at := time.Date(2020, 1, 2, 3, 4, 5, 6, time.UTC)
	a := Entry{Op: OpStash, Created: at, Owner: "u1", Payload: json.RawMessage(`{"hash":"h","size":1}`)}
	b := Entry{Op: OpStash, Created: at.In(time.FixedZone("x", 3600)), Owner: "", Origin: "alice", Payload: json.RawMessage(`{ "hash": "h", "size": 1 }`)}
	if EntryKey(a) != EntryKey(b) {
		t.Error("the same event produced two keys")
	}
	for _, c := range []Entry{
		{Op: OpCollection, Created: at, Payload: a.Payload},
		{Op: OpStash, Created: at.Add(time.Nanosecond), Payload: a.Payload},
		{Op: OpStash, Created: at, Payload: json.RawMessage(`{"hash":"other","size":1}`)},
	} {
		if EntryKey(c) == EntryKey(a) {
			t.Errorf("different event %+v shares a key", c)
		}
	}
}

func TestAppendNewSkipsWhatTheLogHoldsAndRepeats(t *testing.T) {
	dir := t.TempDir()
	s := openOwnerStore(t, dir)
	at := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	mk := func(h string) Entry {
		p, _ := json.Marshal(StashPayload{Hash: h, Size: 1})
		return Entry{Op: OpStash, Created: at, Owner: "u1", Payload: p}
	}
	n, err := s.AppendNew([]Entry{mk("a"), mk("b"), mk("a")})
	if err != nil || n != 2 {
		t.Fatalf("first: n=%d err=%v, want 2 (the repeat is added once)", n, err)
	}
	if n, _ := s.AppendNew([]Entry{mk("a"), mk("b"), mk("c")}); n != 1 {
		t.Errorf("second: added %d, want 1", n)
	}
	// Entries keep the date they carry, and the keys survive a restart.
	if !s.Log[0].Created.Equal(at) {
		t.Errorf("date changed to %v", s.Log[0].Created)
	}
	if n, _ := openOwnerStore(t, dir).AppendNew([]Entry{mk("a"), mk("c")}); n != 0 {
		t.Errorf("after reopening, added %d known entries", n)
	}
}
