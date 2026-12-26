# ratelimit.go

## Overview

`ratelimit.go` implements rate limiting, counted per application and user, for the Hatcheck server using a token bucket algorithm. It follows the same struct-with-methods middleware pattern as `AuthMiddleware` and `CapabilityMiddleware`, using the same `func(w, req, vr VerifiedRequest)` signature throughout the chain.

The underlying token bucket implementation is provided by `golang.org/x/time/rate`, an official Go extended library. Each bucket is keyed on `vr.App` and `vr.Principal`: the application the request came from (from its `X-App-Key`, or `direct` when it sent none; see `internal/appkeys`) and the authenticated Stytch user ID. Both are set by `RequireAuth`, so limits are enforced per user inside each application rather than per IP, and one busy user or application cannot use up another's allowance. An app key grants no access; it only chooses the bucket.

A server-wide ceiling, shared by all three pools, sits behind the per-user buckets as a backstop.

---

## Types

### `RateLimitMiddleware`

```go
type RateLimitMiddleware struct {
    mu       sync.Mutex
    limiters map[string]*rate.Limiter
    tokens   rate.Limit
    burst    int
}
```

Holds a map of token bucket limiters, one per (app, user) pair, and the configuration that applies to all limiters in this pool:

- **`mu`** — mutex protecting concurrent access to the `limiters` map.
- **`limiters`** — map from `app + NUL + user ID` to `rate.Limiter`. Entries are created lazily on first request.
- **`tokens`** — the steady-state refill rate expressed as a `rate.Limit` (requests per second). Set using `rate.Every(duration)` to express rates slower than one per second.
- **`ceiling`** — the optional server-wide `rate.Limiter` shared by every pool (nil means none).
- **`burst`** — the maximum number of tokens the bucket can hold. A user can make up to `burst` requests instantly before the steady-state rate kicks in.

---

### `RateLimiters`

```go
type RateLimiters struct {
    Read  *RateLimitMiddleware
    Write *RateLimitMiddleware
    Admin *RateLimitMiddleware
}
```

Groups three pools matching the cost profile of the API routes. Constructed once in `main()` via `NewRateLimiters(cfg)`, where `cfg` is the `Config` loaded by `LoadConfig()` (see `config.go`), and passed to `registerRoutes()`.

| Pool    | Routes                                                             |
|---------|--------------------------------------------------------------------|
| `Read`  | `/fetch`, `/list`, `/query`, `/namespaces`, `/names`, `/relations`, `/tags`, `/object-meta` |
| `Write` | `/stash`, `/collection`, `/relation`, `/name`                      |
| `Admin` | `/capability`, `/capability/revoke`                                |

---

## Functions

### `NewRateLimitMiddleware`

```go
func NewRateLimitMiddleware(tokens rate.Limit, burst int) *RateLimitMiddleware
```

Constructs a single pool with the given steady-state rate and burst size.

### `NewRateLimiters`

```go
func NewRateLimiters(cfg Config) *RateLimiters
```

Constructs all four pools from `cfg`, which resolves each pool's rate and burst from its `HATCHECK_RATE_*` environment variable (see `config.go`), falling back to these defaults if unset:

| Pool    | Env vars                                              | Default sustained rate | Default burst |
|---------|--------------------------------------------------------|-------------------------|----------------|
| `Read`  | `HATCHECK_RATE_READ_INTERVAL` / `HATCHECK_RATE_READ_BURST`   | 1 request/20ms          | 200            |
| `Write` | `HATCHECK_RATE_WRITE_INTERVAL` / `HATCHECK_RATE_WRITE_BURST` | 1 request/100ms         | 50             |
| `Admin` | `HATCHECK_RATE_ADMIN_INTERVAL` / `HATCHECK_RATE_ADMIN_BURST` | 1 request/second        | 20             |
| `Bulk`  | `HATCHECK_RATE_BULK_INTERVAL` / `HATCHECK_RATE_BULK_BURST`   | 1 entry/2ms             | 2000           |
| ceiling | `HATCHECK_RATE_CEILING_INTERVAL` / `HATCHECK_RATE_CEILING_BURST` | 1 request/ms        | 2000           |

The Read and Write defaults are estimates, not measurements. Opening one page of 50 posts in Deep takes a little over 100 reads (content and metadata for each post, plus a few lookups), and the Map tab fires a burst of reads on every click, so the earlier defaults (Read 1/s burst 30, Write 1 per 5s burst 4) refused most of a page. Tune them with the env vars above.

`/restore` (see `restore.md`) is charged the same way: one Write token for the request and one Bulk token for every line in it.

### Server-wide ceiling

All four pools share one ceiling.

### Bulk reads are charged by size

`/bulk/log` and `/bulk/objects` (see `bulk.md`) return many things in one request, so counting them as one request would let a single call do the work of hundreds. They pay twice: one token from the Read pool for the request itself, and one Bulk token for every log entry or object asked for, taken up front from the same (application, user) bucket scheme and also from the ceiling. An admin's bulk read costs double, so a backup runs slower than, and yields to, interactive use. A charge larger than the bucket's burst is cut to the burst. At the defaults a user can take 2000 entries at once and 500 more each second. The per-user check runs first: a client over its own limit is refused without touching the ceiling, so an abusive client cannot drain the shared allowance and lock everyone else out. Only a request that passes its own bucket is counted against the ceiling. A request the ceiling refuses has already used one of its user's tokens (the rate package cannot give back a token granted immediately); this only happens while the server is saturated.

---

## Methods

### `limiterFor` (private)

```go
func (rl *RateLimitMiddleware) limiterFor(key string) *rate.Limiter
```

Returns the `rate.Limiter` for the given key (see `limiterKey`), creating one if it does not already exist. Protected by `sync.Mutex` for safe concurrent access.

---

### `checkLimit` (private)

```go
func (rl *RateLimitMiddleware) checkLimit(w http.ResponseWriter, vr VerifiedRequest) bool
```

Performs the rate limit check and writes response headers. Called by `Limit` on every request. Returns `true` if the request is allowed, `false` if rejected — in which case the `429` response has already been written.

Uses `limiter.Reserve()` rather than `limiter.Allow()` in order to obtain the delay duration needed for the `Retry-After` header. If the reservation cannot be fulfilled immediately, it is cancelled so the token is returned to the bucket.

Sets the following headers on every response:

| Header                  | Value                                          |
|-------------------------|------------------------------------------------|
| `X-RateLimit-Limit`     | Configured burst size                          |
| `X-RateLimit-Remaining` | Tokens available after this request (floor 0)  |
| `Retry-After`           | Seconds until next token available (429 only)  |

---

### `Limit`

```go
func (rl *RateLimitMiddleware) Limit(
    next func(http.ResponseWriter, *http.Request, VerifiedRequest),
) func(http.ResponseWriter, *http.Request, VerifiedRequest)
```

Wraps an inner handler with rate limiting. Calls `checkLimit` and only calls through to `next` if the request is allowed. Uses the same `func(w, req, vr VerifiedRequest)` signature as the rest of the middleware chain, so no type bridging is needed.

---

## Middleware chain position

`Limit` sits between `RequireAuth` and `Protect` in the chain:

```
Adapt → RequireAuth → Limit → Protect → handler
```

`RequireAuth` must run first to populate `vr.Principal` and `vr.App`, which `Limit` uses to choose the bucket. `Protect` runs after so that rate limit tokens are not consumed by requests that would be rejected for capability reasons anyway.

---

## Token bucket behaviour

The token bucket refills at the configured steady-state rate up to the burst ceiling. A user who has been idle accumulates tokens up to `burst`, allowing a short burst of requests before the steady-state rate applies. Tokens are never accumulated beyond `burst` regardless of idle time.

```
Burst of 10, refill 1/second:

Tokens:  10  9  8  7  6  5  4  3  2  1  0  [429]  1  2  ...
Request:  ✓  ✓  ✓  ✓  ✓  ✓  ✓  ✓  ✓  ✓  ✓   ✗    ✓  ✓
```
