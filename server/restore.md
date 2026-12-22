# Restore

`POST /restore` puts a user's own backup back. Any signed-in user may call it; like `/import` and `/stash` it needs no capability. It is for recovering your own data, not for bringing in somebody else's: use `/import` for that, which keeps the data apart (see `origin` in `bulk.md`).

## Rules

| | |
|---|---|
| Whose backup | The backup's header names the account it was made under. It must be the account restoring, or the request is refused with `403` and nothing is written. |
| Owner | Every restored entry is recorded as the restorer's own, with no origin, so it reads as the user's own data. Entries owned by someone else are rejected. Entries from before owners were recorded (no owner) are accepted and become the restorer's. Whatever the file claims about owners and origins is not believed. |
| What is restored | Content only: `stash`, `collection`, `relation`, `name-create`, `name-update`. Capabilities, revocations and roles are rejected. |
| Names | Only under `<your user ID>/`. Others are rejected. |
| Dates | Kept as the backup has them. |
| Adds only | Nothing already in the store is changed or removed. |
| Safe to re-run | An entry is recognised by its operation, exact date and payload (not its owner), so one the log already holds is skipped, whether it came from an earlier restore or is the original. A second run adds nothing. |
| Objects | Stored only if the content hashes to the hash given, at most 8 MiB each. Every entry must refer to an object that is stored or in the backup. |
| Name clashes | If a name now points somewhere other than the backup says: when the backup's document continues the stored one (the `continues` predicates, below), the backup's document takes over; otherwise the stored one stays and the backup's is saved beside it as `<label>-restored-YYYY-MM-DD` (then `-2`, `-3`, … if taken). Both cases are listed in `clashes`. |

## Request

```
POST /restore[?dry_run=1][&continues=<predicate>]...
Content-Type: application/x-ndjson
```

`dry_run=1` reports what would happen and writes nothing. `continues` is repeated for each relation predicate meaning "the From document continues the To document" (Deep passes `deep:supersedes` and `supersedes`). With none given, no document counts as continuing another, so every clash keeps yours and saves a copy.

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
* Restoring into a store that already holds newer toggles of the same relation (archived, then unarchived) can add older toggles after them in the log. A restore is meant for recovering a store that lost data, not for merging two diverged histories.

## Cost

One token from the Write allowance for the request, and one Bulk token per line (see `ratelimit.md`).
