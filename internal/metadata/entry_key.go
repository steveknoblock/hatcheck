package metadata

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"
)

// EntryKey identifies a log event: what it did, when, and with what
// content. It leaves out the owner and the origin on purpose. A restore
// stamps the person restoring as owner and clears the origin, so the same
// event restored into a store that still holds the original (perhaps from
// before owners were recorded) must be recognised as the one it already has.
// Two different events with the same operation, the same instant to the
// nanosecond and the same payload are not a realistic worry.
func EntryKey(e Entry) string {
	h := sha256.New()
	h.Write([]byte(e.Op))
	h.Write([]byte{0})
	h.Write([]byte(e.Created.UTC().Format(time.RFC3339Nano)))
	h.Write([]byte{0})
	var buf bytes.Buffer
	if err := json.Compact(&buf, e.Payload); err != nil {
		buf.Reset()
		buf.Write(e.Payload)
	}
	h.Write(buf.Bytes())
	return hex.EncodeToString(h.Sum(nil))
}

// logKey is what the store remembers an entry by. An imported entry is kept
// under its origin too, so that it never passes for one made here.
func logKey(e Entry) string {
	if e.Origin == "" {
		return EntryKey(e)
	}
	return EntryKey(e) + "\x00" + e.Origin
}

// HasEntry reports whether the log already holds e (see EntryKey). An entry
// made here counts only if the log holds it as made here; an imported one
// also counts if the same event is held as made here or from the same
// origin. So importing a copy of your own entry adds nothing, and an import
// never stops you restoring your own.
func (s *Store) HasEntry(e Entry) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.hasEntryUnlocked(e)
}

func (s *Store) hasEntryUnlocked(e Entry) bool {
	if _, ok := s.entryKeys[EntryKey(e)]; ok {
		return true
	}
	_, ok := s.entryKeys[logKey(e)]
	return ok
}

// AppendNew appends the entries the log does not already hold, as one
// atomic batch, and returns how many it added. Entries keep the Created
// time they carry. The check and the append happen under one lock, so two
// restores running together cannot both add the same entry, and an entry
// repeated within entries is added once. Entries are checked against the
// log as it is when the lock is taken.
func (s *Store) AppendNew(entries []Entry) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	seen := make(map[string]struct{}, len(entries))
	fresh := make([]Entry, 0, len(entries))
	for _, e := range entries {
		if s.hasEntryUnlocked(e) {
			continue
		}
		k := logKey(e)
		if _, ok := seen[k]; ok {
			continue
		}
		seen[k] = struct{}{}
		fresh = append(fresh, e)
	}
	if err := s.appendUnlocked(fresh); err != nil {
		return 0, err
	}
	return len(fresh), nil
}

// RelationStamp is one relation entry in the log with the time it was made.
type RelationStamp struct {
	From, Rel, To string
	Created       time.Time
}

// RelationStamps returns every relation entry whose predicate is in rels,
// with the date of the entry. The relation index does not keep dates, and
// restore needs them to tell which of two entries about the same on/off
// switch is the newer. It scans the log, so call it once per request.
func (s *Store) RelationStamps(rels map[string]bool) []RelationStamp {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var out []RelationStamp
	for _, e := range s.Log {
		// An imported switch never counts against one of the user's own.
		if e.Op != OpRelation || e.Origin != "" {
			continue
		}
		var p RelationPayload
		if err := json.Unmarshal(e.Payload, &p); err != nil || !rels[p.Rel] {
			continue
		}
		out = append(out, RelationStamp{From: p.From, Rel: p.Rel, To: p.To, Created: e.Created})
	}
	return out
}
