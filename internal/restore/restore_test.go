package restore

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/steveknoblock/hatcheck/internal/cas"
	"github.com/steveknoblock/hatcheck/internal/metadata"
)

const me = "u1"

func ownsMine(label string) bool { return strings.HasPrefix(label, me+"/") }

func newEnv(t *testing.T) (*metadata.Store, *cas.Store) {
	t.Helper()
	dir := t.TempDir()
	objs, err := cas.New(dir+"/objects", func(c string) string {
		s := sha256.Sum256([]byte(c))
		return hex.EncodeToString(s[:])
	})
	if err != nil {
		t.Fatal(err)
	}
	meta, err := metadata.New(dir+"/metadata",
		metadata.NewTagIndex(), metadata.NewDateIndex(), metadata.NewNameIndex(),
		metadata.NewRelationIndex(), metadata.NewCapabilityIndex(),
		metadata.NewKindIndex(), metadata.NewCreatedIndex())
	if err != nil {
		t.Fatal(err)
	}
	return meta, objs
}

func hashOf(c string) string {
	s := sha256.Sum256([]byte(c))
	return hex.EncodeToString(s[:])
}

var t0 = time.Date(2020, 5, 1, 12, 0, 0, 123456789, time.UTC)

func header(user string) Line {
	return Line{Kind: KindHeader, Format: Format, Version: Version, User: user}
}
func object(content string) Line {
	return Line{Kind: KindObject, Hash: hashOf(content), Content: content}
}
func entry(op, owner string, at time.Time, payload any) Line {
	b, _ := json.Marshal(payload)
	return Line{Kind: KindEntry, Entry: &metadata.Entry{Op: op, Created: at, Owner: owner, Payload: b}}
}
func stash(content, owner string, at time.Time) Line {
	return entry(metadata.OpStash, owner, at, metadata.StashPayload{Hash: hashOf(content), Size: len(content), Tags: []string{"ideas"}})
}
func relation(from, rel, to, owner string, at time.Time) (Line, Line) {
	content := "relation:" + from + ":" + rel + ":" + to
	return object(content), entry(metadata.OpRelation, owner, at,
		metadata.RelationPayload{Hash: hashOf(content), From: from, Rel: rel, To: to})
}
func name(op, label, hash, owner string, at time.Time) Line {
	return entry(op, owner, at, metadata.NamePayload{Label: label, Hash: hash})
}

func opts() Options {
	return Options{Principal: me, OwnsName: ownsMine, Continues: []string{"deep:supersedes"},
		Now: time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)}
}

func apply(t *testing.T, meta *metadata.Store, objs *cas.Store, o Options, lines ...Line) *Result {
	t.Helper()
	res, err := Apply(meta, objs, append([]Line{header(me)}, lines...), o)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	return res
}

func TestRestoreIntoEmptyStoreKeepsDatesAndStampsOwner(t *testing.T) {
	meta, objs := newEnv(t)
	res := apply(t, meta, objs, opts(),
		object("post one"), stash("post one", me, t0),
		object("doc v1"), stash("doc v1", "", t0.Add(time.Hour)), // written before owners existed
		name(metadata.OpNameCreate, me+"/deep/notebook/ideas", hashOf("doc v1"), me, t0.Add(2*time.Hour)),
	)
	if res.Objects.Added != 2 || res.Entries.Added != 2 || res.Names.Added != 1 {
		t.Fatalf("counts: %+v", res)
	}
	if got := meta.CreatedAt(hashOf("post one")); !got.Equal(t0) {
		t.Errorf("date = %v, want the backup's %v", got, t0)
	}
	if got := currentName(meta, me+"/deep/notebook/ideas"); got != hashOf("doc v1") {
		t.Errorf("name points to %q", got)
	}
	for _, e := range meta.Log {
		if e.Owner != me || e.Origin != "" {
			t.Errorf("entry %s: owner=%q origin=%q, want %q and none", e.Op, e.Owner, e.Origin, me)
		}
	}
	if len(objs.HashOf("x")) == 0 || !objs.Has(hashOf("post one")) {
		t.Error("object was not stored")
	}
}

func TestRestoreTwiceAddsNothing(t *testing.T) {
	meta, objs := newEnv(t)
	lines := []Line{
		object("a"), stash("a", me, t0),
		name(metadata.OpNameCreate, me+"/n", hashOf("a"), me, t0),
		name(metadata.OpNameUpdate, me+"/n", hashOf("a"), me, t0.Add(time.Minute)),
	}
	apply(t, meta, objs, opts(), lines...)
	before := len(meta.Log)
	res := apply(t, meta, objs, opts(), lines...)
	if len(meta.Log) != before {
		t.Fatalf("log grew from %d to %d on a second restore", before, len(meta.Log))
	}
	if res.Objects.Added+res.Entries.Added+res.Names.Added != 0 {
		t.Errorf("second restore added things: %+v", res)
	}
}

func TestRestoreRecognisesEntriesFromBeforeOwnersExisted(t *testing.T) {
	meta, objs := newEnv(t)
	// The store already holds the original, ownerless.
	h, _ := objs.Stash("old post")
	p, _ := json.Marshal(metadata.StashPayload{Hash: h, Size: 8, Tags: []string{"ideas"}})
	if err := meta.AppendBatch([]metadata.Entry{{Op: metadata.OpStash, Created: t0, Payload: p}}); err != nil {
		t.Fatal(err)
	}
	before := len(meta.Log)
	res := apply(t, meta, objs, opts(), object("old post"), stash("old post", "", t0))
	if len(meta.Log) != before || res.Entries.Skipped != 1 {
		t.Errorf("an entry the store already holds was added again: %+v", res)
	}
}

func TestRestoreRefusesAnotherAccountsBackup(t *testing.T) {
	meta, objs := newEnv(t)
	_, err := Apply(meta, objs, []Line{header("someone-else"), object("a"), stash("a", "someone-else", t0)}, opts())
	if !errors.Is(err, ErrWrongAccount) {
		t.Fatalf("err = %v, want ErrWrongAccount", err)
	}
	if len(meta.Log) != 0 || objs.Has(hashOf("a")) {
		t.Error("a refused restore wrote something")
	}
}

func TestRestoreHeaderIsChecked(t *testing.T) {
	meta, objs := newEnv(t)
	for name, lines := range map[string][]Line{
		"no lines":      nil,
		"no header":     {object("a")},
		"wrong format":  {{Kind: KindHeader, Format: "other", Version: Version, User: me}},
		"wrong version": {{Kind: KindHeader, Format: Format, Version: 99, User: me}},
	} {
		if _, err := Apply(meta, objs, lines, opts()); !errors.Is(err, ErrBadBackup) {
			t.Errorf("%s: err = %v, want ErrBadBackup", name, err)
		}
	}
}

func TestRestoreRejectsWhatItMust(t *testing.T) {
	meta, objs := newEnv(t)
	bad := object("tampered")
	bad.Content = "not what the hash says"
	res := apply(t, meta, objs, opts(),
		object("ok"),
		stash("ok", "someone-else", t0), // another account's entry
		entry(metadata.OpCapability, me, t0, map[string]string{"id": "c", "hash": hashOf("ok")}),   // access control
		entry(metadata.OpRoleAssign, me, t0, map[string]string{"role": "x", "hash": hashOf("ok")}), // access control
		name(metadata.OpNameCreate, "other-user/n", hashOf("ok"), me, t0),                          // outside the area
		name(metadata.OpNameCreate, me+"/n", hashOf("missing"), me, t0),                            // object absent
		stash("nothing stored for this", me, t0),                                                   // object absent
		stash("ok", me, time.Time{}),                                                               // no date
		bad,                                                                                        // content does not match hash
	)
	// Names refused before the name pass count as entries.
	if res.Entries.Rejected != 7 {
		t.Errorf("entries rejected = %d, want 7: %+v", res.Entries.Rejected, res.Rejected)
	}
	if res.Objects.Rejected != 1 {
		t.Errorf("objects rejected = %d, want 1", res.Objects.Rejected)
	}
	if res.Entries.Added != 0 || res.Names.Added != 0 {
		t.Errorf("something bad was added: %+v", res)
	}
	if len(meta.Log) != 0 {
		t.Errorf("%d entries reached the log", len(meta.Log))
	}
	if len(res.Rejected) == 0 {
		t.Error("no reasons reported")
	}
}

func TestRestoreNameClashKeepsYoursAndSavesACopy(t *testing.T) {
	meta, objs := newEnv(t)
	label := me + "/deep/notebook/ideas"
	// Today's notebook, written independently of the backup.
	apply(t, meta, objs, opts(), object("today"), stash("today", me, t0.Add(time.Hour*24*400)),
		name(metadata.OpNameCreate, label, hashOf("today"), me, t0.Add(time.Hour*24*400)))

	lines := []Line{object("old"), stash("old", me, t0), name(metadata.OpNameCreate, label, hashOf("old"), me, t0)}
	res := apply(t, meta, objs, opts(), lines...)

	if got := currentName(meta, label); got != hashOf("today") {
		t.Fatalf("your document was replaced: %q", got)
	}
	copyLabel := label + "-restored-2026-12-21"
	if got := currentName(meta, copyLabel); got != hashOf("old") {
		t.Fatalf("copy %q points to %q", copyLabel, got)
	}
	if len(res.Clashes) != 1 || res.Clashes[0].Outcome != "kept-yours" || res.Clashes[0].Copy != copyLabel {
		t.Errorf("clashes: %+v", res.Clashes)
	}
	// Running it again must not make a second copy.
	before := len(meta.Log)
	apply(t, meta, objs, opts(), lines...)
	if len(meta.Log) != before {
		t.Errorf("second run added %d entries", len(meta.Log)-before)
	}
}

func TestRestoreNameClashBackupReplacesWhenItContinuesYours(t *testing.T) {
	meta, objs := newEnv(t)
	label := me + "/deep/notebook/ideas"
	// Stored: version 1. Backup: version 2, which supersedes version 1.
	apply(t, meta, objs, opts(), object("v1"), stash("v1", me, t0),
		name(metadata.OpNameCreate, label, hashOf("v1"), me, t0))

	relObj, rel := relation(hashOf("v2"), "deep:supersedes", hashOf("v1"), me, t0.Add(time.Hour))
	res := apply(t, meta, objs, opts(),
		object("v2"), stash("v2", me, t0.Add(time.Hour)), relObj, rel,
		name(metadata.OpNameCreate, label, hashOf("v1"), me, t0),
		name(metadata.OpNameUpdate, label, hashOf("v2"), me, t0.Add(time.Hour)),
	)
	if got := currentName(meta, label); got != hashOf("v2") {
		t.Fatalf("name points to %q, want the backup's newer document", got)
	}
	if len(res.Clashes) != 1 || res.Clashes[0].Outcome != "backup-replaces" {
		t.Errorf("clashes: %+v", res.Clashes)
	}
	if currentName(meta, label+"-restored-2026-12-21") != "" {
		t.Error("a copy was saved although the backup continues the stored document")
	}
}

func TestRestoreNameAlreadyThereIsSkipped(t *testing.T) {
	meta, objs := newEnv(t)
	lines := []Line{object("a"), stash("a", me, t0), name(metadata.OpNameCreate, me+"/n", hashOf("a"), me, t0)}
	apply(t, meta, objs, opts(), lines...)
	res := apply(t, meta, objs, opts(), lines...)
	if len(res.Clashes) != 0 || res.Names.Skipped != 1 {
		t.Errorf("%+v", res)
	}
}

func TestDryRunWritesNothingAndMatchesTheRealRun(t *testing.T) {
	lines := []Line{
		object("a"), stash("a", me, t0),
		object("b"), stash("b", me, t0),
		name(metadata.OpNameCreate, me+"/n", hashOf("a"), me, t0),
		stash("no object", me, t0),
	}
	meta, objs := newEnv(t)
	o := opts()
	o.DryRun = true
	dry := apply(t, meta, objs, o, lines...)
	if len(meta.Log) != 0 || objs.Has(hashOf("a")) {
		t.Fatal("a dry run wrote something")
	}
	meta2, objs2 := newEnv(t)
	real := apply(t, meta2, objs2, opts(), lines...)
	dry.DryRun, real.DryRun = false, false
	a, _ := json.Marshal(dry)
	b, _ := json.Marshal(real)
	if string(a) != string(b) {
		t.Errorf("dry run said %s\nreal run did  %s", a, b)
	}
}

func TestPreviewNeverOverreportsOnObjectsRepeatedInARequest(t *testing.T) {
	meta, objs := newEnv(t)
	o := opts()
	o.DryRun = true
	res := apply(t, meta, objs, o, object("a"), object("a"))
	if res.Objects.Added != 1 || res.Objects.Skipped != 1 {
		t.Errorf("%+v", res.Objects)
	}
}

// archive makes the relation entry Deep writes when a post is archived or
// restored in a notebook: predicate deep:archived-in, target "<tag>:<state>".
func archive(post, tag string, archived bool, at time.Time) (Line, Line) {
	state := "false"
	if archived {
		state = "true"
	}
	return relation(post, "deep:archived-in", tag+":"+state, me, at)
}

func toggleOpts() Options {
	o := opts()
	o.Toggles = []string{"deep:archived-in"}
	return o
}

// archivedNow replays the stored relations the way Deep does: for a post and
// a notebook, the last entry in the log wins.
func archivedNow(meta *metadata.Store, post, tag string) bool {
	state := false
	for _, r := range meta.RelationsByPredicate("deep:archived-in") {
		if r.From == post && r.To == tag+":true" {
			state = true
		}
		if r.From == post && r.To == tag+":false" {
			state = false
		}
	}
	return state
}

func TestRestoreDoesNotUndoANewerArchiveChange(t *testing.T) {
	meta, objs := newEnv(t)
	post := hashOf("post")
	// The backup was made while the post was visible: archived in March,
	// unarchived in April.
	aObj, a := archive(post, "ideas", true, t0)
	uObj, u := archive(post, "ideas", false, t0.Add(30*24*time.Hour))
	backup := []Line{object("post"), stash("post", me, t0), aObj, a, uObj, u}

	// Since then the store lost the April entry's history but the user
	// archived the post again in June.
	apply(t, meta, objs, opts(), object("post"), stash("post", me, t0), aObj, a)
	nObj, n := archive(post, "ideas", true, t0.Add(90*24*time.Hour))
	apply(t, meta, objs, opts(), nObj, n)
	if !archivedNow(meta, post, "ideas") {
		t.Fatal("setup: the post should be archived")
	}

	res := apply(t, meta, objs, toggleOpts(), backup...)
	if !archivedNow(meta, post, "ideas") {
		t.Fatal("restore un-archived a post the user archived after the backup")
	}
	if res.Entries.Skipped < 2 {
		t.Errorf("the stale entries should be skipped: %+v", res.Entries)
	}
}

func TestRestoreWithoutTogglesKeepsTheOldBehaviour(t *testing.T) {
	meta, objs := newEnv(t)
	post := hashOf("post")
	aObj, a := archive(post, "ideas", true, t0.Add(90*24*time.Hour))
	apply(t, meta, objs, opts(), object("post"), stash("post", me, t0), aObj, a)
	uObj, u := archive(post, "ideas", false, t0)
	apply(t, meta, objs, opts(), uObj, u) // no Toggles given
	if archivedNow(meta, post, "ideas") {
		t.Error("without toggles the older entry is added after the newer one; this documents why they are needed")
	}
}

func TestRestoreKeepsOlderAndOtherSwitches(t *testing.T) {
	meta, objs := newEnv(t)
	post := hashOf("post")
	// The store's only entry is old; a different notebook is untouched.
	oObj, old := archive(post, "ideas", false, t0)
	other, otherE := archive(post, "cooking", true, t0.Add(500*24*time.Hour))
	apply(t, meta, objs, opts(), object("post"), stash("post", me, t0), oObj, old, other, otherE)

	// The backup has a newer "ideas" entry (archived) and an older "cooking" one.
	nObj, n := archive(post, "ideas", true, t0.Add(24*time.Hour))
	cObj, c := archive(post, "cooking", false, t0.Add(24*time.Hour))
	res := apply(t, meta, objs, toggleOpts(), nObj, n, cObj, c)

	if !archivedNow(meta, post, "ideas") {
		t.Error("a newer backup entry for a switch was not applied")
	}
	if res.Entries.Added != 1 || res.Entries.Skipped != 1 {
		t.Errorf("want ideas added, cooking skipped: %+v", res.Entries)
	}
}

func TestToggleKeyGroupsOnAndOffOfOneSwitch(t *testing.T) {
	if toggleKey("p", "r", "cooking:true") != toggleKey("p", "r", "cooking:false") {
		t.Error("on and off of one notebook are different switches")
	}
	if toggleKey("p", "r", "cooking:true") == toggleKey("p", "r", "ideas:true") {
		t.Error("two notebooks share a switch")
	}
	if toggleKey("p", "r", "a:b:true") != toggleKey("p", "r", "a:b:false") || toggleKey("p", "r", "a:b:true") == toggleKey("p", "r", "a:true") {
		t.Error("a tag containing a colon is split in the wrong place")
	}
	if toggleKey("p", "r", "true") != toggleKey("p", "r", "false") {
		t.Error("the global form (no tag) should be one switch per post")
	}
	if toggleKey("p1", "r", "x:true") == toggleKey("p2", "r", "x:true") {
		t.Error("two posts share a switch")
	}
}

// Restoring an older backup over a document edited since must not leave a copy
// of the old text behind.
func TestRestoreNameClashKeepsYoursWithNoCopyWhenItContinuesTheBackup(t *testing.T) {
	meta, objs := newEnv(t)
	label := me + "/deep/notebook/ideas"
	relObj, rel := relation(hashOf("new"), "deep:supersedes", hashOf("old"), me, t0.Add(time.Hour))
	apply(t, meta, objs, opts(),
		object("old"), object("new"), relObj, rel,
		name(metadata.OpNameCreate, label, hashOf("new"), me, t0.Add(time.Hour)),
	)

	res := apply(t, meta, objs, opts(),
		object("old"), name(metadata.OpNameCreate, label, hashOf("old"), me, t0))

	if got := currentName(meta, label); got != hashOf("new") {
		t.Fatalf("name points to %q, want the newer document", got)
	}
	if len(res.Clashes) != 0 || res.Names.Added != 0 || res.Names.Skipped != 1 {
		t.Errorf("result: %+v", res)
	}
	if got := currentName(meta, label+"-restored-2026-12-21"); got != "" {
		t.Errorf("a copy was saved: %q", got)
	}
}

// A document changed back to an earlier text continues, and is continued by,
// the version in between. Neither is known to be newer, so keep both.
func TestRestoreNameClashSavesACopyWhenEachContinuesTheOther(t *testing.T) {
	meta, objs := newEnv(t)
	label := me + "/deep/notebook/ideas"
	o1, forward := relation(hashOf("b"), "deep:supersedes", hashOf("a"), me, t0.Add(time.Hour))
	o2, back := relation(hashOf("a"), "deep:supersedes", hashOf("b"), me, t0.Add(2*time.Hour))
	apply(t, meta, objs, opts(),
		object("a"), object("b"), o1, forward, o2, back,
		name(metadata.OpNameCreate, label, hashOf("a"), me, t0.Add(2*time.Hour)),
	)

	res := apply(t, meta, objs, opts(),
		object("b"), name(metadata.OpNameCreate, label, hashOf("b"), me, t0.Add(time.Hour)))

	if got := currentName(meta, label); got != hashOf("a") {
		t.Fatalf("name points to %q, want the stored document", got)
	}
	if len(res.Clashes) != 1 || res.Clashes[0].Outcome != "kept-yours" || res.Clashes[0].Copy == "" {
		t.Errorf("clashes: %+v", res.Clashes)
	}
}

// An imported relation must not decide what a restore does with the user's
// own documents.
func TestRestoreIgnoresImportedRelations(t *testing.T) {
	meta, objs := newEnv(t)
	label := me + "/deep/notebook/ideas"
	apply(t, meta, objs, opts(), object("old"), object("new"),
		name(metadata.OpNameCreate, label, hashOf("new"), me, t0))
	// Claims the stored document already carries on from the backup's.
	_, claim := relation(hashOf("new"), "deep:supersedes", hashOf("old"), me, t0)
	claim.Entry.Origin = "alice"
	if _, err := meta.AppendNew([]metadata.Entry{*claim.Entry}); err != nil {
		t.Fatal(err)
	}

	res := apply(t, meta, objs, opts(),
		object("old"), name(metadata.OpNameCreate, label, hashOf("old"), me, t0.Add(-time.Hour)))

	if len(res.Clashes) != 1 || res.Clashes[0].Copy == "" {
		t.Errorf("the backup's document was not kept: %+v", res)
	}
}
