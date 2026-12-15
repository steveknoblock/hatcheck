package metadata

import (
	"errors"
	"os"
	"testing"
)

// countFlushes replaces the flush, returning fail from each one.
func countFlushes(t *testing.T, fail error) *int {
	t.Helper()
	n := 0
	original := syncLog
	syncLog = func(*os.File) error { n++; return fail }
	t.Cleanup(func() { syncLog = original })
	return &n
}

func TestAppendsAreFlushed(t *testing.T) {
	s, err := New(t.TempDir(), DefaultIndexes()...)
	if err != nil {
		t.Fatal(err)
	}
	n := countFlushes(t, nil)

	if err := s.AppendStash("abc123", 6, "a note"); err != nil {
		t.Fatal(err)
	}
	if err := s.AppendNameCreate("deep/notebook/ai", "abc123"); err != nil {
		t.Fatal(err)
	}
	if *n != 2 {
		t.Errorf("flushes = %d, want 2", *n)
	}
	if err := s.AppendCapability(CapabilityPayload{ID: "c1"}); err != nil {
		t.Fatal(err)
	}
	if *n != 2 {
		t.Errorf("flushes = %d after a capability record, want still 2", *n)
	}
}

func TestFailedFlushLeavesNothingBehind(t *testing.T) {
	dir := t.TempDir()
	s, err := New(dir, DefaultIndexes()...)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AppendStash("abc123", 6, "a note"); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(s.logPath)
	if err != nil {
		t.Fatal(err)
	}

	original := syncLog
	syncLog = func(*os.File) error { return errors.New("disk full") }
	defer func() { syncLog = original }()

	if err := s.AppendStash("def456", 9, "lost #ai"); err == nil {
		t.Fatal("want an error when the flush fails")
	}
	after, err := os.ReadFile(s.logPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Errorf("log changed by a failed append:\n%s", after)
	}
	if len(s.Log) != 1 || len(s.TagsForHash("def456")) != 0 {
		t.Error("failed entry is visible in memory")
	}

	// The next append lands cleanly and the log still loads.
	syncLog = original
	if err := s.AppendStash("789abc", 4, "kept"); err != nil {
		t.Fatal(err)
	}
	reloaded, err := New(dir, DefaultIndexes()...)
	if err != nil {
		t.Fatal(err)
	}
	if len(reloaded.Log) != 2 {
		t.Errorf("reloaded %d entries, want 2", len(reloaded.Log))
	}
}
