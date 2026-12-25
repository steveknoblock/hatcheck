# Bulk reads

Two routes let a program copy what Hatcheck holds without one request per object. They are for backup and restore, export, and an application loading a page of posts in one go.

Both need only a read capability, like every other read. They are limited by size, not by request count (see `ratelimit.md`).

## `GET /bulk/log?after=N&limit=M`

Streams the metadata log as NDJSON, one entry per line, in log order. `after` is the position to start at (default 0; the first entry is position 0 and the log header is not counted). `limit` is how many entries to scan (default and maximum 500).

Each line:

```json
{"pos":12,"op":"name-create","created":"2026-12-16T09:30:00Z","owner":"user-test-...","origin":"alice-notes","payload":{...}}
```

`origin` is present only on entries that came in through an import or share, and names the source (letters, digits, `.`, `_` and `-` only). Entries made here have none. See "Origin" below.

Response headers:

| Header | Meaning |
|---|---|
| `X-Hatcheck-Next` | position to pass as `after` to continue |
| `X-Hatcheck-Total` | entries in the log now |

Keep asking from `X-Hatcheck-Next` until it equals `X-Hatcheck-Total`. Entries added meanwhile are picked up on the next round. An `after` past the end of the log is a `400` ("start again from 0"): it means the log was replaced by an older one, and positions from before no longer mean anything.

### Who sees what

| Reader | Entries |
|---|---|
| Ordinary user (read capability) | content only: `stash`, `collection`, `relation`, `name-create`, `name-update` |
| Admin (admin capability) | everything, including `capability`, `capability-revoke` and the `role-*` entries |

The rest of the log is access control. A `capability` entry holds a signed token that stays valid until it expires, and role entries show who the admins are, so neither is ever sent to anyone but an admin. Hidden entries are skipped but still counted, so `X-Hatcheck-Next` means the same thing to everyone, and a page may hold fewer lines than `limit`, or none. Keep following `X-Hatcheck-Next`, not the number of lines.

The bootstrap token does not make a request an admin one here: it works only on admin routes. Use an admin capability for a full backup.

## Origin

Every log entry may carry an `origin`. An import or share stamps each entry it adds with the cleaned name of its archive's source, and discards any origin the archive itself claimed. Everything made here, and everything written before the field existed, has no origin and counts as the user's own. This lets an application keep imported data apart from a user's own: Deep shows only origin-less entries in a user's own streams and notebooks.

For content (a hash), the answer is `""` if any stash entry for it was made here, even if the same content was also imported, and otherwise the origin of the first stash entry. Importing something you already had does not move it out of your own data. `/bulk/objects` and `/object-meta` return it as `origin`.

The same separation is visible elsewhere:

* `GET /query?...&own=1` leaves out hashes whose content has an origin.
* `GET /relations` gives each relation its `origin`. An application should not let an imported relation decide anything about the user's own data.
* `GET /names` gives each name the `origin` of its latest change. An import made by a signed-in user never changes a name made here.

## `POST /bulk/objects`

Body: `{"hashes":["<64 hex>", ...]}`, at most 100 hashes, 64 KiB of body.

Returns NDJSON, one line per hash in the order asked:

```json
{"hash":"...","found":true,"content":"...","created":"...","kind":"stash","origin":"alice-notes","tags":["a","b"]}
{"hash":"...","found":false,"tags":[],"error":"content not found"}
{"hash":"...","found":false,"tags":[],"deferred":true}
```

* The same rule as `/fetch` applies to each hash: a capability for one hash covers only that hash. A hash that is missing or not allowed gets a line saying so; it does not fail the request.
* A response carries at most 4 MiB of content. Hashes that would pass it come back `"deferred":true` with no content; ask for them again. The first object is always returned, however large.
* A malformed hash anywhere in the list is a `400` for the whole request.

## Cost

One Read token for the request, plus one Bulk token per log entry scanned (the `limit`, not the number visible) or hash asked for. Admins pay double. Over the limit: `429` with `Retry-After`.
