package share

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// readDestLog returns the entries of a destination log, skipping the header.
func readDestLog(t *testing.T, metaPath string) []map[string]any {
	t.Helper()
	f, err := os.Open(filepath.Join(metaPath, "log.json"))
	if os.IsNotExist(err) {
		return nil // nothing was imported, so no log was created
	}
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []map[string]any
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var e map[string]any
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			t.Fatalf("bad log line %q: %v", sc.Text(), err)
		}
		if _, isHeader := e["format"]; isHeader {
			continue
		}
		out = append(out, e)
	}
	return out
}

// archiveWithMixedEntries exports a log that claims owners and carries
// entries a user's import must not be able to apply.
func archiveWithMixedEntries(t *testing.T) string {
	t.Helper()
	srcObj, srcMeta, srcDir := newTestEnv(t)
	hash := "aabbcc001122334455667788990011aa00000000000000000000000000000000"
	writeObject(t, srcObj, hash, "hello")
	stash := stashEntry(hash, nil)
	stash["owner"] = "someone-else"
	writeLog(t, srcMeta, []map[string]interface{}{
		stash,
		nameEntry("my-doc", hash),
		{"op": "role-assign", "created": time.Now().UTC(), "payload": mustMarshal(t, map[string]string{"principal": "u1", "role": "admin", "assigned_by": "x"})},
		{"op": "capability", "created": time.Now().UTC(), "payload": mustMarshal(t, map[string]string{"id": "c1"})},
	})
	archive := filepath.Join(srcDir, "export.tar.gz")
	if err := Export(srcObj, srcMeta, "bob", "", "", archive); err != nil {
		t.Fatalf("Export() error: %v", err)
	}
	return archive
}

func TestImportWithStampsOwnerPrefixesAndKeepsContentOnly(t *testing.T) {
	archive := archiveWithMixedEntries(t)
	dstObj, dstMeta, _ := newTestEnv(t)

	opts := ImportOptions{Owner: "u1", NamePrefix: "u1/", ContentOnly: true}
	if err := ImportWith(archive, dstObj, dstMeta, opts); err != nil {
		t.Fatalf("ImportWith() error: %v", err)
	}

	entries := readDestLog(t, dstMeta)
	if len(entries) != 2 {
		t.Fatalf("%d entries imported, want 2 (stash and name): %v", len(entries), entries)
	}
	for _, e := range entries {
		if e["owner"] != "u1" {
			t.Errorf("entry %v: owner = %v, want u1 (the archive's claim must be replaced)", e["op"], e["owner"])
		}
		if op := e["op"]; op != "stash" && op != "name-create" {
			t.Errorf("entry with op %v was imported by a restricted import", op)
		}
		if e["op"] == "name-create" {
			var p struct{ Label string }
			json.Unmarshal([]byte(mustJSON(t, e["payload"])), &p)
			if p.Label != "u1/bob/my-doc" {
				t.Errorf("label = %q, want u1/bob/my-doc", p.Label)
			}
		}
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// With no options, Import behaves as before: names get the source as their
// prefix, nothing is dropped, and no owner is recorded.
func TestImportWithoutOptionsIsUnchanged(t *testing.T) {
	archive := archiveWithMixedEntries(t)
	dstObj, dstMeta, _ := newTestEnv(t)
	if err := Import(archive, dstObj, dstMeta); err != nil {
		t.Fatalf("Import() error: %v", err)
	}
	entries := readDestLog(t, dstMeta)
	if len(entries) != 4 {
		t.Errorf("%d entries imported, want all 4", len(entries))
	}
	for _, e := range entries {
		if _, has := e["owner"]; has {
			t.Errorf("entry %v has an owner after an unrestricted import", e["op"])
		}
	}
}

// An archive with nothing but entries a restricted import drops must not
// leave a partly written log behind.
func TestImportWithNothingToKeepAddsNoEntries(t *testing.T) {
	srcObj, srcMeta, srcDir := newTestEnv(t)
	writeLog(t, srcMeta, []map[string]interface{}{
		{"op": "role-assign", "created": time.Now().UTC(), "payload": mustMarshal(t, map[string]string{"principal": "u1", "role": "admin", "assigned_by": "x"})},
	})
	archive := filepath.Join(srcDir, "export.tar.gz")
	if err := Export(srcObj, srcMeta, "bob", "", "", archive); err != nil {
		t.Fatal(err)
	}
	dstObj, dstMeta, _ := newTestEnv(t)
	if err := ImportWith(archive, dstObj, dstMeta, ImportOptions{Owner: "u1", NamePrefix: "u1/", ContentOnly: true}); err != nil {
		t.Fatalf("ImportWith() error: %v", err)
	}
	if n := len(readDestLog(t, dstMeta)); n != 0 {
		t.Errorf("%d entries imported, want 0", n)
	}
}
