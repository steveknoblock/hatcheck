package metadata

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

func newHeaderTestDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "hatcheck-meta-*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func readHeaderLine(t *testing.T, path string) (LogHeader, []byte) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("failed to read log: %v", err)
	}
	first, rest, _ := bytes.Cut(data, []byte("\n"))
	var h LogHeader
	if err := json.Unmarshal(first, &h); err != nil {
		t.Fatalf("first line is not a JSON header: %q", first)
	}
	return h, rest
}

func TestStore_NewLogGetsHeader(t *testing.T) {
	dir := newHeaderTestDir(t)

	store, err := New(dir, NewTagIndex())
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	if len(store.Log) != 0 {
		t.Fatalf("expected empty log, got %d entries", len(store.Log))
	}

	h, rest := readHeaderLine(t, dir+"/log.json")
	if h.Format != LogFormat || h.Version != LogVersion {
		t.Errorf("unexpected header: %+v", h)
	}
	if time.Since(h.Created) > time.Minute {
		t.Errorf("expected created to be about now, got %v", h.Created)
	}
	if len(rest) != 0 {
		t.Errorf("expected nothing after the header, got %q", rest)
	}

	// Entries go after the header, and the header never appears in Log.
	store.AppendStash("aaa", 3, "x")
	reloaded, err := New(dir, NewTagIndex())
	if err != nil {
		t.Fatalf("reload error: %v", err)
	}
	if len(reloaded.Log) != 1 || reloaded.Log[0].Op != OpStash {
		t.Fatalf("expected exactly the one stash entry after reload, got %+v", reloaded.Log)
	}
}

func TestStore_EmptyFileGetsHeader(t *testing.T) {
	dir := newHeaderTestDir(t)
	if err := os.WriteFile(dir+"/log.json", nil, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := New(dir, NewTagIndex()); err != nil {
		t.Fatalf("New() error: %v", err)
	}
	if h, _ := readHeaderLine(t, dir+"/log.json"); h.Version != LogVersion {
		t.Errorf("unexpected header: %+v", h)
	}
}

func TestStore_AddsHeaderToHeaderlessLog(t *testing.T) {
	dir := newHeaderTestDir(t)
	original := `{"op":"stash","created":"2024-03-01T12:00:00Z","payload":{"hash":"aaa","size":3,"content":"x"}}
{"op":"stash","created":"2024-03-02T12:00:00Z","payload":{"hash":"bbb","size":3,"content":"y"}}
`
	if err := os.WriteFile(dir+"/log.json", []byte(original), 0644); err != nil {
		t.Fatal(err)
	}

	store, err := New(dir, NewTagIndex())
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	if len(store.Log) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(store.Log))
	}

	h, rest := readHeaderLine(t, dir+"/log.json")
	if h.Format != LogFormat || h.Version != LogVersion {
		t.Errorf("unexpected header: %+v", h)
	}
	if want := time.Date(2024, 3, 1, 12, 0, 0, 0, time.UTC); !h.Created.Equal(want) {
		t.Errorf("expected created from first entry %v, got %v", want, h.Created)
	}
	if string(rest) != original {
		t.Errorf("entries should be kept byte for byte after the header\ngot:  %q\nwant: %q", rest, original)
	}

	backup, err := os.ReadFile(dir + "/log.json.pre-header.bak")
	if err != nil {
		t.Fatalf("expected backup of the original: %v", err)
	}
	if string(backup) != original {
		t.Errorf("backup differs from original")
	}

	// A second boot finds the header and changes nothing.
	before, _ := os.ReadFile(dir + "/log.json")
	if _, err := New(dir, NewTagIndex()); err != nil {
		t.Fatalf("second New() error: %v", err)
	}
	after, _ := os.ReadFile(dir + "/log.json")
	if !bytes.Equal(before, after) {
		t.Error("second boot should not rewrite a log that already has a header")
	}
}

func TestStore_RefusesNewerLogVersion(t *testing.T) {
	dir := newHeaderTestDir(t)
	content := `{"format":"hatcheck-log","version":99,"created":"2030-01-01T00:00:00Z"}
{"op":"stash","created":"2030-01-01T00:00:00Z","payload":{"hash":"aaa","size":3,"content":"x"}}
`
	if err := os.WriteFile(dir+"/log.json", []byte(content), 0644); err != nil {
		t.Fatal(err)
	}

	_, err := New(dir, NewTagIndex())
	if err == nil {
		t.Fatal("expected New() to refuse a newer log version")
	}
	if !strings.Contains(err.Error(), "version 99") {
		t.Errorf("error should name the log's version, got: %v", err)
	}

	// Refusing must leave the file untouched.
	after, _ := os.ReadFile(dir + "/log.json")
	if string(after) != content {
		t.Error("a refused log must not be modified")
	}
}

func TestStore_RefusesOtherFormat(t *testing.T) {
	dir := newHeaderTestDir(t)
	content := `{"format":"something-else","version":1}
`
	if err := os.WriteFile(dir+"/log.json", []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := New(dir, NewTagIndex()); err == nil {
		t.Fatal("expected New() to refuse a log in another format")
	}
}

func TestStore_CorruptLineNumberCountsHeader(t *testing.T) {
	dir := newHeaderTestDir(t)
	content := NewLogHeader(time.Now()).Line()
	content = append(content, []byte(`{"op":"stash","payl
{"op":"stash","created":"2024-01-02T00:00:00Z","payload":{"hash":"bbb","size":3,"content":"y"}}
`)...)
	if err := os.WriteFile(dir+"/log.json", content, 0644); err != nil {
		t.Fatal(err)
	}
	_, err := New(dir, NewTagIndex())
	if err == nil || !strings.Contains(err.Error(), "line 2") {
		t.Fatalf("expected corruption reported on line 2 (after the header), got: %v", err)
	}
}

func TestSplitLogHeader(t *testing.T) {
	entry := `{"op":"stash","created":"2024-01-01T00:00:00Z","payload":{}}` + "\n"

	h, rest, err := SplitLogHeader([]byte(entry))
	if err != nil || h != nil || string(rest) != entry {
		t.Errorf("header-less log: got h=%v rest=%q err=%v", h, rest, err)
	}

	withHeader := string(NewLogHeader(time.Now()).Line()) + entry
	h, rest, err = SplitLogHeader([]byte(withHeader))
	if err != nil || h == nil || h.Version != LogVersion || string(rest) != entry {
		t.Errorf("log with header: got h=%v rest=%q err=%v", h, rest, err)
	}

	if _, _, err := SplitLogHeader([]byte(`{"format":"hatcheck-log","version":0}` + "\n")); err == nil {
		t.Error("expected version 0 to be rejected")
	}
}
