package allowlist

import "testing"

func TestAllows(t *testing.T) {
	l, err := Parse(" user-a , user-b,")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"user-a", "user-b"} {
		if !l.Allows(id) {
			t.Errorf("Allows(%q) = false", id)
		}
	}
	for _, id := range []string{"", "user-c", "USER-A", "user-", "user-a,user-b", "user-a ", "*"} {
		if l.Allows(id) {
			t.Errorf("Allows(%q) = true", id)
		}
	}
	if l.Open() || l.Len() != 2 {
		t.Errorf("Open = %v, Len = %d", l.Open(), l.Len())
	}
}

func TestEmptyListIsRefused(t *testing.T) {
	for _, s := range []string{"", "  ", ",", " , "} {
		if _, err := Parse(s); err == nil {
			t.Errorf("Parse(%q): want an error", s)
		}
	}
	var zero List
	if zero.Allows("user-a") {
		t.Error("the zero List allows a user")
	}
}

func TestAnyone(t *testing.T) {
	l, err := Parse("*")
	if err != nil {
		t.Fatal(err)
	}
	if !l.Allows("someone") || !l.Open() {
		t.Error("* should allow any signed-in user")
	}
	if l.Allows("") {
		t.Error("a user with no ID is allowed")
	}
}
