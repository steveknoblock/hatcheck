package metadata

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// --- Store ---

type Store struct {
	mu       sync.RWMutex
	logPath  string
	Log      []Entry
	indexes  []Index
	indexMap map[string]Index

	// tagsByHash maps a hash to the tags of its most recent stash entry, so
	// TagsForHash is a map lookup instead of a scan of the whole log (which
	// parsed every stash payload until it found the hash — tens of
	// milliseconds per call once the log holds tens of thousands of entries).
	// Guarded by mu, like Log.
	tagsByHash map[string][]string

	// originByHash maps a hash to where its content came from: "" if any
	// stash entry for it was made here, otherwise the origin of the first
	// stash entry. Own wins, so importing something you already had does not
	// move it out of your own data. Guarded by mu, like Log.
	originByHash map[string]string
	nameNotes    map[string]nameNote

	// entryKeys holds logKey for every entry in the log, so AppendNew can
	// tell an entry it already has from a new one. Guarded by mu.
	entryKeys map[string]struct{}

	// damaged is set if a failed append could not be undone. Guarded by mu.
	damaged error
}

type nameNote struct {
	origin  string
	created time.Time
}

func New(metaPath string, indexes ...Index) (*Store, error) {
	if err := os.MkdirAll(metaPath, 0755); err != nil {
		return nil, err
	}

	s := &Store{
		logPath:  filepath.Join(metaPath, "log.json"),
		indexes:  indexes,
		indexMap: make(map[string]Index),

		tagsByHash:   make(map[string][]string),
		originByHash: make(map[string]string),
		nameNotes:    make(map[string]nameNote),
		entryKeys:    make(map[string]struct{}),
	}
	for _, idx := range indexes {
		s.indexMap[idx.Name()] = idx
	}

	if err := s.load(); err != nil {
		return nil, err
	}

	s.buildIndexes()
	return s, nil
}

// load reads the log file at startup. The on-disk format is a header line
// (see header.go) followed by newline-delimited JSON (NDJSON) — one compact
// JSON Entry per line — so that individual writes can be true appends
// (os.O_APPEND) rather than rewrites of the entire file.
//
// Older logs are upgraded once, on the first boot that sees them: the
// single-JSON-array format is rewritten as NDJSON (migrateToNDJSON), and an
// NDJSON log without a header has one added (addLogHeader). A new or empty
// log is created with a header straight away.
//
// The end of an NDJSON log is repaired before anything is appended to it
// (see repairTail), so the file on disk always matches what was loaded.
func (s *Store) load() error {
	data, err := os.ReadFile(s.logPath)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return s.createLog()
	}

	if trimmed := bytes.TrimLeft(data, " \t\r\n"); trimmed[0] == '[' {
		// Legacy format: the whole log was one JSON array. Parse it as
		// before, then migrate the file on disk to NDJSON so every
		// subsequent write can be a real append.
		if err := json.Unmarshal(data, &s.Log); err != nil {
			return err
		}
		return s.migrateToNDJSON(data)
	}

	header, rest, err := SplitLogHeader(data)
	if err != nil {
		return fmt.Errorf("%s: %w", s.logPath, err)
	}
	if header != nil {
		if rest == nil {
			// The header is the whole file and has no newline after it
			// (only a hand edit leaves it so). Add one, or the first
			// append would land on the header's line.
			if err := appendAndSync(s.logPath, []byte("\n")); err != nil {
				return fmt.Errorf("adding missing newline after log header: %w", err)
			}
		}
		t, err := s.loadNDJSON(rest, 1)
		if err != nil {
			return err
		}
		_, err = s.repairTail(rest, len(data)-len(rest), t)
		return err
	}

	t, err := s.loadNDJSON(data, 0)
	if err != nil {
		return err
	}
	repaired, err := s.repairTail(data, 0, t)
	if err != nil {
		return err
	}
	if len(bytes.TrimSpace(repaired)) == 0 {
		return s.createLog()
	}
	return s.addLogHeader(repaired)
}

// logTail describes what loadNDJSON found at the end of the log, so
// repairTail can make the file match what was loaded.
type logTail struct {
	// broken is true when the last line did not parse and was dropped.
	// cut is where that line starts; everything from cut on is the broken
	// fragment.
	broken bool
	cut    int

	// unterminated is true when the last line parsed but has no newline
	// after it, so the next append would land on the same line.
	unterminated bool
}

// loadNDJSON parses one JSON Entry per line. A trailing line that fails to
// parse is treated as an interrupted write (a crash mid-append) and is
// dropped with a warning rather than failing to boot; a malformed line
// anywhere else in the file is treated as real corruption and returned as
// an error, since dropping it would silently lose a committed entry.
// skipped is the number of lines before data (the header, if any), so
// error messages count lines the way an editor would.
//
// loadNDJSON only reads. What it found at the end of the log is returned
// for repairTail, which brings the file into line.
func (s *Store) loadNDJSON(data []byte, skipped int) (logTail, error) {
	type numbered struct {
		n          int
		start      int
		line       []byte
		terminated bool
	}
	var lines []numbered
	n := skipped
	for pos := 0; pos < len(data); {
		n++
		line, next, terminated := data[pos:], len(data), false
		if i := bytes.IndexByte(data[pos:], '\n'); i >= 0 {
			line, next, terminated = data[pos:pos+i], pos+i+1, true
		}
		if len(bytes.TrimSpace(line)) > 0 {
			lines = append(lines, numbered{n, pos, bytes.TrimRight(line, "\r"), terminated})
		}
		pos = next
	}

	var t logTail
	s.Log = make([]Entry, 0, len(lines))
	for i, l := range lines {
		last := i == len(lines)-1
		var entry Entry
		if err := json.Unmarshal(l.line, &entry); err != nil {
			if last {
				log.Printf("metadata: dropping unparsable trailing log line %d (likely an interrupted write): %v", l.n, err)
				t.broken, t.cut = true, l.start
				continue
			}
			return logTail{}, fmt.Errorf("corrupt log entry on line %d of %s: %w", l.n, s.logPath, err)
		}
		s.Log = append(s.Log, entry)
		if last && !l.terminated {
			t.unterminated = true
		}
	}
	return t, nil
}

// repairTail makes the end of the log file match what loadNDJSON loaded,
// so the next append starts on a line of its own:
//
//   - A broken last line is copied to log.json.crash-<time> and then cut
//     off the file. Left in place, the next append would land on the same
//     line, and the boot after that would drop the new entry with it.
//   - A complete last line with no newline after it gets one.
//
// data is the part of the file loadNDJSON parsed and offset is where it
// starts in the file (after the header, if any). The repaired data is
// returned. Nothing is written when the end of the log is already clean.
func (s *Store) repairTail(data []byte, offset int, t logTail) ([]byte, error) {
	switch {
	case t.broken:
		fragment := data[t.cut:]
		crashPath := s.logPath + ".crash-" + time.Now().UTC().Format("20060102T150405.000000000Z")
		if err := WriteFileAtomic(crashPath, fragment, 0644); err != nil {
			return nil, fmt.Errorf("saving broken log line before trimming: %w", err)
		}
		if err := truncateAndSync(s.logPath, int64(offset+t.cut)); err != nil {
			return nil, fmt.Errorf("trimming broken log line: %w", err)
		}
		log.Printf("metadata: trimmed %d bytes of an incomplete last line from %s; saved to %s",
			len(fragment), s.logPath, crashPath)
		return data[:t.cut], nil

	case t.unterminated:
		if err := appendAndSync(s.logPath, []byte("\n")); err != nil {
			return nil, fmt.Errorf("adding missing newline at end of log: %w", err)
		}
		log.Printf("metadata: added a missing newline after the last entry of %s", s.logPath)
		return append(data[:len(data):len(data)], '\n'), nil
	}
	return data, nil
}

// truncateAndSync cuts the file at path to size bytes and flushes it.
func truncateAndSync(path string, size int64) error {
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	if err := f.Truncate(size); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// appendAndSync appends data to the file at path and flushes it.
func appendAndSync(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// createLog writes a new log containing only a header.
func (s *Store) createLog() error {
	if err := WriteFileAtomic(s.logPath, NewLogHeader(time.Now()).Line(), 0644); err != nil {
		return fmt.Errorf("creating metadata log: %w", err)
	}
	return nil
}

// logCreated is the creation time recorded in the header of an upgraded
// log: the time of its first entry, which is when the log really began,
// or now if it has none.
func (s *Store) logCreated() time.Time {
	if len(s.Log) > 0 && !s.Log[0].Created.IsZero() {
		return s.Log[0].Created
	}
	return time.Now()
}

// addLogHeader upgrades an NDJSON log written before headers existed by
// rewriting it with a header line in front. The entries are kept byte for
// byte. Like migrateToNDJSON this is a one-time full rewrite, and the
// original is preserved alongside it.
func (s *Store) addLogHeader(original []byte) error {
	backupPath := s.logPath + ".pre-header.bak"
	if _, err := os.Stat(backupPath); os.IsNotExist(err) {
		if err := WriteFileAtomic(backupPath, original, 0644); err != nil {
			return fmt.Errorf("backing up log before adding header: %w", err)
		}
	}

	header := NewLogHeader(s.logCreated())
	buf := make([]byte, 0, len(original)+128)
	buf = append(buf, header.Line()...)
	buf = append(buf, original...)
	if err := WriteFileAtomic(s.logPath, buf, 0644); err != nil {
		return fmt.Errorf("adding header to log: %w", err)
	}

	log.Printf("metadata: added format header (version %d) to %s (%d entries); original preserved at %s",
		header.Version, s.logPath, len(s.Log), backupPath)
	return nil
}

// migrateToNDJSON rewrites the log file from the legacy single-JSON-array
// format to NDJSON with a header. This is a one-time full rewrite (not a
// hot path — it runs once per store, on the first boot after upgrading),
// so the cost that motivated moving away from whole-file rewrites
// elsewhere doesn't apply here. The original file is preserved alongside
// it so the migration is inspectable and reversible if anything looks
// wrong.
func (s *Store) migrateToNDJSON(original []byte) error {
	backupPath := s.logPath + ".pre-ndjson.bak"
	if _, err := os.Stat(backupPath); os.IsNotExist(err) {
		if err := os.WriteFile(backupPath, original, 0644); err != nil {
			return fmt.Errorf("backing up pre-migration log: %w", err)
		}
	}

	var buf bytes.Buffer
	buf.Write(NewLogHeader(s.logCreated()).Line())
	for _, entry := range s.Log {
		data, err := json.Marshal(entry)
		if err != nil {
			return fmt.Errorf("encoding entry during migration: %w", err)
		}
		buf.Write(data)
		buf.WriteByte('\n')
	}

	if err := WriteFileAtomic(s.logPath, buf.Bytes(), 0644); err != nil {
		return fmt.Errorf("writing migrated ndjson log: %w", err)
	}

	log.Printf("metadata: migrated %s from JSON-array format to NDJSON (%d entries); original preserved at %s",
		s.logPath, len(s.Log), backupPath)
	return nil
}

// appendBatchLines writes one or more entries to the log file as NDJSON
// lines using a single Write() call, and flushes them to disk. If either
// fails, nothing is left in the file. Cost is proportional to the size of the
// entries being written, not the size of the log.
func (s *Store) appendBatchLines(entries []Entry) error {
	if s.damaged != nil {
		return fmt.Errorf("metadata log is not accepting entries until the server is restarted: %w", s.damaged)
	}

	var buf bytes.Buffer
	flush := false
	for _, entry := range entries {
		data, err := json.Marshal(entry)
		if err != nil {
			return err
		}
		buf.Write(data)
		buf.WriteByte('\n')
		// A record that a capability was issued is not flushed: one is
		// written for reads too, and a capability is verified by its
		// signature, so losing the record does not lock anyone out.
		if entry.Op != OpCapability {
			flush = true
		}
	}

	f, err := os.OpenFile(s.logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return err
	}

	_, err = f.Write(buf.Bytes())
	if err == nil && flush {
		err = syncLog(f)
	}
	if err != nil {
		// The caller will be told this failed, so take back whatever part
		// got written. A partial line left in place would be joined to the
		// next entry and make the log unreadable.
		if terr := f.Truncate(info.Size()); terr != nil {
			s.damaged = fmt.Errorf("could not undo a failed append (%v): %w", terr, err)
		}
		return err
	}
	return nil
}

// syncLog flushes the log to disk. Tests replace it to make a flush fail.
var syncLog = (*os.File).Sync

// noteStashTags records a stash entry's tags in tagsByHash. Entries that are
// not stashes, or whose payload cannot be parsed, are ignored — the same
// entries TagsForHash used to skip when it scanned the log. Later entries
// overwrite earlier ones, so the most recent stash for a hash wins.
// Callers must hold s.mu for writing (or be single-threaded, as in New).
func (s *Store) noteStashTags(entry Entry) {
	if entry.Op != OpStash {
		return
	}
	var p StashPayload
	if err := json.Unmarshal(entry.Payload, &p); err != nil {
		return
	}
	s.tagsByHash[p.Hash] = p.Tags
	if prev, seen := s.originByHash[p.Hash]; !seen || (prev != "" && entry.Origin == "") {
		s.originByHash[p.Hash] = entry.Origin
	}
}

// noteNameOrigin records where the latest entry for a name came from, and when.
// Callers must hold s.mu for writing (or be single-threaded, as in New).
func (s *Store) noteNameOrigin(entry Entry) {
	if entry.Op != OpNameCreate && entry.Op != OpNameUpdate {
		return
	}
	var p NamePayload
	if err := json.Unmarshal(entry.Payload, &p); err != nil {
		return
	}
	s.nameNotes[p.Label] = nameNote{origin: entry.Origin, created: entry.Created}
}

// NameOrigin says where the latest entry for a name came from: "" for one
// made here (or no such name).
func (s *Store) NameOrigin(label string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.nameNotes[label].origin
}

// NameDate is the date of the latest entry for a name, zero if there is none.
func (s *Store) NameDate(label string) time.Time {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.nameNotes[label].created
}

// MadeHere reports whether the content with this hash has been stashed here
// other than by an import.
func (s *Store) MadeHere(hash string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	origin, ok := s.originByHash[hash]
	return ok && origin == ""
}

// OriginOf says where the content with this hash came from: "" for content
// made here (or not known at all), otherwise the source it was imported
// from. It is a map lookup.
func (s *Store) OriginOf(hash string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.originByHash[hash]
}

func (s *Store) buildIndexes() {
	for _, entry := range s.Log {
		s.entryKeys[logKey(entry)] = struct{}{}
		s.noteStashTags(entry)
		s.noteNameOrigin(entry)
		for _, idx := range s.indexes {
			idx.Add(entry)
		}
	}
}

// appendUnlocked writes entries to disk as one batch, then updates
// in-memory state to match. Callers must already hold s.mu — it exists so
// both append() (single entry, called by the existing AppendX methods,
// which already hold the lock) and AppendBatch (multiple entries, takes
// the lock itself) share one code path rather than diverging.
func (s *Store) appendUnlocked(entries []Entry) error {
	if len(entries) == 0 {
		return nil
	}

	// Write to disk first. If this fails, we return before touching
	// in-memory state, so s.Log and the indexes never get ahead of what's
	// actually durable on disk (the previous append-to-slice-then-save
	// order could leave them ahead if save() failed).
	if err := s.appendBatchLines(entries); err != nil {
		return err
	}
	s.Log = append(s.Log, entries...)
	for _, entry := range entries {
		s.entryKeys[logKey(entry)] = struct{}{}
		s.noteStashTags(entry)
		s.noteNameOrigin(entry)
		for _, idx := range s.indexes {
			idx.Add(entry)
		}
	}
	return nil
}

func (s *Store) append(entry Entry) error {
	return s.appendUnlocked([]Entry{entry})
}

// AppendBatch appends multiple entries as a single atomic unit: either all
// of them land — on disk and in memory — or none do. This is what lets
// callers build multi-entry structures (e.g. a Context: several
// is-context-for relations plus the Collection that wraps them) without a
// caller-visible window where only some of the entries exist.
//
// The lock is held for the whole batch, so no other write can interleave
// with it, and a write that fails partway is cut off again.
func (s *Store) AppendBatch(entries []Entry) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.appendUnlocked(entries)
}

// --- Append methods ---

func (s *Store) AppendStash(hash string, size int, content string) error {
	return s.AppendStashAs("", hash, size, content)
}

// AppendStashAs is AppendStash recording owner as who made the change.
func (s *Store) AppendStashAs(owner, hash string, size int, content string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	payload, err := json.Marshal(StashPayload{
		Hash: hash,
		Size: size,
		Tags: ParseTags(content),
	})
	if err != nil {
		return err
	}

	return s.append(Entry{
		Op:      OpStash,
		Created: time.Now().UTC(),
		Owner:   owner,
		Payload: payload,
	})
}

func (s *Store) AppendCollection(hash string, hashes []string) error {
	return s.AppendCollectionAs("", hash, hashes)
}

// AppendCollectionAs is AppendCollection recording owner as who made the change.
func (s *Store) AppendCollectionAs(owner, hash string, hashes []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	payload, err := json.Marshal(CollectionPayload{
		Hash:   hash,
		Hashes: hashes,
	})
	if err != nil {
		return err
	}

	return s.append(Entry{
		Op:      OpCollection,
		Created: time.Now().UTC(),
		Owner:   owner,
		Payload: payload,
	})
}

func (s *Store) AppendRelation(hash, from, rel, to string) error {
	return s.AppendRelationAs("", hash, from, rel, to)
}

// AppendRelationAs is AppendRelation recording owner as who made the change.
func (s *Store) AppendRelationAs(owner, hash, from, rel, to string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	payload, err := json.Marshal(RelationPayload{
		Hash: hash,
		From: from,
		Rel:  rel,
		To:   to,
	})
	if err != nil {
		return err
	}

	return s.append(Entry{
		Op:      OpRelation,
		Created: time.Now().UTC(),
		Owner:   owner,
		Payload: payload,
	})
}

func (s *Store) AppendNameCreate(label, hash string) error {
	return s.AppendNameCreateAs("", label, hash)
}

// AppendNameCreateAs is AppendNameCreate recording owner as who made the change.
func (s *Store) AppendNameCreateAs(owner, label, hash string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	// Check for existing name
	if idx, ok := s.indexMap["name"]; ok {
		if results := idx.Query(label); len(results) > 0 {
			return errors.New("name already exists: " + label)
		}
	}

	payload, err := json.Marshal(NamePayload{
		Label: label,
		Hash:  hash,
	})
	if err != nil {
		return err
	}

	return s.append(Entry{
		Op:      OpNameCreate,
		Created: time.Now().UTC(),
		Owner:   owner,
		Payload: payload,
	})
}

func (s *Store) AppendNameUpdate(label, hash string) error {
	return s.AppendNameUpdateAs("", label, hash)
}

// AppendNameUpdateAs is AppendNameUpdate recording owner as who made the change.
func (s *Store) AppendNameUpdateAs(owner, label, hash string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	// Check name exists
	found := false
	if idx, ok := s.indexMap["name"]; ok {
		if results := idx.Query(label); len(results) > 0 {
			found = true
		}
	}
	if !found {
		return errors.New("name does not exist: " + label)
	}

	payload, err := json.Marshal(NamePayload{
		Label: label,
		Hash:  hash,
	})
	if err != nil {
		return err
	}

	return s.append(Entry{
		Op:      OpNameUpdate,
		Created: time.Now().UTC(),
		Owner:   owner,
		Payload: payload,
	})
}

// AppendCapability records a newly issued capability in the log.
func (s *Store) AppendCapability(cap CapabilityPayload) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	payload, err := json.Marshal(cap)
	if err != nil {
		return err
	}

	return s.append(Entry{
		Op:      OpCapability,
		Created: time.Now().UTC(),
		Payload: payload,
	})
}

// AppendCapabilityRevoke records the revocation of a capability in the log
// and immediately updates the live RevokedSet so the change takes effect
// without requiring a server restart.
func (s *Store) AppendCapabilityRevoke(id, reason string, revoked *RevokedSet) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	payload, err := json.Marshal(CapabilityRevokePayload{
		ID:      id,
		Reason:  reason,
		Revoked: time.Now().UTC(),
	})
	if err != nil {
		return err
	}

	if err := s.append(Entry{
		Op:      OpCapabilityRevoke,
		Created: time.Now().UTC(),
		Payload: payload,
	}); err != nil {
		return err
	}

	// Update the live set only after the log is durably written.
	revoked.Add(id)
	return nil
}

// BuildRevokedSet walks the in-memory log and populates the provided RevokedSet
// with the ID of every capability that has been explicitly revoked.
// It also prunes IDs whose capabilities have already naturally expired,
// since they no longer need to be checked.
func (s *Store) BuildRevokedSet(revoked *RevokedSet) error {
	s.mu.RLock()
	defer s.mu.RUnlock()

	// Build a map of capability expiry times keyed by ID so we can
	// skip revocations for already-expired capabilities.
	expiry := make(map[string]time.Time)
	for _, entry := range s.Log {
		if entry.Op != OpCapability {
			continue
		}
		var cap CapabilityPayload
		if err := json.Unmarshal(entry.Payload, &cap); err != nil {
			continue
		}
		expiry[cap.ID] = cap.Expires
	}

	now := time.Now().UTC()
	for _, entry := range s.Log {
		if entry.Op != OpCapabilityRevoke {
			continue
		}
		var p CapabilityRevokePayload
		if err := json.Unmarshal(entry.Payload, &p); err != nil {
			continue
		}
		// Only add to the revoked set if the capability has not already expired.
		if exp, ok := expiry[p.ID]; !ok || exp.UTC().After(now) {
			revoked.Add(p.ID)
		}
	}

	return nil
}

// --- Capability queries ---

// CapabilitiesForPrincipal returns every capability ever issued to a given
// principal, in issuance order. Pass "" to retrieve bearer-token
// capabilities (those issued with no bound principal). This does not filter
// out revoked or expired capabilities — callers that need current validity
// should join the result against a RevokedSet and check Expires themselves,
// the same way CapabilityMiddleware.Protect does at verification time.
func (s *Store) CapabilitiesForPrincipal(principal string) []CapabilityPayload {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if idx, ok := s.indexMap["capability"]; ok {
		if cq, ok := idx.(CapabilityQuerier); ok {
			return cq.QueryRich(principal)
		}
	}
	return []CapabilityPayload{}
}

// AllCapabilities returns every capability ever issued, in log order.
func (s *Store) AllCapabilities() []CapabilityPayload {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if idx, ok := s.indexMap["capability"]; ok {
		if cq, ok := idx.(CapabilityQuerier); ok {
			return cq.All()
		}
	}
	return []CapabilityPayload{}
}

// CapabilityByID returns a single capability by its ID, if one was ever
// issued with that ID.
func (s *Store) CapabilityByID(id string) (CapabilityPayload, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if idx, ok := s.indexMap["capability"]; ok {
		if cq, ok := idx.(CapabilityQuerier); ok {
			return cq.ByID(id)
		}
	}
	return CapabilityPayload{}, false
}

// Principals returns all distinct principals that have been issued at least
// one bound capability. This is Hatcheck's closest thing to a user
// directory — there is no separate user table; a "user" is simply a
// principal string that has shown up on an issued capability.
func (s *Store) Principals() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if idx, ok := s.indexMap["capability"]; ok {
		if cq, ok := idx.(CapabilityQuerier); ok {
			return cq.Principals()
		}
	}
	return []string{}
}

// --- Query ---

// Query returns results from the named index for the given key.
func (s *Store) Query(indexName, key string) []string {
	s.mu.RLock()
	defer s.mu.RUnlock()

	for _, idx := range s.indexes {
		if idx.Name() == indexName {
			results := idx.Query(key)
			if results == nil {
				return []string{}
			}
			return results
		}
	}
	return []string{}
}

// TagsForHash returns tags from the most recent stash entry for a given hash.
// It is a map lookup; see tagsByHash.
func (s *Store) TagsForHash(hash string) []string {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if tags, ok := s.tagsByHash[hash]; ok && tags != nil {
		return tags
	}
	return []string{}
}

// AllTags returns all known tag keys from the TagIndex.
// Used to populate the relation type autocomplete vocabulary.
func (s *Store) AllTags() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if idx, ok := s.indexMap["tag"]; ok {
		if tl, ok := idx.(TagLister); ok {
			return tl.Tags()
		}
	}
	return []string{}
}

// AllDates returns every date (YYYY-MM-DD) that has at least one stash
// entry, most-recent-first. Used to populate a date-based browsing view —
// content is otherwise only reachable via a Name or by already knowing its
// hash, so this is what makes "what did I stash on a given day" possible
// even for content that was never given a Name.
func (s *Store) AllDates() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if idx, ok := s.indexMap["date"]; ok {
		if dl, ok := idx.(DateLister); ok {
			return dl.Dates()
		}
	}
	return []string{}
}

// CreatedAt returns the timestamp hash was created at, or the zero
// time.Time if it's never appeared in a creation log entry. Used to power
// recency-based views (e.g. sizing a relations treemap by how recently
// each related object was created) without walking the log per hash.
func (s *Store) CreatedAt(hash string) time.Time {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if idx, ok := s.indexMap["created"]; ok {
		if cq, ok := idx.(CreatedQuerier); ok {
			return cq.Created(hash)
		}
	}
	return time.Time{}
}

// KindOf returns the kind of object hash is — "stash", "collection", or
// "relation" — or "" if it's never appeared in a creation log entry. Used
// to label entries in a listing (e.g. distinguishing a Collection from a
// plain document in the namespace browser) without fetching and parsing
// every hash's content just to find out.
func (s *Store) KindOf(hash string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if idx, ok := s.indexMap["kind"]; ok {
		if kq, ok := idx.(KindQuerier); ok {
			return kq.Kind(hash)
		}
	}
	return ""
}

// RelationsForHash returns all outgoing and incoming relations for a given hash.
// Outgoing: relations where hash is the From end.
// Incoming: relations where hash is the To end.
func (s *Store) RelationsForHash(hash string) (outgoing []RelationPayload, incoming []RelationPayload) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if idx, ok := s.indexMap["relation"]; ok {
		if rq, ok := idx.(RelationQuerier); ok {
			outgoing = rq.QueryRich("from:" + hash)
			incoming = rq.QueryRich("to:" + hash)
			return
		}
	}
	return []RelationPayload{}, []RelationPayload{}
}

// RelationsByPredicate returns every relation whose predicate is rel, in the
// order the relations were recorded. Callers that treat a predicate as a
// toggle (e.g. "archived" / "unarchived") rely on that order: the last entry
// for a given From wins.
func (s *Store) RelationsByPredicate(rel string) []RelationPayload {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if idx, ok := s.indexMap["relation"]; ok {
		if rq, ok := idx.(RelationQuerier); ok {
			if found := rq.QueryRich("rel:" + rel); found != nil {
				return found
			}
		}
	}
	return []RelationPayload{}
}

// NameEntry holds a label and the hash it points to.
type NameEntry struct {
	Label string `json:"label"`
	Hash  string `json:"hash"`
	// Origin is where the name's latest change was imported from, empty if
	// it was made here.
	Origin string
}

// NamesInNamespace returns all Names whose label starts with namespace+"/".
// The namespace prefix is stripped from the returned labels.
func (s *Store) NamesInNamespace(namespace string) []NameEntry {
	s.mu.RLock()
	defer s.mu.RUnlock()

	prefix := namespace + "/"
	if idx, ok := s.indexMap["name"]; ok {
		if nl, ok := idx.(NameLister); ok {
			names := nl.ListNamespace(prefix)
			for i := range names {
				names[i].Origin = s.nameNotes[prefix+names[i].Label].origin
			}
			return names
		}
	}
	return []NameEntry{}
}

// Namespaces returns all unique namespace prefixes across all Names.
func (s *Store) Namespaces() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if idx, ok := s.indexMap["name"]; ok {
		if nl, ok := idx.(NameLister); ok {
			return nl.Namespaces()
		}
	}
	return []string{}
}

// --- Role methods ---

// AppendRoleAssign records the assignment of a role to a principal in the log
// and updates the live RoleIndex immediately.
func (s *Store) AppendRoleAssign(principal, role, assignedBy, reason string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	payload, err := json.Marshal(RoleAssignPayload{
		Principal:  principal,
		Role:       role,
		AssignedBy: assignedBy,
		Reason:     reason,
	})
	if err != nil {
		return err
	}

	return s.append(Entry{
		Op:      OpRoleAssign,
		Created: time.Now().UTC(),
		Payload: payload,
	})
}

// AppendRoleRevoke records the removal of a role from a principal in the log
// and updates the live RoleIndex immediately.
func (s *Store) AppendRoleRevoke(principal, role, revokedBy, reason string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	payload, err := json.Marshal(RoleRevokePayload{
		Principal: principal,
		Role:      role,
		RevokedBy: revokedBy,
		Reason:    reason,
	})
	if err != nil {
		return err
	}

	return s.append(Entry{
		Op:      OpRoleRevoke,
		Created: time.Now().UTC(),
		Payload: payload,
	})
}

// RolesForPrincipal returns the current role names held by the given principal.
func (s *Store) RolesForPrincipal(principal string) []string {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if idx, ok := s.indexMap["role"]; ok {
		if rq, ok := idx.(RoleQuerier); ok {
			return rq.RolesForPrincipal(principal)
		}
	}
	return []string{}
}

// PrincipalsForRole returns the principals currently holding the given role.
func (s *Store) PrincipalsForRole(role string) []string {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if idx, ok := s.indexMap["role"]; ok {
		if rq, ok := idx.(RoleQuerier); ok {
			return rq.PrincipalsForRole(role)
		}
	}
	return []string{}
}

// Roles returns every distinct role name that currently means something —
// has an active member, has a grant defined, or both. See RoleIndex.Roles
// for why both sides matter.
func (s *Store) Roles() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if idx, ok := s.indexMap["role"]; ok {
		if rq, ok := idx.(RoleQuerier); ok {
			return rq.Roles()
		}
	}
	return []string{}
}

// AppendRoleGrantAdd records that a role's definition grants a capability
// template (hash+perm) and updates the live RoleIndex immediately. This
// only defines what the role *means* — it does not by itself issue any
// capabilities. Retroactively issuing this grant to existing role members
// is the caller's responsibility (see server/role_capability.go).
func (s *Store) AppendRoleGrantAdd(role, hash, perm, addedBy, reason string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	payload, err := json.Marshal(RoleGrantPayload{
		Role:    role,
		Hash:    hash,
		Perm:    perm,
		AddedBy: addedBy,
		Reason:  reason,
	})
	if err != nil {
		return err
	}

	return s.append(Entry{
		Op:      OpRoleGrantAdd,
		Created: time.Now().UTC(),
		Payload: payload,
	})
}

// AppendRoleGrantRemove records the removal of a capability template from a
// role's definition and updates the live RoleIndex immediately. This does
// not by itself revoke anything already issued — the caller is responsible
// for revoking any live capabilities that were issued under this grant (see
// server/role_capability.go).
func (s *Store) AppendRoleGrantRemove(role, hash, perm, removedBy, reason string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	payload, err := json.Marshal(RoleGrantRemovePayload{
		Role:      role,
		Hash:      hash,
		Perm:      perm,
		RemovedBy: removedBy,
		Reason:    reason,
	})
	if err != nil {
		return err
	}

	return s.append(Entry{
		Op:      OpRoleGrantRemove,
		Created: time.Now().UTC(),
		Payload: payload,
	})
}

// GrantsForRole returns the capability templates currently defined for the
// given role — what a principal receives when assigned it.
func (s *Store) GrantsForRole(role string) []RoleGrant {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if idx, ok := s.indexMap["role"]; ok {
		if rq, ok := idx.(RoleQuerier); ok {
			return rq.GrantsForRole(role)
		}
	}
	return []RoleGrant{}
}

// CapabilitiesForPrincipalRole returns the capabilities issued to principal
// that are annotated with the given role and are still live — not expired,
// and not present in revoked (pass nil to skip the revocation check, e.g.
// when the caller only cares about which grants are already represented
// regardless of subsequent revocation). Used both to avoid re-issuing a
// grant a principal already holds, and to find what to revoke when a role
// or a role's grant is removed.
//
// This delegates to CapabilitiesForPrincipal, which takes its own read lock,
// so it must not be called while s.mu is already held.
func (s *Store) CapabilitiesForPrincipalRole(principal, role string, revoked *RevokedSet) []CapabilityPayload {
	all := s.CapabilitiesForPrincipal(principal)

	now := time.Now().UTC()
	result := make([]CapabilityPayload, 0, len(all))
	for _, cap := range all {
		if cap.Role != role {
			continue
		}
		if revoked != nil && revoked.IsRevoked(cap.ID) {
			continue
		}
		if cap.Expires.UTC().Before(now) {
			continue
		}
		result = append(result, cap)
	}
	return result
}

// IndexNames returns the names of all registered indexes.
func (s *Store) IndexNames() []string {
	names := make([]string, len(s.indexes))
	for i, idx := range s.indexes {
		names[i] = idx.Name()
	}
	return names
}

// EntriesFrom returns up to limit log entries starting at position after,
// where position 0 is the first entry (the log header is not counted). It
// also returns next, the position to resume from, and total, the number of
// entries in the log now. A reader that keeps asking from next until next ==
// total sees every entry exactly once, in order, even while others append.
//
// Positions only mean something against the same log: a log that was
// replaced by a restore or an older backup may be shorter. ok is false when
// after is past the end of the log, so the caller can tell the reader to
// start over instead of silently returning nothing.
func (s *Store) EntriesFrom(after, limit int) (entries []Entry, next, total int, ok bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	total = len(s.Log)
	if after < 0 || after > total {
		return nil, after, total, false
	}
	end := total
	if limit >= 0 && after+limit < end {
		end = after + limit
	}
	entries = make([]Entry, end-after)
	copy(entries, s.Log[after:end])
	return entries, end, total, true
}
