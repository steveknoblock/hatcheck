package restore

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/steveknoblock/hatcheck/internal/cas"
	"github.com/steveknoblock/hatcheck/internal/metadata"
)

var senderName = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// ValidSender reports whether from can name a sender: letters, digits, '.',
// '_' and '-', at most 64, and not only dots. It becomes a name segment and
// the origin of what is imported.
func ValidSender(from string) bool {
	return senderName.MatchString(from) && strings.Trim(from, ".") != ""
}

// ErrNameInUse is returned when the recipient already has names of their own
// where the sender's would be filed.
var ErrNameInUse = errors.New("you already have names of your own under this sender name; choose another")

// ImportOptions say who is importing and whom the file is from.
type ImportOptions struct {
	Principal string
	// From is what the recipient calls the sender. It files the sender's
	// names under <principal>/<from>/ and marks every entry's origin. It must
	// be a single plain name segment; the caller checks that.
	From   string
	DryRun bool
}

// Import brings somebody else's backup file into opts.Principal's store,
// kept apart from their own data. The header's account is the sender's, so
// unlike Apply it may be anyone's.
//
//   - entries are recorded as the recipient's, with From as their origin;
//   - only content is taken: no capabilities, revocations or roles;
//   - the sender's names are filed under <principal>/<from>/;
//   - nothing made here is changed: a post already stashed here is not
//     stashed again, and a name made here is never repointed;
//   - a stash's size and tags are worked out from the content, not taken from
//     the file;
//   - an imported name moves only for a change newer than the one it has, so
//     importing an older file again takes nothing back.
//
// It only adds, and importing the same file twice adds nothing the second
// time. Like Apply it is run one request at a time, each with the header.
func Import(meta *metadata.Store, objs *cas.Store, lines []Line, opts ImportOptions) (*Result, error) {
	if opts.Principal == "" {
		return nil, errors.New("import: no principal")
	}
	if opts.From == "" {
		return nil, errors.New("import: no sender name")
	}
	h, err := readHeader(lines)
	if err != nil {
		return nil, err
	}
	if h.User == "" {
		return nil, fmt.Errorf("%w: the header does not say whose it is", ErrBadBackup)
	}
	mine := opts.Principal + "/" + opts.From
	for _, n := range meta.NamesInNamespace(mine) {
		if n.Origin == "" {
			return nil, ErrNameInUse
		}
	}

	res := &Result{DryRun: opts.DryRun, Clashes: []Clash{}, Rejected: []Rejection{}}
	pending, err := storeObjects(objs, lines, opts.DryRun, res)
	if err != nil {
		return res, err
	}
	read := func(hash string) (string, bool) {
		if c, ok := pending[hash]; ok {
			return c, true
		}
		if !objs.Has(hash) {
			return "", false
		}
		c, err := objs.Fetch(hash)
		return c, err == nil
	}

	var content []numbered
	var labels []string
	names := map[string][]numbered{}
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
			res.reject(n, "only content is imported", &res.Entries)
			continue
		case e.Created.IsZero():
			res.reject(n, "entry has no date", &res.Entries)
			continue
		case e.Owner != "" && e.Owner != h.User:
			res.reject(n, "entry does not belong to the sender", &res.Entries)
			continue
		}
		e.Owner = opts.Principal
		e.Origin = opts.From

		hash, label, err := target(e)
		if err != nil {
			res.reject(n, err.Error(), &res.Entries)
			continue
		}
		body, ok := read(hash)
		if !ok {
			res.reject(n, "refers to an object that is neither stored nor in the file", &res.Entries)
			continue
		}

		if isNameOp(e.Op) {
			rest, ok := strings.CutPrefix(label, h.User+"/")
			if !ok || rest == "" {
				res.reject(n, "name is outside the sender's area", &res.Names)
				continue
			}
			label = mine + "/" + rest
			e.Payload = mustNamePayload(label, hash)
			if _, seen := names[label]; !seen {
				labels = append(labels, label)
			}
			names[label] = append(names[label], numbered{n, e})
			continue
		}
		if e.Op == metadata.OpStash {
			if meta.MadeHere(hash) {
				res.Entries.Skipped++
				continue
			}
			e.Payload, err = json.Marshal(metadata.StashPayload{Hash: hash, Size: len(body), Tags: metadata.ParseTags(body)})
			if err != nil {
				return res, err
			}
		}
		content = append(content, numbered{n, e})
	}

	if err := addEntries(meta, content, opts.DryRun, &res.Entries); err != nil {
		return res, err
	}

	for _, label := range labels {
		group := names[label]
		exists := currentName(meta, label) != ""
		if exists {
			have := meta.NameDate(label)
			newer := group[:0:0]
			for _, it := range group {
				if it.e.Created.After(have) {
					newer = append(newer, it)
				}
			}
			res.Names.Skipped += len(group) - len(newer)
			group = newer
		}
		if err := addEntries(meta, asNameEntries(group, exists), opts.DryRun, &res.Names); err != nil {
			return res, err
		}
	}
	return res, nil
}
