// Package allowlist decides which signed-in users may use the server.
// Signing in proves who someone is; this list says whether they are welcome.
package allowlist

import (
	"errors"
	"strings"
)

// Anyone is the entry that lets in every signed-in user.
const Anyone = "*"

// List is a set of allowed user IDs. The zero value allows nobody.
type List struct {
	ids    map[string]bool
	anyone bool
}

// Parse reads a comma-separated list of user IDs. An empty list is an error,
// so that leaving the setting out never lets everyone in by accident.
func Parse(s string) (List, error) {
	l := List{ids: make(map[string]bool)}
	for _, id := range strings.Split(s, ",") {
		switch id = strings.TrimSpace(id); id {
		case "":
		case Anyone:
			l.anyone = true
		default:
			l.ids[id] = true
		}
	}
	if !l.anyone && len(l.ids) == 0 {
		return List{}, errors.New("no user IDs listed")
	}
	return l, nil
}

// Allows reports whether the user with this ID may use the server. IDs must
// match exactly. A user with no ID is never allowed.
func (l List) Allows(id string) bool {
	return id != "" && (l.anyone || l.ids[id])
}

// Open reports whether every signed-in user is allowed.
func (l List) Open() bool { return l.anyone }

// Len is the number of user IDs listed.
func (l List) Len() int { return len(l.ids) }
