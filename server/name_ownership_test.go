package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveknoblock/hatcheck/internal/metadata"
)

const ownerTestHash = "aabbcc001122334455667788990011aa00000000000000000000000000000000"

func TestOwnsName(t *testing.T) {
	cases := []struct {
		principal, label string
		want             bool
	}{
		{"u1", "u1/deep/notebook/ideas", true},
		{"u1", "u1/x", true},
		{"u1", "u10/x", false},               // another user whose ID starts the same
		{"u10", "u1/x", false},               //
		{"u1", "u1", false},                  // no slash: not inside the user's area
		{"u1", "u1x/y", false},               //
		{"u1", "deep/notebook/ideas", false}, // made before ownership existed
		{"u1", "U1/x", false},                // IDs match exactly
		{"", "/x", false},                    // no user owns anything
		{"", "x", false},                     //
		{"a/b", "a/b/c", false},              // an ID containing a slash owns nothing
		{"u1", "../u1/x", false},             //
	}
	for _, c := range cases {
		if got := ownsName(c.principal, c.label); got != c.want {
			t.Errorf("ownsName(%q, %q) = %v, want %v", c.principal, c.label, got, c.want)
		}
	}
}

func nameRequest(namespace, label string) *http.Request {
	return httptest.NewRequest(http.MethodPost,
		"/name?namespace="+namespace+"&label="+label+"&hash="+ownerTestHash, nil)
}

func vrUser(principal string, perm string) VerifiedRequest {
	return VerifiedRequest{
		Principal:  principal,
		Capability: metadata.CapabilityPayload{Hash: ownerTestHash, Perm: perm},
	}
}

func TestNameHandlerRefusesOtherUsersNames(t *testing.T) {
	_, _, _, meta := newTestEnv(t)

	// Alice owns her notebook name.
	w := httptest.NewRecorder()
	nameHandler(w, nameRequest("alice/deep/notebook", "ideas"), meta, vrUser("alice", PermWrite))
	if w.Code != http.StatusOK {
		t.Fatalf("alice creating her own name: %d %s", w.Code, w.Body.String())
	}

	// Mallory, who holds a perfectly good write capability for his own
	// content, cannot repoint it.
	bad := vrUser("mallory", PermWrite)
	bad.Capability.Hash = "*"
	w = httptest.NewRecorder()
	nameHandler(w, nameRequest("alice/deep/notebook", "ideas"), meta, bad)
	if w.Code != http.StatusForbidden {
		t.Errorf("mallory repointing alice's name: %d, want 403", w.Code)
	}
	if got := meta.Query("name", "alice/deep/notebook/ideas"); len(got) != 1 || got[0] != ownerTestHash {
		t.Errorf("name now points at %v, want it unchanged", got)
	}

	// Nor can he create names in a namespace that merely looks like hers.
	for _, ns := range []string{"alic", "alice2", "ALICE", "deep/notebook"} {
		w = httptest.NewRecorder()
		nameHandler(w, nameRequest(ns, "x"), meta, bad)
		if w.Code != http.StatusForbidden {
			t.Errorf("mallory naming into %q: %d, want 403", ns, w.Code)
		}
	}
}

func TestNameHandlerLegacyNamesNeedAnAdmin(t *testing.T) {
	_, _, _, meta := newTestEnv(t)
	meta.AppendNameCreate("deep/notebook/ideas", "bbccdd112233445566778899001122bb00000000000000000000000000000000")

	w := httptest.NewRecorder()
	nameHandler(w, nameRequest("deep/notebook", "ideas"), meta, vrUser("alice", PermWrite))
	if w.Code != http.StatusForbidden {
		t.Errorf("ordinary user changing a legacy name: %d, want 403", w.Code)
	}

	admin := vrUser("root", PermAdmin)
	admin.Capability.Hash = "*"
	w = httptest.NewRecorder()
	nameHandler(w, nameRequest("deep/notebook", "ideas"), meta, admin)
	if w.Code != http.StatusOK {
		t.Errorf("admin changing a legacy name: %d %s", w.Code, w.Body.String())
	}
	if got := meta.Query("name", "deep/notebook/ideas"); len(got) != 1 || got[0] != ownerTestHash {
		t.Errorf("legacy name points at %v after the admin's change", got)
	}
}

// logOwners returns the owner of each entry in the log, by op.
func logOwners(t *testing.T, metaPath string) map[string][]string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(metaPath, "log.json"))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]string{}
	for _, line := range strings.Split(string(data), "\n") {
		if line == "" {
			continue
		}
		var e struct{ Op, Owner string }
		if err := json.Unmarshal([]byte(line), &e); err != nil || e.Op == "" {
			continue // header
		}
		out[e.Op] = append(out[e.Op], e.Owner)
	}
	return out
}

func TestCreationHandlersRecordTheOwner(t *testing.T) {
	store, _, metaPath, meta := newTestEnv(t)
	vr := VerifiedRequest{Principal: "alice"}

	// stash
	w := httptest.NewRecorder()
	stashHandler(w, httptest.NewRequest(http.MethodPost, "/stash", strings.NewReader("a post")), store, meta, serverTestKey, testConfig(), vr)
	if w.Code != http.StatusCreated {
		t.Fatalf("stash: %d", w.Code)
	}
	var st stashResponse
	json.Unmarshal(w.Body.Bytes(), &st)

	// relation
	w = httptest.NewRecorder()
	body := `{"from":"` + st.Hash + `","rel":"archived-in","to":"ideas:1"}`
	relationHandler(w, httptest.NewRequest(http.MethodPost, "/relation", strings.NewReader(body)), store, meta, serverTestKey, testConfig(), vr)
	if w.Code != http.StatusCreated {
		t.Fatalf("relation: %d %s", w.Code, w.Body.String())
	}

	// collection
	w = httptest.NewRecorder()
	collectionHandler(w, httptest.NewRequest(http.MethodPost, "/collection", strings.NewReader(`["`+st.Hash+`"]`)), store, meta, serverTestKey, testConfig(), vr)
	if w.Code != http.StatusCreated {
		t.Fatalf("collection: %d", w.Code)
	}

	// name
	w = httptest.NewRecorder()
	nameHandler(w, nameRequest("alice/notes", "n"), meta, vrUser("alice", PermWrite))
	if w.Code != http.StatusOK {
		t.Fatalf("name: %d %s", w.Code, w.Body.String())
	}

	owners := logOwners(t, metaPath)
	for _, op := range []string{"stash", "relation", "collection", "name-create"} {
		if got := owners[op]; len(got) == 0 {
			t.Errorf("no %s entries in the log", op)
			continue
		} else {
			for _, o := range got {
				if o != "alice" {
					t.Errorf("%s entry owner = %q, want alice", op, o)
				}
			}
		}
	}
	rels := meta.RelationsByPredicate("archived-in")
	if len(rels) != 1 || rels[0].Owner != "alice" {
		t.Errorf("relation read back as %+v, want owner alice", rels)
	}
}

// A relation body that names an owner must not make the relation look
// like someone else's.
func TestRelationBodyCannotClaimAnOwner(t *testing.T) {
	store, _, _, meta := newTestEnv(t)
	body := `{"from":"a","rel":"supersedes","to":"b","owner":"alice"}`
	w := httptest.NewRecorder()
	relationHandler(w, httptest.NewRequest(http.MethodPost, "/relation", strings.NewReader(body)), store, meta, serverTestKey, testConfig(), VerifiedRequest{Principal: "mallory"})
	if w.Code != http.StatusCreated {
		t.Fatalf("relation: %d %s", w.Code, w.Body.String())
	}
	rels := meta.RelationsByPredicate("supersedes")
	if len(rels) != 1 || rels[0].Owner != "mallory" {
		t.Errorf("relation read back as %+v, want owner mallory", rels)
	}
}

func TestWhoamiReturnsTheCallersOwnIdentity(t *testing.T) {
	w := httptest.NewRecorder()
	whoamiHandler(w, httptest.NewRequest(http.MethodGet, "/whoami", nil),
		VerifiedRequest{Principal: "alice", Email: "a@example.com", App: "deep"})
	if w.Code != http.StatusOK {
		t.Fatalf("status %d", w.Code)
	}
	var got map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["user_id"] != "alice" || got["email"] != "a@example.com" || got["app"] != "deep" {
		t.Errorf("got %v", got)
	}

	w = httptest.NewRecorder()
	whoamiHandler(w, httptest.NewRequest(http.MethodPost, "/whoami", nil), VerifiedRequest{Principal: "alice"})
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST: %d, want 405", w.Code)
	}
}
