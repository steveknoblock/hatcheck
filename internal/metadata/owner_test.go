package metadata

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
