// Package restore puts a user's own backup back into a store.
//
// A backup is NDJSON, one line per item (see Line). Restore is built for a
// user recovering their own data, so it trusts what the file says about
// dates, names and history, and nothing it says about who owns it:
//
//   - the backup must have been made under the account restoring it;
//   - only that account's entries (and entries from before owners were
//     recorded) are restored, and they are recorded as the restorer's own
//     with no origin, so they read as the user's own data;
//   - only content is restored: no capabilities, revocations or roles;
//   - names go back only under the restorer's own area;
//   - dates are kept as the backup has them.
//
// It only adds. Whatever the store already holds is left alone, and running
// the same restore twice adds nothing the second time (an entry already in
// the log is recognised by metadata.EntryKey). A notebook name that now
// points somewhere else is not overwritten unless the backup's document
// continues the stored one; otherwise the backup's copy is saved under a new,
// visible name. When the stored document already continues the backup's, the
// name is left alone and no copy is made.
package restore

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/steveknoblock/hatcheck/internal/cas"
	"github.com/steveknoblock/hatcheck/internal/metadata"
)

// Format and Version identify a backup file.
const (
	Format  = "hatcheck-backup"
	Version = 1
)

// Line kinds.
const (
	KindHeader = "header"
	KindObject = "object"
	KindEntry  = "entry"
)

// Line is one line of a backup file.
type Line struct {
	Kind string `json:"kind"`

	// header
	Format  string `json:"format,omitempty"`
	Version int    `json:"version,omitempty"`
	User    string `json:"user,omitempty"` // the account the backup was made under

	// object
	Hash    string `json:"hash,omitempty"`
	Content string `json:"content,omitempty"`

	// entry
	Entry *metadata.Entry `json:"entry,omitempty"`
}

// Limits.
const (
	// MaxObjectBytes is the largest object a restore will store.
	MaxObjectBytes = 8 << 20
	// maxRejectedListed bounds how many rejections a Result lists.
	maxRejectedListed = 50
	// maxChainSteps bounds the search for whether one document continues another.
	maxChainSteps = 100000
)

// ErrWrongAccount is returned when the backup was made under another account.
var ErrWrongAccount = errors.New("this backup belongs to a different account; use Import to bring it in as a share")

// ErrBadBackup is returned when the lines are not a usable backup.
var ErrBadBackup = errors.New("not a usable backup")

// Options say who is restoring and how.
type Options struct {
	Principal string
	DryRun    bool
	// OwnsName reports whether Principal may have a name with this label.
	OwnsName func(label string) bool
	// Continues lists the relation predicates that mean "the From document
	// continues the To document" (for Deep, deep:supersedes and the older
	// supersedes).
	Continues []string
	// Toggles lists the relation predicates that act as on/off switches
	// (for Deep, archived-in and the older archived forms). A switch is one
	// post, one predicate and one target with its on/off part dropped (see
	// toggleKey). The last entry for a switch decides its state, so a backup
	// entry for a switch the store has since changed again is skipped
	// instead of being added after the newer one and undoing it.
	Toggles []string
	// Now sets the date used in the name of a saved copy; zero means now.
	Now time.Time
}

// Counts is added / already there / refused.
type Counts struct {
	Added    int `json:"added"`
	Skipped  int `json:"skipped"`
	Rejected int `json:"rejected"`
}

// Rejection says why a line was refused.
type Rejection struct {
	Line   int    `json:"line"` // 1-based, within this request
	Reason string `json:"reason"`
}

// Clash is a name that now points somewhere other than the backup says.
type Clash struct {
	Label   string `json:"label"`
	Yours   string `json:"yours"`          // hash it points to now
	Backup  string `json:"backup"`         // hash the backup has
	Outcome string `json:"outcome"`        // "backup-replaces" or "kept-yours"
	Copy    string `json:"copy,omitempty"` // label the backup's version was saved under
}

// Result is what a restore did, or with DryRun would do.
type Result struct {
	DryRun   bool        `json:"dry_run"`
	Objects  Counts      `json:"objects"`
	Entries  Counts      `json:"entries"`
	Names    Counts      `json:"names"`
	Clashes  []Clash     `json:"clashes"`
	Rejected []Rejection `json:"rejected"`
}

func (r *Result) reject(line int, why string, c *Counts) {
	c.Rejected++
	if len(r.Rejected) < maxRejectedListed {
		r.Rejected = append(r.Rejected, Rejection{Line: line, Reason: why})
	}
}

var contentOps = map[string]bool{
	metadata.OpStash: true, metadata.OpCollection: true, metadata.OpRelation: true,
	metadata.OpNameCreate: true, metadata.OpNameUpdate: true,
}

func isNameOp(op string) bool { return op == metadata.OpNameCreate || op == metadata.OpNameUpdate }

type numbered struct {
	n int
	e metadata.Entry
}

// Apply restores lines, which must start with a header, for opts.Principal.
// A restore is made of many requests; each carries the header again so each
// can be checked on its own. Entries for one name should be in the same
// request, and a name should come after the relations it depends on.
func Apply(meta *metadata.Store, objs *cas.Store, lines []Line, opts Options) (*Result, error) {
	if opts.Principal == "" {
		return nil, errors.New("restore: no principal")
	}
	if opts.OwnsName == nil {
		return nil, errors.New("restore: no OwnsName rule")
	}
	h, err := readHeader(lines)
	if err != nil {
		return nil, err
	}
	if h.User != opts.Principal {
		return nil, ErrWrongAccount
	}

	now := opts.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	res := &Result{DryRun: opts.DryRun, Clashes: []Clash{}, Rejected: []Rejection{}}

	// Objects first, so entries that refer to them find them.
	pending, err := storeObjects(objs, lines, opts.DryRun, res)
	if err != nil {
		return res, err
	}
	have := func(hash string) bool { _, ok := pending[hash]; return ok || objs.Has(hash) }

	// Entries: check each, split content from names.
	var content, names []numbered
	for i, l := range lines[1:] {
		if l.Kind == KindObject {
			continue
		}
		n := i + 2
		if l.Kind != KindEntry || l.Entry == nil {
			res.reject(n, "unknown line", &res.Entries)
			continue
		}
		e := *l.Entry
		switch {
		case !contentOps[e.Op]:
			res.reject(n, "only content is restored", &res.Entries)
			continue
		case e.Created.IsZero():
			res.reject(n, "entry has no date", &res.Entries)
			continue
		case e.Owner != "" && e.Owner != opts.Principal:
			res.reject(n, "entry belongs to another account", &res.Entries)
			continue
		}
		// What the restore writes: the restorer's own, no claimed origin.
		e.Owner = opts.Principal
		e.Origin = ""

		hash, label, err := target(e)
		if err != nil {
			res.reject(n, err.Error(), &res.Entries)
			continue
		}
		if isNameOp(e.Op) && !opts.OwnsName(label) {
			res.reject(n, "name is outside your own area", &res.Entries)
			continue
		}
		if !have(hash) {
			res.reject(n, "refers to an object that is neither stored nor in the backup", &res.Entries)
			continue
		}
		if isNameOp(e.Op) {
			names = append(names, numbered{n, e})
		} else {
			content = append(content, numbered{n, e})
		}
	}

	// Entries for a switch the store has changed since are not restored.
	content = dropStaleToggles(meta, content, opts.Toggles, &res.Entries)

	// Content entries: add the ones the log does not hold.
	if err := addEntries(meta, content, opts.DryRun, &res.Entries); err != nil {
		return res, err
	}

	// Names, one label at a time.
	return res, applyNames(meta, names, opts, now, res)
}

// storeObjects checks and stores the object lines, which follow the header.
// A dry run stores nothing and returns the content it would have added.
func storeObjects(objs *cas.Store, lines []Line, dry bool, res *Result) (map[string]string, error) {
	pending := map[string]string{}
	for i, l := range lines[1:] {
		if l.Kind != KindObject {
			continue
		}
		n := i + 2
		_, already := pending[l.Hash]
		switch {
		case !cas.ValidHash(l.Hash):
			res.reject(n, "not a valid hash", &res.Objects)
		case len(l.Content) > MaxObjectBytes:
			res.reject(n, "object is too large", &res.Objects)
		case objs.HashOf(l.Content) != l.Hash:
			res.reject(n, "content does not match its hash", &res.Objects)
		case already || objs.Has(l.Hash):
			res.Objects.Skipped++
		case dry:
			pending[l.Hash] = l.Content
			res.Objects.Added++
		default:
			got, err := objs.Stash(l.Content)
			if err != nil {
				return pending, fmt.Errorf("storing object %s: %w", l.Hash, err)
			}
			if got != l.Hash {
				return pending, fmt.Errorf("object %s stored as %s", l.Hash, got)
			}
			res.Objects.Added++
		}
	}
	return pending, nil
}

// readHeader checks that lines start with a usable header and returns it.
func readHeader(lines []Line) (Line, error) {
	if len(lines) == 0 || lines[0].Kind != KindHeader {
		return Line{}, fmt.Errorf("%w: the first line must be a header", ErrBadBackup)
	}
	h := lines[0]
	if h.Format != Format || h.Version != Version {
		return Line{}, fmt.Errorf("%w: expected format %q version %d", ErrBadBackup, Format, Version)
	}
	return h, nil
}

// target returns the object an entry is about and, for names, its label.
func target(e metadata.Entry) (hash, label string, err error) {
	switch e.Op {
	case metadata.OpStash:
		var p metadata.StashPayload
		err = jsonUnmarshal(e.Payload, &p)
		hash = p.Hash
	case metadata.OpCollection:
		var p metadata.CollectionPayload
		err = jsonUnmarshal(e.Payload, &p)
		hash = p.Hash
	case metadata.OpRelation:
		var p metadata.RelationPayload
		err = jsonUnmarshal(e.Payload, &p)
		hash = p.Hash
	default:
		var p metadata.NamePayload
		err = jsonUnmarshal(e.Payload, &p)
		hash, label = p.Hash, p.Label
	}
	if err != nil {
		return "", "", errors.New("entry payload is not valid")
	}
	if !cas.ValidHash(hash) {
		return "", "", errors.New("entry has no valid hash")
	}
	return hash, label, nil
}

func addEntries(meta *metadata.Store, items []numbered, dry bool, c *Counts) error {
	var fresh []metadata.Entry
	seen := map[string]bool{}
	for _, it := range items {
		k := metadata.EntryKey(it.e)
		if meta.HasEntry(it.e) || seen[k] {
			c.Skipped++
			continue
		}
		seen[k] = true
		fresh = append(fresh, it.e)
	}
	if dry {
		c.Added += len(fresh)
		return nil
	}
	n, err := meta.AppendNew(fresh)
	if err != nil {
		return fmt.Errorf("writing entries: %w", err)
	}
	c.Added += n
	c.Skipped += len(fresh) - n // another restore added them first
	return nil
}

func applyNames(meta *metadata.Store, names []numbered, opts Options, now time.Time, res *Result) error {
	// Group by label, keeping the order each label's entries came in.
	var order []string
	groups := map[string][]numbered{}
	for _, it := range names {
		var p metadata.NamePayload
		jsonUnmarshal(it.e.Payload, &p)
		if _, ok := groups[p.Label]; !ok {
			order = append(order, p.Label)
		}
		groups[p.Label] = append(groups[p.Label], it)
	}

	for _, label := range order {
		group := groups[label]
		var last metadata.NamePayload
		jsonUnmarshal(group[len(group)-1].e.Payload, &last)
		final := last.Hash
		cur := ownName(meta, label)

		// Which of the two documents was built on the other? Both can be true
		// after a document is changed back to an earlier text, and then
		// neither is known to be newer.
		var backupNewer, yoursNewer bool
		if cur != "" && cur != final {
			backupNewer = continues(meta, final, cur, opts.Continues)
			yoursNewer = continues(meta, cur, final, opts.Continues)
		}

		switch {
		case cur == "":
			// No such name: bring it back with its history.
			entries := asNameEntries(group, false)
			if err := addEntries(meta, entries, opts.DryRun, &res.Names); err != nil {
				return err
			}
		case cur == final:
			res.Names.Skipped += len(group)
		case yoursNewer && !backupNewer:
			// The stored document already carries on from the backup's, so
			// there is nothing in the backup's to bring back.
			res.Names.Skipped += len(group)
		case backupNewer && !yoursNewer:
			// The backup's document carries on from the stored one.
			if err := addEntries(meta, asNameEntries(group, true), opts.DryRun, &res.Names); err != nil {
				return err
			}
			res.Clashes = append(res.Clashes, Clash{Label: label, Yours: cur, Backup: final, Outcome: "backup-replaces"})
		default:
			// Keep the stored document; save the backup's beside it.
			copyLabel := freeCopyLabel(meta, label, final, now)
			cl := Clash{Label: label, Yours: cur, Backup: final, Outcome: "kept-yours", Copy: copyLabel}
			res.Clashes = append(res.Clashes, cl)
			if ownName(meta, copyLabel) == final {
				res.Names.Skipped += len(group)
				continue
			}
			e := group[len(group)-1].e
			e.Op = metadata.OpNameCreate
			e.Payload = mustNamePayload(copyLabel, final)
			if err := addEntries(meta, []numbered{{group[len(group)-1].n, e}}, opts.DryRun, &res.Names); err != nil {
				return err
			}
			res.Names.Skipped += len(group) - 1
		}
	}
	return nil
}

// asNameEntries makes a label's entries valid to replay: the first creates the
// name if it does not exist yet, the rest update it.
func asNameEntries(group []numbered, exists bool) []numbered {
	out := make([]numbered, len(group))
	for i, it := range group {
		it.e.Op = metadata.OpNameUpdate
		if i == 0 && !exists {
			it.e.Op = metadata.OpNameCreate
		}
		out[i] = it
	}
	return out
}

// currentName returns the hash a name points to now, or "".
func currentName(meta *metadata.Store, label string) string {
	got := meta.Query("name", label)
	if len(got) == 0 {
		return ""
	}
	return got[len(got)-1]
}

// ownName is currentName for restore: a name whose latest change was imported
// is not the user's own, so it counts as not there and the backup's takes its
// place.
func ownName(meta *metadata.Store, label string) string {
	if meta.NameOrigin(label) != "" {
		return ""
	}
	return currentName(meta, label)
}

// freeCopyLabel picks the name a kept-aside copy is saved under:
// <label>-restored-<date>, then -2, -3 and so on if that is taken by
// something else. A name that already points at hash is reused, which is
// what makes running the same restore twice add nothing.
func freeCopyLabel(meta *metadata.Store, label, hash string, now time.Time) string {
	base := label + "-restored-" + now.Format("2006-01-02")
	try := base
	for i := 2; i < 1000; i++ {
		if cur := ownName(meta, try); cur == "" || cur == hash {
			return try
		}
		try = fmt.Sprintf("%s-%d", base, i)
	}
	return try
}

// continues reports whether document from continues document to by following
// the given predicates (From continues To), so a later version of a document
// is recognised as carrying on from an earlier one.
func continues(meta *metadata.Store, from, to string, preds []string) bool {
	if len(preds) == 0 || from == to {
		return false
	}
	want := map[string]bool{}
	for _, p := range preds {
		want[p] = true
	}
	seen := map[string]bool{from: true}
	queue := []string{from}
	for steps := 0; len(queue) > 0 && steps < maxChainSteps; steps++ {
		h := queue[0]
		queue = queue[1:]
		out, _ := meta.RelationsForHash(h)
		for _, r := range out {
			// What an import claims about these documents is not believed.
			if r.Origin != "" || !want[r.Rel] || seen[r.To] {
				continue
			}
			if r.To == to {
				return true
			}
			seen[r.To] = true
			queue = append(queue, r.To)
		}
	}
	return false
}

// toggleKey names the on/off switch a relation entry belongs to: the post
// (From), the predicate, and the target with its last ":true" / ":false"
// part removed, so "cooking:true" and "cooking:false" are one switch and
// "ideas:true" another. A target with no colon (the older global form)
// leaves just the post and the predicate.
func toggleKey(from, rel, to string) string {
	stem := ""
	if i := strings.LastIndex(to, ":"); i > 0 {
		stem = to[:i]
	}
	return from + "\x00" + rel + "\x00" + stem
}

// dropStaleToggles removes entries for a switch that the store has set again
// after the entry's own date, counting them as skipped. Entries for switches
// the store has not touched, or touched only earlier, are kept.
func dropStaleToggles(meta *metadata.Store, items []numbered, preds []string, c *Counts) []numbered {
	if len(preds) == 0 {
		return items
	}
	want := map[string]bool{}
	for _, p := range preds {
		want[p] = true
	}
	// Only look at the log if the request has a switch entry at all.
	var candidates bool
	for _, it := range items {
		if it.e.Op != metadata.OpRelation {
			continue
		}
		var p metadata.RelationPayload
		if jsonUnmarshal(it.e.Payload, &p) == nil && want[p.Rel] {
			candidates = true
			break
		}
	}
	if !candidates {
		return items
	}
	newest := map[string]time.Time{}
	for _, st := range meta.RelationStamps(want) {
		k := toggleKey(st.From, st.Rel, st.To)
		if st.Created.After(newest[k]) {
			newest[k] = st.Created
		}
	}
	kept := items[:0:0]
	for _, it := range items {
		if it.e.Op == metadata.OpRelation {
			var p metadata.RelationPayload
			if jsonUnmarshal(it.e.Payload, &p) == nil && want[p.Rel] {
				if t, ok := newest[toggleKey(p.From, p.Rel, p.To)]; ok && t.After(it.e.Created) {
					c.Skipped++
					continue
				}
			}
		}
		kept = append(kept, it)
	}
	return kept
}
