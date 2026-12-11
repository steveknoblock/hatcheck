package metadata

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// seedLog writes a log made of a header, the given complete entry lines and
// then tail, exactly as given (tail may be a partial line with no newline).
func seedLog(t *testing.T, dir string, lines []string, tail string) {
	t.Helper()
	var buf bytes.Buffer
	buf.Write(NewLogHeader(time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)).Line())
	for _, l := range lines {
		buf.WriteString(l)
		buf.WriteByte('\n')
	}
	buf.WriteString(tail)
	if err := os.WriteFile(filepath.Join(dir, "log.json"), buf.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}
}

const (
	entryA  = `{"op":"stash","created":"2024-01-01T00:00:00Z","payload":{"hash":"aaa","size":3,"content":"x"}}`
	entryB  = `{"op":"stash","created":"2024-01-02T00:00:00Z","payload":{"hash":"bbb","size":3,"content":"y"}}`
	partial = `{"op":"stash","created":"2024-01-03T00:00:00Z","payl`
)

func openStore(t *testing.T, dir string) *Store {
	t.Helper()
	s, err := New(dir, NewTagIndex())
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	return s
}

func crashFiles(t *testing.T, dir string) []string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(dir, "log.json.crash-*"))
	if err != nil {
		t.Fatal(err)
	}
	return matches
}

// The bug this file exists for: a crash leaves half a line at the end of
// the log, boot drops it from memory, and the next append lands on the
// same line. Every write after recovery must survive later boots.
func TestRecovery_AppendsAfterCrashSurviveReboots(t *testing.T) {
	dir := newHeaderTestDir(t)
	seedLog(t, dir, []string{entryA, entryB}, partial)

	s := openStore(t, dir) // boot after the crash
	if len(s.Log) != 2 {
		t.Fatalf("expected the 2 complete entries after recovery, got %d", len(s.Log))
	}
	s.AppendStash("ddd", 3, "d")

	s = openStore(t, dir) // next boot: D must still be there
	if len(s.Log) != 3 {
		t.Fatalf("entry appended after recovery was lost: expected 3 entries, got %d", len(s.Log))
	}
	s.AppendStash("eee", 3, "e")

	s = openStore(t, dir) // and the boot after that must not fail
	if len(s.Log) != 4 {
		t.Fatalf("expected 4 entries, got %d", len(s.Log))
	}
}

func TestRecovery_TrimsBrokenLineAndSavesIt(t *testing.T) {
	dir := newHeaderTestDir(t)
	seedLog(t, dir, []string{entryA}, partial)

	openStore(t, dir)

	data, err := os.ReadFile(filepath.Join(dir, "log.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasSuffix(data, []byte(entryA+"\n")) {
		t.Errorf("log should end with the last complete entry, got tail %q", data[max(0, len(data)-60):])
	}

	saved := crashFiles(t, dir)
	if len(saved) != 1 {
		t.Fatalf("expected one crash file, got %v", saved)
	}
	frag, err := os.ReadFile(saved[0])
	if err != nil {
		t.Fatal(err)
	}
	if string(frag) != partial {
		t.Errorf("crash file should hold the broken bytes exactly\ngot:  %q\nwant: %q", frag, partial)
	}

	// A clean log on the next boot: nothing more to repair.
	openStore(t, dir)
	if n := len(crashFiles(t, dir)); n != 1 {
		t.Errorf("a repaired log should not produce more crash files, have %d", n)
	}
}

func TestRecovery_OnlyLineBroken(t *testing.T) {
	dir := newHeaderTestDir(t)
	seedLog(t, dir, nil, partial)

	s := openStore(t, dir)
	if len(s.Log) != 0 {
		t.Fatalf("expected no entries, got %d", len(s.Log))
	}
	s.AppendStash("ddd", 3, "d")
	if s = openStore(t, dir); len(s.Log) != 1 {
		t.Fatalf("expected 1 entry after append and reboot, got %d", len(s.Log))
	}
}

func TestRecovery_AddsMissingFinalNewline(t *testing.T) {
	dir := newHeaderTestDir(t)
	// Last line complete but unterminated, as a hand edit might leave it.
	seedLog(t, dir, []string{entryA}, entryB)

	s := openStore(t, dir)
	if len(s.Log) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(s.Log))
	}
	if n := len(crashFiles(t, dir)); n != 0 {
		t.Errorf("a complete last line is not a crash, got %d crash files", n)
	}
	s.AppendStash("ddd", 3, "d")
	if s = openStore(t, dir); len(s.Log) != 3 {
		t.Fatalf("append after an unterminated last line was lost: expected 3 entries, got %d", len(s.Log))
	}
}

func TestRecovery_HeaderlessLogWithBrokenTail(t *testing.T) {
	dir := newHeaderTestDir(t)
	content := entryA + "\n" + partial
	if err := os.WriteFile(filepath.Join(dir, "log.json"), []byte(content), 0644); err != nil {
		t.Fatal(err)
	}

	s := openStore(t, dir)
	if len(s.Log) != 1 {
		t.Fatalf("expected 1 entry, got %d", len(s.Log))
	}
	data, _ := os.ReadFile(filepath.Join(dir, "log.json"))
	if strings.Contains(string(data), "payl\n") || bytes.HasSuffix(data, []byte("payl")) {
		t.Error("the broken fragment must not be carried into the upgraded log")
	}
	if h, _, err := SplitLogHeader(data); err != nil || h == nil {
		t.Errorf("expected the upgraded log to have a header, got h=%v err=%v", h, err)
	}
	if n := len(crashFiles(t, dir)); n != 1 {
		t.Errorf("expected the fragment saved to a crash file, got %d", n)
	}

	s.AppendStash("ddd", 3, "d")
	if s = openStore(t, dir); len(s.Log) != 2 {
		t.Fatalf("expected 2 entries after append and reboot, got %d", len(s.Log))
	}
}

func TestRecovery_CorruptMiddleLineStillFails(t *testing.T) {
	dir := newHeaderTestDir(t)
	seedLog(t, dir, []string{partial, entryB}, "")
	before, _ := os.ReadFile(filepath.Join(dir, "log.json"))

	if _, err := New(dir, NewTagIndex()); err == nil {
		t.Fatal("corruption before the last line must still refuse to load")
	}
	after, _ := os.ReadFile(filepath.Join(dir, "log.json"))
	if !bytes.Equal(before, after) {
		t.Error("a log that fails to load must not be modified")
	}
	if n := len(crashFiles(t, dir)); n != 0 {
		t.Errorf("no crash file expected for a refused log, got %d", n)
	}
}

func TestRecovery_UnterminatedHeaderOnly(t *testing.T) {
	dir := newHeaderTestDir(t)
	h := NewLogHeader(time.Now()).Line()
	if err := os.WriteFile(filepath.Join(dir, "log.json"), h[:len(h)-1], 0644); err != nil {
		t.Fatal(err)
	}
	s := openStore(t, dir)
	s.AppendStash("ddd", 3, "d")
	if s = openStore(t, dir); len(s.Log) != 1 {
		t.Fatalf("expected 1 entry after append and reboot, got %d", len(s.Log))
	}
}
