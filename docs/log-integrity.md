# Metadata Log Integrity

How the metadata log (`metadata/log.json`) is protected from corruption, and what it does not protect against.

Layers 1–4 and 6 are on `develop-go`. Layer 5 (repair at boot) was added on `feature/log-recovery`; confirm it is merged before relying on it.

## 1. Append-only structure

- The log is NDJSON: one compact JSON entry per line. Entries are only ever added at the end.
- A crash can damage at most the last line. Earlier entries are never rewritten.
- Each write goes out as a single `Write()` call with `O_APPEND`, so a multi-entry batch (`AppendBatch`) is all-or-nothing at the syscall level.
- In-memory indexes are updated only after the disk write succeeds.

## 2. Format header

The first line of the file is a single JSON object:

```json
{"format":"hatcheck-log","version":1,"created":"2026-08-27T03:03:42.82801461Z"}
```

- A build refuses to load a log in another format or a newer version than it supports, and leaves the file untouched. A stale binary therefore fails with a clear message instead of misreading the log.
- The header is not an entry: it is never added to `Store.Log`, never passed to an index and never exported.
- `LogVersion` in `internal/metadata/header.go` is the newest version a build understands. Raise it only when the file encoding or the meaning of entries changes in a way older builds would misread.
- A log with no header (written before headers existed) is upgraded on first boot.

## 3. Loading rules

- A broken line **in the middle** of the log is real corruption. The server refuses to start and reports the line number, rather than silently dropping a committed entry.
- A broken **last** line is treated as an interrupted write (a crash mid-append) and dropped with a warning.

## 4. Safe whole-file rewrites

The whole file is rewritten only in one-time upgrades: array format to NDJSON, and adding the header.

- The original is saved first as `log.json.pre-ndjson.bak` or `log.json.pre-header.bak`.
- The new contents go to a temporary file, are flushed (`Sync`), and are renamed into place. Renaming within a filesystem is atomic, so a crash leaves either the old file or the new one, never a mix.
- `hatcheck.sh` replaces the server binary the same way.

## 5. Repair at boot

Without this, boot dropped a broken last line from memory but left it in the file. The next append landed on the same line, and the boot after that dropped the new entry too.

- A broken last line is copied to `log.json.crash-<time>` and then cut off the file, so the file matches what was loaded and the next append starts on its own line.
- A complete last line with no newline after it gets one. A header with no newline after it is handled the same way.
- `WriteFileAtomic` flushes the directory after the rename, so the rename itself survives a power cut.
- Export skips a broken last line and leaves the file unchanged. Import refuses a destination log with a broken last line, before writing anything, and asks you to start the server once to repair it. A destination log that only lacks a final newline gets one before the import appends.

## 6. Operational protection

- `hatcheck.sh` rebuilds before every `start` and `restart`, and the server logs the commit it was built from as its first line (`hatcheck build: rev=... modified=...`).
- `backup.sh` and `restore.sh` cover the `objects/` and `metadata/` directories. See [Backup and restore](#backup-and-restore).

## Backup and restore

`./backup.sh [directory]` writes a timestamped archive, to `~/backups/hatcheck` unless a directory is given. A given directory must already exist.

- It can run while the server is up. `metadata/` is archived before `objects/`, and an object is written before its log entry, so every entry in the backup has its object.
- The archive is built, unpacked and checked with `hatcheck verify` in a `backup-tmp.*` folder beside the store, and only the finished file is copied to the destination, so the destination can be a synced folder.
- It is checked before the backup is reported good. One that fails is kept with `.unverified` added to its name, and the script exits with an error.

`./restore.sh <archive>` replaces the whole store. Stop the server first.

- The archive is unpacked beside the store and checked before anything is touched.
- The old directories are renamed to `objects.before-restore-<time>` and `metadata.before-restore-<time>`, not deleted. Delete them yourself once you are satisfied.
- `--force` restores an archive that fails the check, for when a damaged backup is all there is.

`go run ./cmd/hatcheck verify` checks the live store.

Not in a backup: `.env`, including `HATCHECK_SIGNING_KEY`. Keep the key somewhere safe and separate. A copy of the backup on another disk or service is also up to you.

## Object writes

Objects in `objects/` are written the same way as whole-file rewrites of the log (`internal/cas/write.go`), by both stash and import.

- The content goes to a `.tmp-*` file in the shard directory, is flushed, and is renamed into place, and the directories are flushed. A crash leaves the object whole or absent.
- The object is on disk before its log entry is appended.
- Stashing content that is already stored rewrites nothing. If the stored file is damaged, stashing the same content again replaces it.
- A crash can leave a `.tmp-*` file behind. It is ignored, and safe to delete when the server is stopped.

## Flushing appends

- Every append is flushed to disk before it is reported as done, except records that a capability was issued.
- If the write or the flush fails, the partial entry is cut off again and the request fails. If it cannot be cut off, the store takes no more entries until the server is restarted, which repairs the log.
- A stash, collection or relation whose entry cannot be recorded is reported as failed. The object stays in `objects/`, and saving again records it.

## Import

- An archive entry under `objects/` is accepted only if it is a regular file named `objects/<2 hex>/<hex>`. Anything else stops the import, so an archive cannot write outside the store.
- The imported log entries are appended in one write and flushed. If that fails they are cut off again. Objects already written stay, and are harmless.

## Hashes as paths

An object's path is built from its hash, so a hash from outside must be exactly 64 lowercase hex characters (`cas.ValidHash`). This is checked by fetch, by the name and collection endpoints, and when export follows references inside stored objects.

## Not protected

- **Records of issued capabilities are not flushed.** A power cut can lose the latest ones. The capabilities still work, but may be missing from listings.
- **Entries have no checksums.** A damaged line that is still valid JSON, from disk rot or a hand edit, loads without complaint.
- **Mid-file corruption needs manual repair.** The server refuses to start and leaves the file as it was. Restore from a backup or repair the line by hand.
- **No file lock has been verified.** The store's mutex covers one process. If the CLI and the server could write the log at the same moment, their appends could interleave.

## Testing

- `internal/metadata/header_test.go` covers headers: creation, upgrade of a header-less log, refusal of newer versions and other formats.
- `internal/metadata/recovery_test.go` covers the sequence crash, boot, append, boot, which is where the original bug hid.
- `internal/share/share_test.go` covers export and import around headers and interrupted writes.
- `internal/share/verify_test.go` covers the checks made by `hatcheck verify`.
