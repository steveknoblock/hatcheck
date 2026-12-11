package metadata

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// The metadata log begins with a single JSON object that names the file's
// format and version, the way a doctype or magic number does:
//
//	{"format":"hatcheck-log","version":1,"created":"2026-12-10T15:00:00Z"}
//
// Every following line is one Entry. The header is not an entry: it is
// never added to Store.Log, never passed to an index and never exported.
// A reader checks it before parsing anything else, so a build that meets
// a log written in a newer format refuses it with a clear message instead
// of misreading it.
//
// LogVersion is the newest format this build understands. Raise it only
// when the encoding of the file or the meaning of its entries changes in a
// way older builds would misread.
const (
	LogFormat  = "hatcheck-log"
	LogVersion = 1
)

// LogHeader is the first line of the metadata log.
type LogHeader struct {
	Format  string    `json:"format"`
	Version int       `json:"version"`
	Created time.Time `json:"created"`
}

// NewLogHeader returns a header for the current format, recording when the
// log was created.
func NewLogHeader(created time.Time) LogHeader {
	return LogHeader{Format: LogFormat, Version: LogVersion, Created: created.UTC()}
}

// Line returns the header as one compact JSON line, newline included.
func (h LogHeader) Line() []byte {
	data, err := json.Marshal(h)
	if err != nil {
		// A struct of a string, an int and a time cannot fail to marshal.
		panic(fmt.Sprintf("metadata: encoding log header: %v", err))
	}
	return append(data, '\n')
}

// SplitLogHeader looks at the first non-blank line of an NDJSON log. If it
// is a header, the header is returned along with the data after it. If it
// is not (a log written before headers existed), the header is nil and
// the data is returned whole. An error means the header is present but
// this build must not read the file: another format, or a newer version.
//
// A first line that is not valid JSON is not treated as a header; the
// entry parser reports it in the usual way.
func SplitLogHeader(data []byte) (*LogHeader, []byte, error) {
	start := 0
	for start < len(data) {
		end := bytes.IndexByte(data[start:], '\n')
		var line, rest []byte
		if end < 0 {
			line, rest = data[start:], nil
		} else {
			line, rest = data[start:start+end], data[start+end+1:]
		}
		if len(bytes.TrimSpace(line)) == 0 {
			if end < 0 {
				break
			}
			start += end + 1
			continue
		}

		var probe struct {
			Format  *string   `json:"format"`
			Version int       `json:"version"`
			Created time.Time `json:"created"`
		}
		if err := json.Unmarshal(bytes.TrimRight(line, "\r"), &probe); err != nil || probe.Format == nil {
			return nil, data, nil
		}
		h := &LogHeader{Format: *probe.Format, Version: probe.Version, Created: probe.Created}
		if h.Format != LogFormat {
			return nil, nil, fmt.Errorf("not a Hatcheck metadata log: header names format %q, expected %q", h.Format, LogFormat)
		}
		if h.Version < 1 {
			return nil, nil, fmt.Errorf("invalid metadata log header: version %d", h.Version)
		}
		if h.Version > LogVersion {
			return nil, nil, fmt.Errorf("metadata log is format version %d, but this build supports up to version %d; rebuild from newer source", h.Version, LogVersion)
		}
		return h, rest, nil
	}
	return nil, data, nil
}

// WriteFileAtomic writes data to path through a temporary file in the same
// directory, synced and then renamed into place, so a crash leaves either
// the old file or the new one and never a partial mix. The directory is
// flushed after the rename so the new name itself survives a power cut.
func WriteFileAtomic(path string, data []byte, perm os.FileMode) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, perm)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return syncDir(filepath.Dir(path))
}

// syncDir flushes a directory, making renames and new files in it durable.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	if err := d.Sync(); err != nil {
		d.Close()
		return err
	}
	return d.Close()
}
