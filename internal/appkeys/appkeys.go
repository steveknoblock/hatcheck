// Package appkeys identifies which application a request comes from.
//
// An app key does not grant access to anything. Signing in still says who the
// person is, and capabilities still say what they may do. The key only says
// "this request came from Deep" (or another registered application), so the
// server can give each application its own share of the rate limits.
package appkeys

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// Header is the request header an application sends its key in.
const Header = "X-App-Key"

// Direct is the name given to requests that carry no app key, such as the
// Hatcheck UI and scripts. It cannot be registered as an application.
const Direct = "direct"

// MinKeyLen is the shortest key accepted, so a guessable key is refused at
// startup instead of being quietly accepted.
const MinKeyLen = 16

// Registry maps app keys to application names. The zero value has no
// applications, so every request is Direct and any key presented is unknown.
type Registry struct {
	apps []app
}

type app struct {
	name string
	key  []byte
}

// Parse reads a comma-separated list of name=key pairs, such as
// "deep=KEY1,reader=KEY2". An empty string is a valid, empty registry.
// Names are lowercase letters, digits, '-' and '_'. Each name and each key
// may appear only once.
func Parse(s string) (Registry, error) {
	var r Registry
	names := make(map[string]bool)
	keys := make(map[string]bool)
	for _, pair := range strings.Split(s, ",") {
		if pair = strings.TrimSpace(pair); pair == "" {
			continue
		}
		name, key, ok := strings.Cut(pair, "=")
		name, key = strings.TrimSpace(name), strings.TrimSpace(key)
		switch {
		case !ok || name == "" || key == "":
			return Registry{}, errors.New("each entry must look like name=key")
		case !validName(name):
			return Registry{}, fmt.Errorf("app name %q may use only lowercase letters, digits, '-' and '_'", name)
		case name == Direct:
			return Registry{}, fmt.Errorf("app name %q is reserved", Direct)
		case names[name]:
			return Registry{}, fmt.Errorf("app name %q is listed twice", name)
		case keys[key]:
			return Registry{}, fmt.Errorf("app %q uses a key that another app already uses", name)
		case len(key) < MinKeyLen:
			return Registry{}, fmt.Errorf("the key for app %q must be at least %d characters", name, MinKeyLen)
		}
		names[name], keys[key] = true, true
		r.apps = append(r.apps, app{name: name, key: []byte(key)})
	}
	return r, nil
}

func validName(s string) bool {
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

// Lookup returns the application name for a key. An empty key is the Direct
// application. A key that is not registered returns ok=false. Every
// registered key is compared in constant time.
func (r Registry) Lookup(key string) (name string, ok bool) {
	if key == "" {
		return Direct, true
	}
	found := ""
	for _, a := range r.apps {
		if subtle.ConstantTimeCompare([]byte(key), a.key) == 1 {
			found = a.name
		}
	}
	return found, found != ""
}

// Names lists the registered application names, sorted. Keys are never listed.
func (r Registry) Names() []string {
	out := make([]string, 0, len(r.apps))
	for _, a := range r.apps {
		out = append(out, a.name)
	}
	sort.Strings(out)
	return out
}
