// Package verify checks that a store on disk is complete and undamaged.
package verify

import (
	"bytes"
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
	"github.com/steveknoblock/hatcheck/internal/metadata"
)

// Report is the result of checking a store on disk.
type Report struct {
	Objects  int      // object files checked
	Entries  int      // log entries read
	Problems []string // empty if the store is sound
}

// Store checks a store without changing it: every object file's content
// matches the hash it is named for, every log line is readable, and every
// object the log says was stored is present. A broken last line is an
// interrupted write, not a committed entry, and is ignored as it is at boot.
//
// The from and to of a relation are not required to be objects in the store.
func Store(objPath, metaPath string) (Report, error) {
	var r Report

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

// readLog reads the live store's on-disk log: a header line followed by
// NDJSON (one compact JSON entry per line). This package works directly
// off the raw log, independent of a running Store, but takes the header
// rules from internal/metadata so there is one definition of which log
// formats are readable. The header is checked and left out; only entries
// are returned. A log written before headers existed is read as entries
// from its first line.
//
// A store that has never been opened via metadata.Store.load() could
// still be sitting in the older single-JSON-array format, so that shape
// is also accepted here for safety — but nothing in this package ever
// writes that format back out.
func readLog(metaPath string) ([]json.RawMessage, error) {
	logPath := filepath.Join(metaPath, "log.json")
	data, err := os.ReadFile(logPath)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return nil, nil
	}

	if trimmed := bytes.TrimLeft(data, " \t\r\n"); len(trimmed) > 0 && trimmed[0] == '[' {
		var entries []json.RawMessage
		if err := json.Unmarshal(data, &entries); err != nil {
			return nil, err
		}
		return entries, nil
	}

	_, data, err = metadata.SplitLogHeader(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", logPath, err)
	}

	var entries []json.RawMessage
	for _, line := range bytes.Split(data, []byte("\n")) {
		line = bytes.TrimRight(line, "\r")
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		entries = append(entries, append([]byte(nil), line...))
	}

	// A last line that isn't valid JSON is an interrupted write (a crash
	// mid-append), not a committed entry; the store drops it the same way
	// and trims it from the file on its next boot. Skip it here so a
	// check run before that boot still works. The file is not changed.
	if n := len(entries); n > 0 && !json.Valid(entries[n-1]) {
		entries = entries[:n-1]
	}
	return entries, nil
}
