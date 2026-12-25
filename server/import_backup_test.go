package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/steveknoblock/hatcheck/internal/cas"
	"github.com/steveknoblock/hatcheck/internal/metadata"
	"github.com/steveknoblock/hatcheck/internal/restore"
)

var shareDay = time.Date(2025, 5, 1, 12, 0, 0, 0, time.UTC)

// shareFile is a backup file from user "sender": one notebook note.
func shareFile(content string, at time.Time) []restore.Line {
	h := hashOfString(content)
	p, _ := json.Marshal(metadata.StashPayload{Hash: h, Size: 1, Tags: []string{"claimed"}})
	n, _ := json.Marshal(metadata.NamePayload{Label: "sender/deep/notebook/ideas", Hash: h})
	return []restore.Line{
		{Kind: restore.KindHeader, Format: restore.Format, Version: restore.Version, User: "sender"},
		{Kind: restore.KindObject, Hash: h, Content: content},
		{Kind: restore.KindEntry, Entry: &metadata.Entry{Op: metadata.OpStash, Created: at, Owner: "sender", Payload: p}},
		{Kind: restore.KindEntry, Entry: &metadata.Entry{Op: metadata.OpNameCreate, Created: at, Owner: "sender", Payload: n}},
	}
}

func doImport(t *testing.T, store *cas.Store, meta *metadata.Store, user, query string, lines []restore.Line) (int, restore.Result) {
	t.Helper()
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/import/backup"+query, strings.NewReader(restoreBody(t, lines...)))
	importBackupHandler(w, req, store, meta, bigPool(), VerifiedRequest{Principal: user})
	var res restore.Result
	if w.Code == http.StatusOK {
		if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
			t.Fatal(err)
		}
	}
	return w.Code, res
}

func TestImportBackupFilesItApart(t *testing.T) {
	store, _, _, meta := newTestEnv(t)
	file := shareFile("their note #ideas", shareDay)
	h := file[1].Hash

	code, res := doImport(t, store, meta, "me", "?from=ann&dry_run=1", file)
	if code != http.StatusOK || res.Objects.Added != 1 || res.Entries.Added != 1 || res.Names.Added != 1 {
		t.Fatalf("preview: %d %+v", code, res)
	}
	if len(meta.Log) != 0 || store.Has(h) {
		t.Fatal("a preview wrote something")
	}

	code, res = doImport(t, store, meta, "me", "?from=ann", file)
	if code != http.StatusOK || res.Entries.Added != 1 || res.Names.Added != 1 {
		t.Fatalf("import: %d %+v", code, res)
	}
	for _, e := range meta.Log {
		if e.Owner != "me" || e.Origin != "ann" || !e.Created.Equal(shareDay) {
			t.Errorf("entry: %+v", e)
		}
	}
	names := meta.NamesInNamespace("me/ann")
	if len(names) != 1 || names[0].Label != "deep/notebook/ideas" || names[0].Origin != "ann" {
		t.Errorf("names: %+v", names)
	}
	// Tags come from the content, not from what the file claims.
	if tags := meta.TagsForHash(h); len(tags) != 1 || tags[0] != "ideas" {
		t.Errorf("tags: %v", tags)
	}

	_, res = doImport(t, store, meta, "me", "?from=ann", file)
	if res.Objects.Added+res.Entries.Added+res.Names.Added != 0 {
		t.Errorf("second import added: %+v", res)
	}
}

func TestImportBackupLeavesYourOwnAlone(t *testing.T) {
	store, _, _, meta := newTestEnv(t)
	content := "a note we both have #mine"
	h, _ := store.Stash(content)
	if err := meta.AppendStashAs("me", h, len(content), content); err != nil {
		t.Fatal(err)
	}
	made := meta.CreatedAt(h)

	_, res := doImport(t, store, meta, "me", "?from=ann", shareFile(content, shareDay))
	if res.Entries.Added != 0 || res.Entries.Skipped != 1 {
		t.Errorf("own post stashed again: %+v", res)
	}
	if meta.CreatedAt(h) != made || meta.OriginOf(h) != "" {
		t.Error("an import changed a post made here")
	}

	// A name made here under the sender's area stops the import.
	if err := meta.AppendNameCreateAs("me", "me/bob/deep/notebook/ideas", h); err != nil {
		t.Fatal(err)
	}
	before := len(meta.Log)
	code, _ := doImport(t, store, meta, "me", "?from=bob", shareFile("other", shareDay))
	if code != http.StatusConflict || len(meta.Log) != before {
		t.Errorf("code %d, %d entries added", code, len(meta.Log)-before)
	}
}

// An older file imported after a newer one takes nothing back.
func TestImportBackupOnlyMovesForward(t *testing.T) {
	store, _, _, meta := newTestEnv(t)
	old := shareFile("first", shareDay)
	newer := shareFile("second", shareDay.Add(time.Hour))

	doImport(t, store, meta, "me", "?from=ann", old)
	_, res := doImport(t, store, meta, "me", "?from=ann", newer)
	if res.Names.Added != 1 {
		t.Fatalf("newer: %+v", res)
	}
	doImport(t, store, meta, "me", "?from=ann", old)
	got := meta.Query("name", "me/ann/deep/notebook/ideas")
	if len(got) != 1 || got[0] != newer[1].Hash {
		t.Errorf("name points to %v", got)
	}
}

// A file holding a copy of your own entry must not stop you restoring it.
func TestImportDoesNotBlockRestore(t *testing.T) {
	store, _, _, meta := newTestEnv(t)
	lines := restoreFixture(t, "me")
	// The same stash entry, to the nanosecond, sent to me by someone else
	// before I have restored it.
	theirs := restoreFixture(t, "sender")[:3]
	if _, res := doImport(t, store, meta, "me", "?from=ann", theirs); res.Entries.Added != 1 {
		t.Fatalf("import: %+v", res)
	}
	w := doRestore(store, meta, bigPool(), VerifiedRequest{Principal: "me"}, "", restoreBody(t, lines...))
	var res restore.Result
	json.Unmarshal(w.Body.Bytes(), &res)
	if res.Entries.Added != 1 || meta.OriginOf(lines[1].Hash) != "" {
		t.Errorf("restore: %d %+v", w.Code, res)
	}
}

func TestImportBackupRefuses(t *testing.T) {
	store, _, _, meta := newTestEnv(t)
	for _, q := range []string{"", "?from=", "?from=a/b", "?from=..", "?from=a%20b"} {
		if code, _ := doImport(t, store, meta, "me", q, shareFile("x", shareDay)); code != http.StatusBadRequest {
			t.Errorf("from %q: %d", q, code)
		}
	}
	lines := shareFile("x", shareDay)
	bad := *lines[2].Entry
	bad.Op = metadata.OpCapability
	other := *lines[2].Entry
	other.Owner = "third"
	name := *lines[3].Entry
	name.Payload, _ = json.Marshal(metadata.NamePayload{Label: "me/deep/notebook/ideas", Hash: lines[1].Hash})
	lines = append(lines[:2],
		restore.Line{Kind: restore.KindEntry, Entry: &bad},
		restore.Line{Kind: restore.KindEntry, Entry: &other},
		restore.Line{Kind: restore.KindEntry, Entry: &name})
	code, res := doImport(t, store, meta, "me", "?from=ann", lines)
	if code != http.StatusOK || res.Entries.Rejected != 2 || res.Names.Rejected != 1 || len(meta.Log) != 0 {
		t.Errorf("%d %+v", code, res)
	}
}

// Data is lost, a file is imported under a sender name that lands on the
// user's own notebook names, and then the user restores: theirs take over.
func TestRestoreTakesBackNamesAnImportUsed(t *testing.T) {
	for _, same := range []bool{true, false} {
		store, _, _, meta := newTestEnv(t)
		lines := restoreFixture(t, "me") // me/deep/notebook/ideas
		theirs := "their document"
		if same {
			theirs = lines[1].Content
		}
		// from=deep files their notebook/ideas at me/deep/notebook/ideas.
		file := shareFile(theirs, shareDay)
		file[3].Entry.Payload, _ = json.Marshal(metadata.NamePayload{Label: "sender/notebook/ideas", Hash: file[1].Hash})
		doImport(t, store, meta, "me", "?from=deep", file)

		w := doRestore(store, meta, bigPool(), VerifiedRequest{Principal: "me"}, "", restoreBody(t, lines...))
		var res restore.Result
		json.Unmarshal(w.Body.Bytes(), &res)
		label := "me/deep/notebook/ideas"
		got := meta.Query("name", label)
		if res.Names.Added != 1 || len(res.Clashes) != 0 || len(got) != 1 || got[0] != lines[1].Hash || meta.NameOrigin(label) != "" {
			t.Errorf("same=%v: %d %+v name %v origin %q", same, w.Code, res, got, meta.NameOrigin(label))
		}
	}
}
