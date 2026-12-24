package main

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/steveknoblock/hatcheck/internal/cas"
	"github.com/steveknoblock/hatcheck/internal/metadata"
)

// A full export carries the whole log, capability tokens included, so only
// an admin may ask for one.
func TestFullExportNeedsAdmin(t *testing.T) {
	dir := t.TempDir()
	objPath, metaPath := dir+"/objects", dir+"/metadata"
	objs, err := cas.New(objPath, func(c string) string {
		s := sha256.Sum256([]byte(c))
		return hex.EncodeToString(s[:])
	})
	if err != nil {
		t.Fatal(err)
	}
	meta, err := metadata.New(metaPath, metadata.DefaultIndexes()...)
	if err != nil {
		t.Fatal(err)
	}
	hash, err := objs.Stash("a document")
	if err != nil {
		t.Fatal(err)
	}
	if err := meta.AppendStash(hash, 10, "a document"); err != nil {
		t.Fatal(err)
	}
	if err := meta.AppendNameCreate("u1/notes", hash); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		query, perm string
		want        int
	}{
		{"source=x", PermRead, http.StatusForbidden},
		{"source=x", PermWrite, http.StatusForbidden},
		{"source=x&name=&namespace=", PermRead, http.StatusForbidden},
		{"source=x", PermAdmin, http.StatusOK},
		{"source=x&namespace=u1", PermRead, http.StatusOK},
		{"source=x&name=u1/notes", PermRead, http.StatusOK},
	}
	for _, c := range cases {
		req := httptest.NewRequest(http.MethodGet, "/export?"+c.query, nil)
		rec := httptest.NewRecorder()
		vr := VerifiedRequest{Principal: "u1", Capability: metadata.CapabilityPayload{Perm: c.perm}}
		exportHandler(rec, req, objPath, metaPath, vr)
		if rec.Code != c.want {
			t.Errorf("%s with %s: status %d, want %d: %s", c.query, c.perm, rec.Code, c.want, rec.Body)
		}
	}
}
