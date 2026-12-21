package share

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestCleanOrigin(t *testing.T) {
	cases := map[string]string{
		"alice":                  "alice",
		"Alice's Notes!":         "Alice-s-Notes",
		"../../etc":              "etc",
		"a/b":                    "a-b",
		"":                       "import",
		"///":                    "import",
		"v1.2_x-y":               "v1.2_x-y",
		strings.Repeat("a", 200): strings.Repeat("a", originMaxLen),
		"naïve":                  "na-ve",
	}
	for in, want := range cases {
		if got := cleanOrigin(in); got != want {
			t.Errorf("cleanOrigin(%q) = %q, want %q", in, got, want)
		}
	}
}

// An archive can claim any origin on its entries. The import must replace
// the claim with the archive's own cleaned source, or a share could make its
// posts look like the user's own (an empty origin) or like another source's.
func TestImportStampsOriginAndDiscardsClaims(t *testing.T) {
	srcObj, srcMeta, srcDir := newTestEnv(t)
	hash := "aabbcc001122334455667788990011aa00000000000000000000000000000000"
	writeObject(t, srcObj, hash, "hello")
	stash := stashEntry(hash, nil)
	stash["origin"] = "pretend-to-be-someone-else"
	own := nameEntry("my-doc", hash) // claims nothing: looks like the sender's own
	writeLog(t, srcMeta, []map[string]interface{}{stash, own})
	archive := filepath.Join(srcDir, "export.tar.gz")
	if err := Export(srcObj, srcMeta, "Alice's Notes!", "", "", archive); err != nil {
		t.Fatal(err)
	}

	dstObj, dstMeta, _ := newTestEnv(t)
	opts := ImportOptions{Owner: "u1", NamePrefix: "u1/", ContentOnly: true}
	if err := ImportWith(archive, dstObj, dstMeta, opts); err != nil {
		t.Fatal(err)
	}
	entries := readDestLog(t, dstMeta)
	if len(entries) != 2 {
		t.Fatalf("%d entries, want 2", len(entries))
	}
	for _, e := range entries {
		if e["origin"] != "Alice-s-Notes" {
			t.Errorf("entry %v: origin = %v, want Alice-s-Notes", e["op"], e["origin"])
		}
	}
}

// The unrestricted (admin command line) import records an origin too: it is
// about where data came from, not about who may import.
func TestImportWithoutOptionsRecordsOrigin(t *testing.T) {
	archive := archiveWithMixedEntries(t)
	dstObj, dstMeta, _ := newTestEnv(t)
	if err := Import(archive, dstObj, dstMeta); err != nil {
		t.Fatal(err)
	}
	for _, e := range readDestLog(t, dstMeta) {
		if e["origin"] != "bob" {
			t.Errorf("entry %v: origin = %v, want bob", e["op"], e["origin"])
		}
	}
}
