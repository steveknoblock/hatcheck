package share

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/steveknoblock/hatcheck/internal/cas"
	"github.com/steveknoblock/hatcheck/internal/metadata"
)

// Manifest records provenance information for an export.
type Manifest struct {
	Source    string    `json:"source"`
	Exported  time.Time `json:"exported"`
	Version   string    `json:"version"`
	Objects   int       `json:"objects"`
	Name      string    `json:"name,omitempty"`      // set for single-name partial exports
	Namespace string    `json:"namespace,omitempty"` // set for namespace-scoped partial exports
}

const manifestVersion = "1"

// objectEntryName matches the archive path of an object: two hex characters
// of its hash as the directory and the rest as the file name.
var objectEntryName = regexp.MustCompile(`^objects/[0-9a-f]{2}/[0-9a-f]{62}$`)

// syncLog flushes the log to disk. Tests replace it to make a flush fail.
var syncLog = (*os.File).Sync

// Export bundles the CAS objects and metadata log into a tar.gz archive.
// Exactly one of name or namespace may be set (or neither, for a full export):
//   - name and namespace both empty: full export of every object and the
//     entire log.
//   - name set: partial export of everything reachable from that single
//     name.
//   - namespace set: partial export of everything reachable from every
//     name currently defined within that namespace, unioned together.
//
// The output file is named <source>.tar.gz unless outPath is specified.
func Export(objPath, metaPath, source, name, namespace, outPath string) error {
	if name != "" && namespace != "" {
		return fmt.Errorf("name and namespace are mutually exclusive")
	}

	if outPath == "" {
		outPath = source + ".tar.gz"
	}

	// Determine which hashes to export, and which name labels the partial
	// export covers (used later to filter the log).
	var hashes map[string]bool
	var names []string
	switch {
	case name != "":
		var err error
		hashes, err = reachableHashes(name, objPath, metaPath)
		if err != nil {
			return fmt.Errorf("resolving name %q: %w", name, err)
		}
		if len(hashes) == 0 {
			return fmt.Errorf("name %q not found or has no reachable objects", name)
		}
		names = []string{name}

	case namespace != "":
		var err error
		hashes, names, err = reachableHashesForNamespace(namespace, objPath, metaPath)
		if err != nil {
			return fmt.Errorf("resolving namespace %q: %w", namespace, err)
		}
	}

	// Create the output file.
	outFile, err := os.Create(outPath)
	if err != nil {
		return fmt.Errorf("creating output file: %w", err)
	}
	defer outFile.Close()

	gz := gzip.NewWriter(outFile)
	defer gz.Close()

	tw := tar.NewWriter(gz)
	defer tw.Close()

	// Collect objects to export.
	type objectEntry struct {
		archivePath string
		diskPath    string
		info        os.FileInfo
	}
	var objects []objectEntry

	err = filepath.Walk(objPath, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() || cas.IsTemp(info.Name()) {
			return nil
		}
		shard := filepath.Base(filepath.Dir(path))
		file := filepath.Base(path)
		hash := shard + file

		if hashes != nil && !hashes[hash] {
			return nil // skip — not reachable from the named root
		}

		rel, err := filepath.Rel(objPath, path)
		if err != nil {
			return err
		}
		objects = append(objects, objectEntry{
			// Tar archives are always POSIX-style regardless of host OS.
			// filepath.Join would use '\' on Windows here, which Import's
			// strings.HasPrefix(hdr.Name, "objects/") check would then
			// never match — silently skipping every object on import.
			// filepath.ToSlash normalizes rel before joining so the
			// archive path is forward-slash on every platform.
			archivePath: "objects/" + filepath.ToSlash(rel),
			diskPath:    path,
			info:        info,
		})
		return nil
	})
	if err != nil {
		return fmt.Errorf("walking objects: %w", err)
	}

	// Write manifest.
	manifest := Manifest{
		Source:    source,
		Exported:  time.Now().UTC(),
		Version:   manifestVersion,
		Objects:   len(objects),
		Name:      name,
		Namespace: namespace,
	}
	manifestData, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding manifest: %w", err)
	}
	if err := writeBytes(tw, "manifest.json", manifestData); err != nil {
		return fmt.Errorf("writing manifest: %w", err)
	}

	// Write CAS objects.
	for _, obj := range objects {
		if err := writeFile(tw, obj.archivePath, obj.diskPath, obj.info); err != nil {
			return fmt.Errorf("writing object: %w", err)
		}
	}

	// Write metadata log — full log for full export, filtered for partial.
	logEntries, err := readLog(metaPath)
	if err != nil {
		return fmt.Errorf("reading log: %w", err)
	}

	if hashes != nil {
		logEntries = filterLog(logEntries, hashes, names)
	}

	if len(logEntries) > 0 {
		logData, err := json.MarshalIndent(logEntries, "", "  ")
		if err != nil {
			return fmt.Errorf("encoding log: %w", err)
		}
		if err := writeBytes(tw, "metadata/log.json", logData); err != nil {
			return fmt.Errorf("writing log: %w", err)
		}
	}

	return nil
}

// ImportOptions limit what an import may do when it is made on behalf of a
// signed-in user. The zero value is the unrestricted import used from the
// command line by whoever runs the server.
type ImportOptions struct {
	// Owner, when set, is recorded as the owner of every imported log entry,
	// replacing whatever owner the archive claimed. An archive is made by
	// someone else, so what it says about who owns its entries is not
	// believed.
	Owner string
	// NamePrefix is put in front of the manifest source on every imported
	// name label, so a user's imports land under their own user ID.
	NamePrefix string
	// ContentOnly drops every entry that is not content: stashes,
	// collections, relations and names. Capabilities, revocations and roles
	// in an archive are never applied on a user's say-so.
	ContentOnly bool

	// origin is the cleaned manifest source, stamped on every imported entry
	// so that imported data can be told apart from the user's own. It is set
	// by ImportWith, never by callers: it comes from the archive, but only
	// after CleanOrigin has made it safe to compare and filter on.
	origin string
}

// originMaxLen bounds a cleaned origin.
const originMaxLen = 64

var originUnsafe = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// CleanOrigin turns an archive's claimed source into a short, plain label:
// letters, digits, dot, underscore and hyphen only. The source is chosen by
// whoever made the archive, so it is not used as it came.
func CleanOrigin(source string) string {
	s := strings.Trim(originUnsafe.ReplaceAllString(source, "-"), "-.")
	if len(s) > originMaxLen {
		s = s[:originMaxLen]
	}
	if s == "" {
		return "import"
	}
	return s
}

// Import unpacks a tar.gz archive into the destination CAS and metadata store.
// The source from the manifest is used to prefix name labels.
// Existing CAS objects are silently skipped. The destination log's header
// is checked before anything is written, so an import into a store whose
// log is in a newer format than this build understands changes nothing.
func Import(archivePath, objPath, metaPath string) error {
	return ImportWith(archivePath, objPath, metaPath, ImportOptions{})
}

// ImportWith is Import with the restrictions in opts.
func ImportWith(archivePath, objPath, metaPath string, opts ImportOptions) error {
	if err := checkDestinationLog(metaPath); err != nil {
		return err
	}

	f, err := os.Open(archivePath)
	if err != nil {
		return fmt.Errorf("opening archive: %w", err)
	}
	defer f.Close()

	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("reading gzip: %w", err)
	}
	defer gz.Close()

	tr := tar.NewReader(gz)

	var manifest *Manifest
	var logEntries []json.RawMessage

	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("reading archive: %w", err)
		}

		switch hdr.Name {
		case "manifest.json":
			data, err := io.ReadAll(tr)
			if err != nil {
				return fmt.Errorf("reading manifest: %w", err)
			}
			manifest = &Manifest{}
			if err := json.Unmarshal(data, manifest); err != nil {
				return fmt.Errorf("parsing manifest: %w", err)
			}

		case "metadata/log.json":
			data, err := io.ReadAll(tr)
			if err != nil {
				return fmt.Errorf("reading log: %w", err)
			}
			if err := json.Unmarshal(data, &logEntries); err != nil {
				return fmt.Errorf("parsing log: %w", err)
			}

		default:
			if !strings.HasPrefix(hdr.Name, "objects/") {
				continue
			}
			// The name comes from the archive, so it is used as a path only
			// if it is exactly a shard directory and a file within it.
			// Anything else could point outside the store.
			if hdr.Typeflag != tar.TypeReg || !objectEntryName.MatchString(hdr.Name) {
				return fmt.Errorf("archive holds %q, which is not an object file", hdr.Name)
			}
			rel := strings.TrimPrefix(hdr.Name, "objects/")
			destPath := filepath.Join(objPath, rel)

			if _, err := os.Stat(destPath); err == nil {
				continue // already exists — skip
			}

			data, err := io.ReadAll(tr)
			if err != nil {
				return fmt.Errorf("reading object: %w", err)
			}
			if err := cas.WriteObject(destPath, data); err != nil {
				return fmt.Errorf("writing object: %w", err)
			}
		}
	}

	if manifest == nil {
		return fmt.Errorf("archive missing manifest.json")
	}

	if len(logEntries) == 0 {
		return nil
	}

	opts.origin = CleanOrigin(manifest.Source)
	prefixed, err := rewriteImported(logEntries, opts.NamePrefix+manifest.Source, opts)
	if err != nil {
		return fmt.Errorf("preparing log entries: %w", err)
	}
	// A signed-in user's import only ever adds: it must not repoint a name
	// that was made here.
	if opts.Owner != "" {
		if prefixed, err = keepNamesMadeHere(prefixed, metaPath); err != nil {
			return fmt.Errorf("checking existing names: %w", err)
		}
	}
	if len(prefixed) == 0 {
		return nil
	}

	if err := mergeLog(metaPath, prefixed); err != nil {
		return fmt.Errorf("merging log: %w", err)
	}

	return nil
}

// keepNamesMadeHere drops the imported name entries whose label is already a
// name made in the destination store (one with an entry that has no origin).
func keepNamesMadeHere(imported []json.RawMessage, metaPath string) ([]json.RawMessage, error) {
	existing, err := readLog(metaPath)
	if err != nil {
		return nil, err
	}
	nameOf := func(raw json.RawMessage) (label, origin string) {
		var e struct {
			Op      string `json:"op"`
			Origin  string `json:"origin"`
			Payload struct {
				Label string `json:"label"`
			} `json:"payload"`
		}
		if json.Unmarshal(raw, &e) != nil || (e.Op != "name-create" && e.Op != "name-update") {
			return "", ""
		}
		return e.Payload.Label, e.Origin
	}
	madeHere := map[string]bool{}
	for _, raw := range existing {
		if label, origin := nameOf(raw); label != "" && origin == "" {
			madeHere[label] = true
		}
	}
	kept := imported[:0:0]
	for _, raw := range imported {
		if label, _ := nameOf(raw); label == "" || !madeHere[label] {
			kept = append(kept, raw)
		}
	}
	return kept, nil
}

// --- Reachability ---

// reachableHashes returns the set of all hashes reachable from a named root.
// It follows Collections and Relations recursively with cycle detection.
func reachableHashes(name, objPath, metaPath string) (map[string]bool, error) {
	// Resolve name to root hash via the name index in the log.
	rootHash, err := resolveNameFromLog(name, metaPath)
	if err != nil {
		return nil, err
	}

	visited := make(map[string]bool)
	if err := traverse(rootHash, objPath, visited); err != nil {
		return nil, err
	}
	return visited, nil
}

// namesInNamespace returns every distinct name label in the log whose
// label begins with "<namespace>/", in first-seen order. It scans the raw
// log directly (rather than going through metadata.Store) to stay
// consistent with resolveNameFromLog and the rest of this package, which
// operates on export/import archives independently of a running store.
func namesInNamespace(namespace, metaPath string) ([]string, error) {
	entries, err := readLog(metaPath)
	if err != nil {
		return nil, err
	}

	type envelope struct {
		Op      string          `json:"op"`
		Payload json.RawMessage `json:"payload"`
	}
	type namePayload struct {
		Label string `json:"label"`
		Hash  string `json:"hash"`
	}

	prefix := namespace + "/"
	seen := make(map[string]bool)
	var names []string

	for _, raw := range entries {
		var env envelope
		if err := json.Unmarshal(raw, &env); err != nil {
			continue
		}
		if env.Op != "name-create" && env.Op != "name-update" {
			continue
		}
		var p namePayload
		if err := json.Unmarshal(env.Payload, &p); err != nil {
			continue
		}
		if !strings.HasPrefix(p.Label, prefix) {
			continue
		}
		if !seen[p.Label] {
			seen[p.Label] = true
			names = append(names, p.Label)
		}
	}

	return names, nil
}

// reachableHashesForNamespace returns the union of all hashes reachable
// from the current hash of every name defined in the given namespace,
// along with the list of names that were resolved (for later log
// filtering). A single visited set is shared across all names so
// overlapping subtrees — a Collection referenced by two documents in the
// same namespace, for example — are only walked once.
func reachableHashesForNamespace(namespace, objPath, metaPath string) (map[string]bool, []string, error) {
	names, err := namesInNamespace(namespace, metaPath)
	if err != nil {
		return nil, nil, err
	}
	if len(names) == 0 {
		return nil, nil, fmt.Errorf("namespace %q not found or has no names", namespace)
	}

	visited := make(map[string]bool)
	for _, name := range names {
		rootHash, err := resolveNameFromLog(name, metaPath)
		if err != nil {
			return nil, nil, fmt.Errorf("resolving name %q: %w", name, err)
		}
		if err := traverse(rootHash, objPath, visited); err != nil {
			return nil, nil, err
		}
	}

	return visited, names, nil
}

// traverse recursively visits a hash and all hashes reachable from it.
func traverse(hash, objPath string, visited map[string]bool) error {
	if visited[hash] {
		return nil // already visited — cycle detected, stop
	}
	visited[hash] = true

	// Read the object content.
	content, err := readObject(hash, objPath)
	if err != nil {
		return err
	}

	// Try to parse as a Collection — JSON array of strings.
	var collection []string
	if err := json.Unmarshal([]byte(content), &collection); err == nil {
		for _, h := range collection {
			// A JSON array of other strings is just content.
			if !cas.ValidHash(h) {
				continue
			}
			if err := traverse(h, objPath, visited); err != nil {
				return err
			}
		}
		return nil
	}

	// Try to parse as a Relation — JSON object with from/rel/to.
	var relation struct {
		From string `json:"from"`
		To   string `json:"to"`
	}
	if err := json.Unmarshal([]byte(content), &relation); err == nil {
		if cas.ValidHash(relation.From) {
			if err := traverse(relation.From, objPath, visited); err != nil {
				return err
			}
		}
		if cas.ValidHash(relation.To) {
			if err := traverse(relation.To, objPath, visited); err != nil {
				return err
			}
		}
		return nil
	}

	// Plain object — already added to visited, nothing to recurse into.
	return nil
}

// readObject reads the content of a CAS object by hash.
func readObject(hash, objPath string) (string, error) {
	// Hashes reach here from names and from inside stored objects.
	if !cas.ValidHash(hash) {
		return "", fmt.Errorf("reading object: not a hash: %q", hash)
	}
	shard := hash[0:2]
	file := hash[2:]
	path := filepath.Join(objPath, shard, file)
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("reading object %s: %w", hash, err)
	}
	return string(data), nil
}

// resolveNameFromLog finds the most recent hash for a name label in the log.
func resolveNameFromLog(name, metaPath string) (string, error) {
	entries, err := readLog(metaPath)
	if err != nil {
		return "", err
	}

	type envelope struct {
		Op      string          `json:"op"`
		Payload json.RawMessage `json:"payload"`
	}
	type namePayload struct {
		Label string `json:"label"`
		Hash  string `json:"hash"`
	}

	// Walk in reverse to find most recent entry for this name.
	for i := len(entries) - 1; i >= 0; i-- {
		var env envelope
		if err := json.Unmarshal(entries[i], &env); err != nil {
			continue
		}
		if env.Op != "name-create" && env.Op != "name-update" {
			continue
		}
		var p namePayload
		if err := json.Unmarshal(env.Payload, &p); err != nil {
			continue
		}
		if p.Label == name {
			return p.Hash, nil
		}
	}

	return "", fmt.Errorf("name %q not found", name)
}

// filterLog returns only log entries relevant to the given hash set and
// name labels. names may contain a single label (single-name export) or
// several (namespace export); every name-create/name-update entry whose
// label appears in names is retained, preserving each label's full history.
func filterLog(entries []json.RawMessage, hashes map[string]bool, names []string) []json.RawMessage {
	type envelope struct {
		Op      string          `json:"op"`
		Payload json.RawMessage `json:"payload"`
	}
	type hashPayload struct {
		Hash string `json:"hash"`
	}
	type namePayload struct {
		Label string `json:"label"`
		Hash  string `json:"hash"`
	}

	nameSet := make(map[string]bool, len(names))
	for _, n := range names {
		nameSet[n] = true
	}

	var result []json.RawMessage

	for _, raw := range entries {
		var env envelope
		if err := json.Unmarshal(raw, &env); err != nil {
			continue
		}

		switch env.Op {
		case "stash", "collection", "relation":
			var p hashPayload
			if err := json.Unmarshal(env.Payload, &p); err != nil {
				continue
			}
			if hashes[p.Hash] {
				result = append(result, raw)
			}

		case "name-create", "name-update":
			var p namePayload
			if err := json.Unmarshal(env.Payload, &p); err != nil {
				continue
			}
			if nameSet[p.Label] {
				result = append(result, raw)
			}
		}
	}

	return result
}

// --- Log helpers ---

// readLog reads the live store's on-disk log: a header line followed by
// NDJSON (one compact JSON entry per line). This package works directly
// off the raw log, independent of a running Store, but takes the header
// rules from internal/metadata so there is one definition of which log
// formats are readable. The header is checked and left out; only entries
// are returned. A log written before headers existed is read as entries
// from its first line.
//
// A store that has never been opened via metadata.Store.load() could
// still be sitting in the older single-JSON-array format, so that shape
// is also accepted here for safety — but nothing in this package ever
// writes that format back out.
func readLog(metaPath string) ([]json.RawMessage, error) {
	logPath := filepath.Join(metaPath, "log.json")
	data, err := os.ReadFile(logPath)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return nil, nil
	}

	if trimmed := bytes.TrimLeft(data, " \t\r\n"); len(trimmed) > 0 && trimmed[0] == '[' {
		var entries []json.RawMessage
		if err := json.Unmarshal(data, &entries); err != nil {
			return nil, err
		}
		return entries, nil
	}

	_, data, err = metadata.SplitLogHeader(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", logPath, err)
	}

	var entries []json.RawMessage
	for _, line := range bytes.Split(data, []byte("\n")) {
		line = bytes.TrimRight(line, "\r")
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		entries = append(entries, append([]byte(nil), line...))
	}

	// A last line that isn't valid JSON is an interrupted write (a crash
	// mid-append), not a committed entry; the store drops it the same way
	// and trims it from the file on its next boot. Skip it here so an
	// export taken before that boot still works. The file is not changed.
	if n := len(entries); n > 0 && !json.Valid(entries[n-1]) {
		entries = entries[:n-1]
	}
	return entries, nil
}

// prefixNameLabels applies "<source>/" prefix to name-create and name-update labels.
func prefixNameLabels(entries []json.RawMessage, source string) ([]json.RawMessage, error) {
	return rewriteImported(entries, source, ImportOptions{})
}

// contentOps are the log operations a restricted import keeps.
var contentOps = map[string]bool{
	"stash": true, "collection": true, "relation": true,
	"name-create": true, "name-update": true,
}

// rewriteImported prepares archive log entries for the destination log:
// name labels get the prefix, entries are stamped with opts.Owner when it is
// set, and with opts.ContentOnly anything that is not content is dropped.
// Whatever owner an entry came with is discarded, so an archive can never
// make entries look like someone else's.
func rewriteImported(entries []json.RawMessage, source string, opts ImportOptions) ([]json.RawMessage, error) {
	type envelope struct {
		Op      string          `json:"op"`
		Created time.Time       `json:"created"`
		Owner   string          `json:"owner,omitempty"`
		Origin  string          `json:"origin,omitempty"`
		Payload json.RawMessage `json:"payload"`
	}
	type namePayload struct {
		Label string `json:"label"`
		Hash  string `json:"hash"`
	}

	result := make([]json.RawMessage, 0, len(entries))

	for _, raw := range entries {
		var env envelope
		if err := json.Unmarshal(raw, &env); err != nil {
			return nil, err
		}
		if opts.ContentOnly && !contentOps[env.Op] {
			continue
		}
		env.Owner = opts.Owner
		// Whatever origin the archive claimed is discarded; an entry is
		// "from" the archive it arrived in, however many hands it passed
		// through before.
		env.Origin = opts.origin

		if env.Op == "name-create" || env.Op == "name-update" {
			var p namePayload
			if err := json.Unmarshal(env.Payload, &p); err != nil {
				return nil, err
			}
			p.Label = source + "/" + p.Label
			newPayload, err := json.Marshal(p)
			if err != nil {
				return nil, err
			}
			env.Payload = newPayload
		}

		modified, err := json.Marshal(env)
		if err != nil {
			return nil, err
		}
		result = append(result, modified)
	}

	return result, nil
}

// mergeLog appends entries to the destination log file as NDJSON lines —
// a real append (O_APPEND), not a read-modify-rewrite of the whole file,
// for the same reason Store.appendLine avoids it.
//
// If the destination log doesn't exist yet (or is empty), it's created
// with a header. If it exists but is still in the legacy single-JSON-array
// format (a store that predates the NDJSON migration and has never been
// opened via metadata.Store.load()), it's migrated to NDJSON with a header
// first so the append below lands on a consistent file rather than
// corrupting it by mixing formats. An NDJSON log with a header is checked
// first, so entries are never appended to a log in a newer format than
// this build understands. An NDJSON log without a header is appended to
// as it is; metadata.Store.load() adds the header the next time the store
// opens.
func mergeLog(metaPath string, entries []json.RawMessage) error {
	if err := os.MkdirAll(metaPath, 0755); err != nil {
		return err
	}

	logPath := filepath.Join(metaPath, "log.json")

	data, err := os.ReadFile(logPath)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	needNewline := false
	switch trimmed := bytes.TrimLeft(data, " \t\r\n"); {
	case len(trimmed) == 0:
		if err := metadata.WriteFileAtomic(logPath, metadata.NewLogHeader(time.Now()).Line(), 0644); err != nil {
			return fmt.Errorf("creating destination log: %w", err)
		}
	case trimmed[0] == '[':
		var existing []json.RawMessage
		if err := json.Unmarshal(data, &existing); err != nil {
			return fmt.Errorf("parsing legacy log for migration: %w", err)
		}
		var buf bytes.Buffer
		buf.Write(metadata.NewLogHeader(legacyCreated(existing)).Line())
		for _, raw := range existing {
			var compact bytes.Buffer
			if err := json.Compact(&compact, raw); err != nil {
				return fmt.Errorf("compacting entry during legacy migration: %w", err)
			}
			buf.Write(compact.Bytes())
			buf.WriteByte('\n')
		}
		if err := metadata.WriteFileAtomic(logPath, buf.Bytes(), 0644); err != nil {
			return fmt.Errorf("migrating legacy log before merge: %w", err)
		}
	default:
		if _, _, err := metadata.SplitLogHeader(data); err != nil {
			return fmt.Errorf("%s: %w", logPath, err)
		}
		// If the last line has no newline after it, add one so the first
		// merged entry starts on a line of its own.
		needNewline = data[len(data)-1] != '\n'
	}

	// Build everything first, so that nothing is appended if an entry is bad.
	var out bytes.Buffer
	if needNewline {
		out.WriteByte('\n')
	}
	for _, raw := range entries {
		// Entries sourced from an import archive may still be
		// pretty-printed (Export writes the archive's log with
		// MarshalIndent for readability), which would embed literal
		// newlines and break the one-line-per-entry NDJSON invariant.
		// Compact defensively regardless of source.
		if err := json.Compact(&out, raw); err != nil {
			return fmt.Errorf("compacting log entry for merge: %w", err)
		}
		out.WriteByte('\n')
	}

	f, err := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return err
	}
	_, err = f.Write(out.Bytes())
	if err == nil {
		err = syncLog(f)
	}
	if err != nil {
		// Take back the whole merge, so a failed import adds no entries.
		if terr := f.Truncate(info.Size()); terr != nil {
			return fmt.Errorf("appending to log: %v; removing the partial entries also failed: %w", err, terr)
		}
		return fmt.Errorf("appending to log: %w", err)
	}
	return nil
}

// checkDestinationLog refuses a destination log whose header names another
// format or a newer version, or whose last line is incomplete (a crash
// mid-append that the store has not yet repaired: appending after it would
// join the imported entries to the broken line). A missing, empty, legacy
// or header-less log is fine: mergeLog creates or upgrades it.
func checkDestinationLog(metaPath string) error {
	logPath := filepath.Join(metaPath, "log.json")
	data, err := os.ReadFile(logPath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if trimmed := bytes.TrimLeft(data, " \t\r\n"); len(trimmed) == 0 || trimmed[0] == '[' {
		return nil
	}
	_, rest, err := metadata.SplitLogHeader(data)
	if err != nil {
		return fmt.Errorf("%s: %w", logPath, err)
	}
	if last := lastLine(rest); last != nil && !json.Valid(last) {
		return fmt.Errorf("%s ends with an incomplete line (likely an interrupted write); start the server once to repair it, then import again", logPath)
	}
	return nil
}

// lastLine returns the last non-blank line of data, or nil if there is none.
func lastLine(data []byte) []byte {
	lines := bytes.Split(data, []byte("\n"))
	for i := len(lines) - 1; i >= 0; i-- {
		if line := bytes.TrimSpace(lines[i]); len(line) > 0 {
			return line
		}
	}
	return nil
}

// legacyCreated returns the time of the first entry in a legacy log, used
// as the creation time in the header it gets on migration, or now if the
// log has no readable first entry.
func legacyCreated(entries []json.RawMessage) time.Time {
	if len(entries) > 0 {
		var first struct {
			Created time.Time `json:"created"`
		}
		if json.Unmarshal(entries[0], &first) == nil && !first.Created.IsZero() {
			return first.Created
		}
	}
	return time.Now()
}

// --- Tar helpers ---

func writeFile(tw *tar.Writer, name, path string, info os.FileInfo) error {
	hdr := &tar.Header{
		Name:    name,
		Mode:    0644,
		Size:    info.Size(),
		ModTime: info.ModTime(),
	}
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(tw, f)
	return err
}

func writeBytes(tw *tar.Writer, name string, data []byte) error {
	hdr := &tar.Header{
		Name:    name,
		Mode:    0644,
		Size:    int64(len(data)),
		ModTime: time.Now(),
	}
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	_, err := tw.Write(data)
	return err
}
