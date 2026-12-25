package share

import (
	"path/filepath"
	"testing"
)

// An archive chooses its own source name, so it could aim at names the
// importing user already has. Those are left alone.
func TestImportWithNeverRepointsANameMadeHere(t *testing.T) {
	srcObj, srcMeta, srcDir := newTestEnv(t)
	theirs := "aabbcc001122334455667788990011aa00000000000000000000000000000000"
	writeObject(t, srcObj, theirs, "theirs")
	writeLog(t, srcMeta, []map[string]interface{}{
		stashEntry(theirs, nil),
		nameEntry("notebook/mine", theirs),
		nameEntry("notebook/new", theirs),
	})
	archive := filepath.Join(srcDir, "export.tar.gz")
	if err := Export(srcObj, srcMeta, "deep", "", "", archive); err != nil {
		t.Fatal(err)
	}

	dstObj, dstMeta, _ := newTestEnv(t)
	writeLog(t, dstMeta, []map[string]interface{}{nameEntry("u1/deep/notebook/mine", "my-hash")})
	opts := ImportOptions{Owner: "u1", NamePrefix: "u1/", ContentOnly: true}
	// Twice: an imported name may be updated by a later import.
	for i := 0; i < 2; i++ {
		if err := ImportWith(archive, dstObj, dstMeta, opts); err != nil {
			t.Fatal(err)
		}
	}

	mine, err := resolveNameFromLog("u1/deep/notebook/mine", dstMeta)
	if err != nil || mine != "my-hash" {
		t.Errorf("own name points to %q (%v)", mine, err)
	}
	added, err := resolveNameFromLog("u1/deep/notebook/new", dstMeta)
	if err != nil || added != theirs {
		t.Errorf("imported name points to %q (%v)", added, err)
	}
}
