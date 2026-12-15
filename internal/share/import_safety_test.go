package share

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// writeArchive writes a tar.gz holding a manifest and the given entry.
func writeArchive(t *testing.T, path string, hdr tar.Header, content string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz := gzip.NewWriter(f)
	defer gz.Close()
	tw := tar.NewWriter(gz)
	defer tw.Close()
	if err := writeBytes(tw, "manifest.json", []byte(`{"source":"x","version":"1"}`)); err != nil {
		t.Fatal(err)
	}
	hdr.Mode = 0644
	hdr.Size = int64(len(content))
	if err := tw.WriteHeader(&hdr); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte(content)); err != nil {
		t.Fatal(err)
	}
}

func TestImport_RefusesPathsOutsideTheStore(t *testing.T) {
	for _, name := range []string{
		"objects/../../escaped",
		"objects/aa/../../../escaped",
		"objects//escaped",
		"objects/aa/bb/cc",
		"objects/escaped",
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			objPath := filepath.Join(root, "store", "objects")
			metaPath := filepath.Join(root, "store", "metadata")
			archive := filepath.Join(t.TempDir(), "bad.tar.gz")
			writeArchive(t, archive, tar.Header{Name: name, Typeflag: tar.TypeReg}, "bad")

			if err := Import(archive, objPath, metaPath); err == nil {
				t.Error("want the import refused")
			}
			var written []string
			filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
				if err == nil && !info.IsDir() {
					written = append(written, p)
				}
				return nil
			})
			if len(written) != 0 {
				t.Errorf("files written: %v", written)
			}
		})
	}
}

func TestImport_FailedFlushAddsNoEntries(t *testing.T) {
	srcObj, srcMeta, dir := newTestEnv(t)
	writeObject(t, srcObj, "aabbcc0000000000000000000000000000000000000000000000000000000000", "a note")
	writeLog(t, srcMeta, []map[string]interface{}{stashEntry("aabbcc0000000000000000000000000000000000000000000000000000000000", nil)})
	archive := filepath.Join(dir, "out.tar.gz")
	if err := Export(srcObj, srcMeta, "bob", "", "", archive); err != nil {
		t.Fatal(err)
	}

	dstObj, dstMeta, _ := newTestEnv(t)
	writeLog(t, dstMeta, []map[string]interface{}{stashEntry("ddeeff0000000000000000000000000000000000000000000000000000000000", nil)})
	original := syncLog
	syncLog = func(*os.File) error { return errors.New("disk full") }
	defer func() { syncLog = original }()

	if err := Import(archive, dstObj, dstMeta); err == nil {
		t.Fatal("want an error when the flush fails")
	}
	after, err := readLog(dstMeta)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != 1 || !bytes.Contains(after[0], []byte("ddeeff0000000000000000000000000000000000000000000000000000000000")) {
		t.Errorf("log entries after a failed import: %s", after)
	}
}
