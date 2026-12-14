package cas

import (
	"os"
	"path/filepath"
	"strings"
)

// tempPrefix starts the name of an object still being written. A crash can
// leave such a file behind. It is not an object, and it is safe to delete
// when no server is running.
const tempPrefix = ".tmp-"

// IsTemp reports whether a file name in the object store is an unfinished
// write, which anything walking the store should skip.
func IsTemp(name string) bool {
	return strings.HasPrefix(name, tempPrefix)
}

// WriteObject writes an object file at path, a file in a shard directory of
// the store. The data goes to a temporary file, is flushed, and is renamed
// into place, so path only ever holds nothing, its old content or all of
// data. The object is on disk when WriteObject returns.
func WriteObject(path string, data []byte) (err error) {
	shard := filepath.Dir(path)
	if err := os.MkdirAll(shard, 0755); err != nil {
		return err
	}

	f, err := os.CreateTemp(shard, tempPrefix+"*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() {
		if err != nil {
			f.Close()
			os.Remove(tmp)
		}
	}()

	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Chmod(0644); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	return syncShard(shard)
}

// syncShard flushes a shard directory and the store directory above it, so
// that a new object's name, and a new shard, survive a power cut.
func syncShard(shard string) error {
	for _, dir := range []string{shard, filepath.Dir(shard)} {
		d, err := os.Open(dir)
		if err != nil {
			return err
		}
		err = d.Sync()
		if cerr := d.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return err
		}
	}
	return nil
}
