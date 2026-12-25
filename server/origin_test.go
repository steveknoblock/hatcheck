package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/steveknoblock/hatcheck/internal/metadata"
)

// Queries, relations and names all say what came from an import, so that an
// application can keep it apart from the user's own data.
func TestImportedDataIsToldApart(t *testing.T) {
	meta, err := metadata.New(t.TempDir(), metadata.DefaultIndexes()...)
	if err != nil {
		t.Fatal(err)
	}
	hashOf := func(s string) string {
		sum := sha256.Sum256([]byte(s))
		return hex.EncodeToString(sum[:])
	}
	at := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	var entries []metadata.Entry
	add := func(op, origin string, p any) {
		b, _ := json.Marshal(p)
		at = at.Add(time.Second)
		entries = append(entries, metadata.Entry{Op: op, Created: at, Origin: origin, Payload: b})
	}
	mine, theirs := hashOf("mine"), hashOf("theirs")
	add(metadata.OpStash, "", metadata.StashPayload{Hash: mine, Tags: []string{"ideas"}})
	add(metadata.OpStash, "alice", metadata.StashPayload{Hash: theirs, Tags: []string{"ideas"}})
	// A payload cannot claim to have been made here.
	add(metadata.OpRelation, "alice", metadata.RelationPayload{Hash: hashOf("r"), From: mine, Rel: "x", To: "y", Origin: ""})
	add(metadata.OpNameCreate, "alice", metadata.NamePayload{Label: "u1/alice/n", Hash: theirs})
	add(metadata.OpNameCreate, "alice", metadata.NamePayload{Label: "u1/later", Hash: theirs})
	add(metadata.OpNameUpdate, "", metadata.NamePayload{Label: "u1/later", Hash: mine})
	if _, err := meta.AppendNew(entries); err != nil {
		t.Fatal(err)
	}

	get := func(h func(http.ResponseWriter, *http.Request, *metadata.Store, VerifiedRequest), url string, into any) {
		rec := httptest.NewRecorder()
		h(rec, httptest.NewRequest(http.MethodGet, url, nil), meta, VerifiedRequest{})
		if err := json.Unmarshal(rec.Body.Bytes(), into); err != nil {
			t.Fatalf("%s: %v: %s", url, err, rec.Body)
		}
	}

	var all, own []string
	get(queryHandler, "/query?index=tag&key=ideas", &all)
	get(queryHandler, "/query?index=tag&key=ideas&own=1", &own)
	if len(all) != 2 || len(own) != 1 || own[0] != mine {
		t.Errorf("all %v, own %v", all, own)
	}

	var rels struct {
		Outgoing []metadata.RelationPayload `json:"outgoing"`
	}
	get(relationsHandler, "/relations?hash="+mine, &rels)
	if len(rels.Outgoing) != 1 || rels.Outgoing[0].Origin != "alice" {
		t.Errorf("relations %+v", rels.Outgoing)
	}
	if got := meta.RelationStamps(map[string]bool{"x": true}); len(got) != 0 {
		t.Errorf("an imported switch was counted: %v", got)
	}

	var names []struct{ Label, Origin string }
	get(namesHandler, "/names?namespace=u1", &names)
	got := map[string]string{}
	for _, n := range names {
		got[n.Label] = n.Origin
	}
	if got["alice/n"] != "alice" || got["later"] != "" {
		t.Errorf("names %v", got)
	}
}
