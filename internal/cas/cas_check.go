package cas

import "os"

// HashOf returns the hash this store would give content, without storing it.
func (store *Store) HashOf(content string) string {
	return store.hashFunc(content)
}

// Has reports whether an object with this hash is stored.
func (store *Store) Has(hash string) bool {
	if !ValidHash(hash) {
		return false
	}
	_, err := os.Stat(store.pathFor(hash))
	return err == nil
}
