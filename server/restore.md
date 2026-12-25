# Restore

`POST /restore` puts a user's own backup back. Any signed-in user may call it; like `/import` and `/stash` it needs no capability. It is for recovering your own data, not for bringing in somebody else's: use `POST /import/backup` for that (see "Importing somebody else's file" below), which keeps the data apart.

## Rules

| | |
|---|---|
| Whose backup | The backup's header names the account it was made under. It must be the account restoring, or the request is refused with `403` and nothing is written. |
| Owner | Every restored entry is recorded as the restorer's own, with no origin, so it reads as the user's own data. Entries owned by someone else are rejected. Entries from before owners were recorded (no owner) are accepted and become the restorer's. Whatever the file claims about owners and origins is not believed. |
| What is restored | Content only: `stash`, `collection`, `relation`, `name-create`, `name-update`. Capabilities, revocations and roles are rejected. |
| Names | Only under `<your user ID>/`. Others are rejected. |
| Dates | Kept as the backup has them. |
| On/off switches | With `toggles`, a backup entry older than one the store already holds for the same switch is skipped (see Request). |
| Adds only | Nothing already in the store is removed, and no name of your own is overwritten (see "Name clashes"). |
| Imported names | A name whose latest change was imported is not yours: restore treats it as not there, and yours takes its place. |
| Safe to re-run | An entry is recognised by its operation, exact date and payload (not its owner), so one the log already holds is skipped, whether it came from an earlier restore or is the original. A second run adds nothing. |
| Objects | Stored only if the content hashes to the hash given, at most 8 MiB each. Every entry must refer to an object that is stored or in the backup. |
| Name clashes | If a name now points somewhere other than the backup says, the `continues` predicates (below) decide. When the backup's document continues the stored one, the backup's takes over. When the stored document continues the backup's, the stored one stays, nothing is saved and it is not listed (the name counts as skipped). Otherwise, including when each continues the other (a document changed back to an earlier text), the stored one stays and the backup's is saved beside it as `<label>-restored-YYYY-MM-DD` (then `-2`, `-3`, … if taken). Replacements and copies are listed in `clashes`. |

## Request

```
POST /restore[?dry_run=1][&continues=<predicate>]...[&toggles=<predicate>]...
Content-Type: application/x-ndjson
```

`dry_run=1` reports what would happen and writes nothing. `continues` is repeated for each relation predicate meaning "the From document continues the To document" (Deep passes `deep:supersedes` and `supersedes`). Imported relations are ignored, here and for `toggles`. With none given, no document counts as continuing another, so every clash keeps yours and saves a copy.

`toggles` is repeated for each relation predicate that works as an on/off switch (Deep passes `deep:archived-in`, `deep:archived` and `archived`). A switch is one post, one predicate and one target with its last `:true` / `:false` removed, so `cooking:true` and `cooking:false` are the same switch for a post, and `ideas:true` is another. The last entry for a switch decides its state, so restore skips a backup entry when the store already holds a newer entry (by the log entry's date) for the same switch, rather than adding it after the newer one and undoing it. Counted under `entries.skipped`. With no `toggles`, switch entries are added like any others.

A whole restore is many requests, because a session lasts only minutes and a backup can hold tens of thousands of objects. Each request holds at most 500 lines and 24 MiB, and starts with the header.

## Backup file format

NDJSON, one object per line:

```json
{"kind":"header","format":"hatcheck-backup","version":1,"user":"<account id>"}
{"kind":"object","hash":"<64 hex>","content":"..."}
{"kind":"entry","entry":{"op":"stash","created":"2019-03-04T05:06:07Z","owner":"<account id>","payload":{...}}}
```

Order inside a request: objects may come first; entries follow in log order; names should come after the stashes and relations they depend on, and all of one name's entries should be in the same request (the entries are grouped by name). Put relations in earlier requests than the names that need them, so that "continues" can be worked out.

## Response

```json
{"dry_run":false,
 "objects":{"added":1,"skipped":0,"rejected":0},
 "entries":{"added":1,"skipped":0,"rejected":0},
 "names":{"added":1,"skipped":0,"rejected":0},
 "clashes":[{"label":"...","yours":"<hash>","backup":"<hash>","outcome":"kept-yours","copy":"...-restored-2026-12-21"}],
 "rejected":[{"line":4,"reason":"name is outside your own area"}]}
```

`rejected` lists up to 50 reasons; the counts are complete. Line numbers count within the request, the header being line 1.

## Limits worth knowing

* A preview can report a clash as "kept yours" that the real run resolves as "backup replaces", because the relations that prove a document continues another may be in a request that has not run yet.
* Restoring over a store that has moved on is safe for names (see "Name clashes") and, when `toggles` is given, for on/off switches such as archiving. A restore is still meant for recovering a store that lost data, not for merging two diverged histories.

## Cost

One token from the Write allowance for the request, and one Bulk token per line (see `ratelimit.md`).

## Importing somebody else's file

```
POST /import/backup?from=<sender name>[&dry_run=1]
```

Brings in a file in the backup format that another account made, kept apart from your own data. Any signed-in user may call it. The request, its limits, its cost and the response are those of `/restore`; `continues` and `toggles` are not used. `from` is what you call the sender: letters, digits, `.`, `_` and `-`, at most 64 characters. Nothing in the file says who the sender is beyond an account ID, so use the same `from` each time you import from the same person.

| | |
|---|---|
| Whose file | Any account's. Entries must be owned by the account in the header, or have no owner. |
| Owner and origin | Every imported entry is recorded as yours, with `origin` set to `from` (see `bulk.md`). |
| What is taken | Content only, as for restore. Never capabilities, revocations or roles. |
| Names | The sender's `<their ID>/...` is filed under `<your ID>/<from>/...`. Names outside their own area are rejected. |
| Your own data | Never changed. A post already stashed here is not stashed again. If you have a name of your own under `<your ID>/<from>/`, the request is refused with `409`; choose another `from`. |
| Tags and sizes | Worked out from the content, not taken from the file. |
| Dates | Kept as the file has them. |
| Safe to re-run | The same file adds nothing the second time. An imported name moves only for a change newer than the one it has, so an older file takes nothing back. |
| Restore afterwards | An imported copy of one of your own entries does not stop `/restore` putting yours back. |
