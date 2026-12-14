package share

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"

	"github.com/steveknoblock/hatcheck/internal/cas"
)

// VerifyReport is the result of checking a store on disk.
type VerifyReport struct {
	Objects  int      // object files checked
	Entries  int      // log entries read
	Problems []string // empty if the store is sound
}

// Verify checks a store without changing it: every object file's content
// matches the hash it is named for, every log line is readable, and every
// object the log says was stored is present. A broken last line is an
// interrupted write, not a committed entry, and is ignored as it is at boot.
//
// The from and to of a relation are not required to be objects in the store.
func Verify(objPath, metaPath string) (VerifyReport, error) {
	var r VerifyReport

	present := make(map[string]bool)
	err := filepath.WalkDir(objPath, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || cas.IsTemp(d.Name()) {
			return nil
		}
		want := filepath.Base(filepath.Dir(path)) + d.Name()
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		h := sha256.New()
		if _, err := io.Copy(h, f); err != nil {
			return err
		}
		r.Objects++
		present[want] = true
		if hex.EncodeToString(h.Sum(nil)) != want {
			r.Problems = append(r.Problems, "damaged object (content does not match its hash): "+want)
		}
		return nil
	})
	if err != nil {
		return r, fmt.Errorf("reading objects: %w", err)
	}

	if _, err := os.Stat(filepath.Join(metaPath, "log.json")); err != nil {
		return r, fmt.Errorf("reading metadata log: %w", err)
	}
	entries, err := readLog(metaPath)
	if err != nil {
		return r, fmt.Errorf("reading metadata log: %w", err)
	}
	r.Entries = len(entries)

	missing := make(map[string]bool)
	for i, raw := range entries {
		var e struct {
			Op      string `json:"op"`
			Payload struct {
				Hash  string `json:"hash"`
				Label string `json:"label"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(raw, &e); err != nil {
			r.Problems = append(r.Problems, fmt.Sprintf("unreadable log entry %d: %v", i+1, err))
			continue
		}
		switch e.Op {
		case "stash", "collection", "relation", "name-create", "name-update":
			if !present[e.Payload.Hash] {
				what := e.Op
				if e.Payload.Label != "" {
					what += " " + e.Payload.Label
				}
				missing[fmt.Sprintf("missing object %q (%s)", e.Payload.Hash, what)] = true
			}
		}
	}
	for m := range missing {
		r.Problems = append(r.Problems, m)
	}
	sort.Strings(r.Problems)
	return r, nil
}
