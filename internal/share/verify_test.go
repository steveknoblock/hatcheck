package share

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// verifyStore writes one object and a log holding the given lines, where
// %s in a line is replaced by the object's hash.
func verifyStore(t *testing.T, lines ...string) (objPath, metaPath, objFile string) {
	t.Helper()
	dir := t.TempDir()
	objPath, metaPath = filepath.Join(dir, "objects"), filepath.Join(dir, "metadata")
	sum := sha256.Sum256([]byte("a note"))
	hash := hex.EncodeToString(sum[:])
	objFile = filepath.Join(objPath, hash[:2], hash[2:])
	for _, d := range []string{filepath.Dir(objFile), metaPath} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(objFile, []byte("a note"), 0644); err != nil {
		t.Fatal(err)
	}
	log := ""
	for _, l := range lines {
		log += strings.ReplaceAll(l, "%s", hash) + "\n"
	}
	if err := os.WriteFile(filepath.Join(metaPath, "log.json"), []byte(log), 0644); err != nil {
		t.Fatal(err)
	}
	return objPath, metaPath, objFile
}

const stashLine = `{"op":"stash","payload":{"hash":"%s"}}`

func TestVerify(t *testing.T) {
	gone := strings.Repeat("0", 64)
	cases := []struct {
		name    string
		lines   []string
		damage  func(objFile string) error
		problem string // "" means sound
	}{
		{name: "sound", lines: []string{stashLine}},
		{name: "interrupted last line", lines: []string{stashLine, `{"op":"sta`}},
		{name: "broken line in the middle", lines: []string{`{"op":"sta`, stashLine}, problem: "unreadable log entry 1"},
		{name: "emptied object", lines: []string{stashLine}, problem: "damaged object",
			damage: func(f string) error { return os.WriteFile(f, nil, 0644) }},
		{name: "deleted object", lines: []string{stashLine}, problem: "missing object", damage: os.Remove},
		{name: "name pointing nowhere", problem: "name-create deep/notebook/ai",
			lines: []string{stashLine, fmt.Sprintf(`{"op":"name-create","payload":{"label":"deep/notebook/ai","hash":"%s"}}`, gone)}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			objPath, metaPath, objFile := verifyStore(t, c.lines...)
			if c.damage != nil {
				if err := c.damage(objFile); err != nil {
					t.Fatal(err)
				}
			}
			r, err := Verify(objPath, metaPath)
			if err != nil {
				t.Fatal(err)
			}
			got := strings.Join(r.Problems, "\n")
			if c.problem == "" && got != "" || !strings.Contains(got, c.problem) {
				t.Errorf("problems = %q, want %q", got, c.problem)
			}
		})
	}
}

func TestVerifyWithoutLog(t *testing.T) {
	objPath, metaPath, _ := verifyStore(t)
	if err := os.Remove(filepath.Join(metaPath, "log.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := Verify(objPath, metaPath); err == nil {
		t.Error("want an error for a store with no log")
	}
}
