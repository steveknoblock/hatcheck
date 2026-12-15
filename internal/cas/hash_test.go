package cas

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidHash(t *testing.T) {
	good := strings.Repeat("0123456789abcdef", 4)
	if !ValidHash(good) {
		t.Errorf("ValidHash(%q) = false", good)
	}
	for _, bad := range []string{
		"", "abc", good[1:], good + "0", strings.ToUpper(good),
		good[:63] + "g", good[:63] + "/", good[:63] + "\x00",
		"..//../" + good[:57],
	} {
		if ValidHash(bad) {
			t.Errorf("ValidHash(%q) = true", bad)
		}
	}
}

func TestFetchStaysInsideTheStore(t *testing.T) {
	store, cleanup := testStore(t)
	defer cleanup()

	secret := filepath.Join(filepath.Dir(store.objPath), filepath.Base(store.objPath)+"-secret")
	if err := os.WriteFile(secret, []byte("secret"), 0600); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(secret)

	for _, hash := range []string{
		"..//../" + filepath.Base(secret),
		"../" + filepath.Base(secret),
		"ab/../../../" + filepath.Base(secret),
	} {
		if got, err := store.Fetch(hash); err == nil {
			t.Errorf("Fetch(%q) = %q, want an error", hash, got)
		}
	}
}
