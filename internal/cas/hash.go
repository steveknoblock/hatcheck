package cas

// HashLen is the length of an object's hash: SHA-256 as lowercase hex.
const HashLen = 64

// ValidHash reports whether s is a plain hash: exactly HashLen characters,
// each 0-9 or a-f. An object's path is built from its hash, so anything that
// came from outside must pass this before it is used as one. Otherwise a
// "hash" such as "..//../.env" reads a file outside the store.
func ValidHash(s string) bool {
	if len(s) != HashLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
