package appkeys

import (
	"strings"
	"testing"
)

const (
	keyA = "aaaaaaaaaaaaaaaaaaaa"
	keyB = "bbbbbbbbbbbbbbbbbbbb"
)

func TestParseAndLookup(t *testing.T) {
	r, err := Parse(" deep=" + keyA + " , reader-2=" + keyB + ",")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(r.Names(), ","); got != "deep,reader-2" {
		t.Errorf("Names = %q", got)
	}
	for key, want := range map[string]string{keyA: "deep", keyB: "reader-2", "": Direct} {
		if name, ok := r.Lookup(key); !ok || name != want {
			t.Errorf("Lookup(%q) = %q, %v; want %q", key, name, ok, want)
		}
	}
	for _, key := range []string{"nope", keyA + "x", keyA[:len(keyA)-1]} {
		if name, ok := r.Lookup(key); ok {
			t.Errorf("Lookup(%q) accepted as %q", key, name)
		}
	}
}

func TestEmptyRegistry(t *testing.T) {
	r, err := Parse("")
	if err != nil {
		t.Fatal(err)
	}
	if name, ok := r.Lookup(""); !ok || name != Direct {
		t.Errorf("empty key = %q, %v", name, ok)
	}
	if _, ok := r.Lookup(keyA); ok {
		t.Error("a key was accepted by an empty registry")
	}
	var zero Registry
	if _, ok := zero.Lookup(keyA); ok {
		t.Error("a key was accepted by the zero registry")
	}
}

func TestParseRefuses(t *testing.T) {
	for name, in := range map[string]string{
		"no key":         "deep",
		"empty key":      "deep=",
		"empty name":     "=" + keyA,
		"short key":      "deep=short",
		"upper case":     "Deep=" + keyA,
		"space in name":  "my app=" + keyA,
		"reserved":       "direct=" + keyA,
		"duplicate name": "deep=" + keyA + ",deep=" + keyB,
		"duplicate key":  "deep=" + keyA + ",other=" + keyA,
	} {
		if _, err := Parse(in); err == nil {
			t.Errorf("%s: Parse(%q) succeeded", name, in)
		}
	}
}

func TestKeyMayContainEquals(t *testing.T) {
	r, err := Parse("deep=" + keyA + "==")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := r.Lookup(keyA + "=="); !ok {
		t.Error("key with trailing = not accepted")
	}
}
