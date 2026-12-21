package main

import (
	"fmt"
	"math"
	"net/http"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/steveknoblock/hatcheck/internal/appkeys"
)

// RateLimitMiddleware holds a map of token bucket limiters, one for each
// (app, user) pair, plus an optional server-wide ceiling shared by every
// pool. A request is counted against its user's bucket inside its app, so
// one busy user or one busy app cannot use up another's allowance.
//
// The app comes from the app key the request carried (see internal/appkeys),
// or "direct" when it carried none. The user is vr.Principal, which
// RequireAuth sets after validating the session JWT.
type RateLimitMiddleware struct {
	mu       sync.Mutex
	limiters map[string]*rate.Limiter
	tokens   rate.Limit // steady-state rate in requests per second
	burst    int        // maximum burst size
	ceiling  *rate.Limiter
}

// NewRateLimitMiddleware creates a RateLimitMiddleware with the given
// steady-state rate and burst size and no server-wide ceiling.
func NewRateLimitMiddleware(tokens rate.Limit, burst int) *RateLimitMiddleware {
	return &RateLimitMiddleware{
		limiters: make(map[string]*rate.Limiter),
		tokens:   tokens,
		burst:    burst,
	}
}

// limiterKey names the bucket a request counts against. A request that
// never went through an app key check has no app and counts as direct.
func limiterKey(vr VerifiedRequest) string {
	app := vr.App
	if app == "" {
		app = appkeys.Direct
	}
	// NUL cannot appear in an app name or a user ID, so two different
	// (app, user) pairs can never produce the same key.
	return app + "\x00" + vr.Principal
}

// limiterFor returns the rate.Limiter for the given key, creating one if it
// does not already exist.
func (rl *RateLimitMiddleware) limiterFor(key string) *rate.Limiter {
	rl.mu.Lock()
	defer rl.mu.Unlock()

	l, ok := rl.limiters[key]
	if !ok {
		l = rate.NewLimiter(rl.tokens, rl.burst)
		rl.limiters[key] = l
	}
	return l
}

// retryAfterSeconds turns a wait into a whole number of seconds for the
// Retry-After header: at least 1, and a sane cap when the wait is unbounded.
func retryAfterSeconds(d time.Duration) int {
	if d <= 0 {
		return 1
	}
	if d > time.Hour {
		return 3600
	}
	return int(math.Ceil(d.Seconds()))
}

// checkLimit performs the rate limit check and sets response headers.
// Returns true if the request is allowed, false if it was rejected.
// On rejection the 429 response is written before returning false.
//
// The user's bucket is checked first, then the server-wide ceiling. Checking
// the user first means a client that is already over its own limit is turned
// away without touching the ceiling, so one abusive client cannot use up the
// shared allowance and lock everyone else out; it can only take what its own
// limit allows. The cost is that a request refused by the ceiling has already
// used one of its user's tokens (the rate package cannot give back a token
// that was granted immediately). That only happens while the server is
// saturated, and the Retry-After header tells the client to wait.
func (rl *RateLimitMiddleware) checkLimit(w http.ResponseWriter, vr VerifiedRequest) bool {
	return rl.chargeN(w, vr, 1)
}

// chargeN is checkLimit for a request that costs n tokens instead of one,
// such as a bulk read that returns many entries. Everything else about it is
// the same: the user's bucket first, then the ceiling, and a 429 written
// before it returns false. A cost larger than the bucket could ever hold
// is cut down to the burst size, or it could never be allowed.
func (rl *RateLimitMiddleware) chargeN(w http.ResponseWriter, vr VerifiedRequest, n int) bool {
	if vr.Principal == "" {
		http.Error(w, "missing user identity", http.StatusUnauthorized)
		return false
	}
	if n < 1 {
		n = 1
	}
	userN := min(n, rl.burst)

	limiter := rl.limiterFor(limiterKey(vr))
	reservation := limiter.ReserveN(time.Now(), userN)

	// Always set the limit and remaining headers.
	w.Header().Set("X-RateLimit-Limit", fmt.Sprintf("%d", rl.burst))
	remaining := int(math.Max(0, limiter.Tokens()))
	w.Header().Set("X-RateLimit-Remaining", fmt.Sprintf("%d", remaining))

	if !reservation.OK() || reservation.Delay() > 0 {
		delay := reservation.Delay()
		reservation.Cancel()
		w.Header().Set("Retry-After", fmt.Sprintf("%d", retryAfterSeconds(delay)))
		http.Error(w, "too many requests", http.StatusTooManyRequests)
		return false
	}

	if rl.ceiling != nil {
		shared := rl.ceiling.ReserveN(time.Now(), min(n, rl.ceiling.Burst()))
		if !shared.OK() || shared.Delay() > 0 {
			delay := shared.Delay()
			shared.Cancel()
			w.Header().Set("Retry-After", fmt.Sprintf("%d", retryAfterSeconds(delay)))
			http.Error(w, "server busy, try again shortly", http.StatusTooManyRequests)
			return false
		}
	}

	return true
}

// Limit wraps a handler with rate limiting keyed on vr.App and vr.Principal.
// It sits between RequireAuth and Protect in the chain, using the
// same func(w, req, vr VerifiedRequest) signature throughout.
//
// Sets the following headers on every response:
//
//	X-RateLimit-Limit     — configured burst size
//	X-RateLimit-Remaining — tokens available after this request
//	Retry-After           — seconds until next token available (429 only)
func (rl *RateLimitMiddleware) Limit(
	next func(http.ResponseWriter, *http.Request, VerifiedRequest),
) func(http.ResponseWriter, *http.Request, VerifiedRequest) {
	return func(w http.ResponseWriter, req *http.Request, vr VerifiedRequest) {
		if rl.checkLimit(w, vr) {
			next(w, req, vr)
		}
	}
}

// RateLimiters holds four pools matching the cost profile of the API routes.
type RateLimiters struct {
	Read  *RateLimitMiddleware // /fetch, /list, /query, /namespaces, /names, /relations, /tags, /object-meta
	Write *RateLimitMiddleware // /stash, /collection, /relation, /name
	Admin *RateLimitMiddleware // /export, /import, /capability, /capability/revoke
	// Bulk is charged by size, not by request: one token per log entry or
	// object a bulk read asks for (see bulk.go). It has its own allowance so
	// a backup cannot use up a user's interactive reads, and it shares the
	// ceiling so a backup cannot starve other users either.
	Bulk *RateLimitMiddleware // /bulk/log, /bulk/objects
}

// NewRateLimiters constructs all four pools from Config, which resolves
// each pool's steady-state rate and burst from its HATCHECK_RATE_* env var
// (see config.go), falling back to the defaults documented there. All three
// pools share one server-wide ceiling (HATCHECK_RATE_CEILING_*), a high
// backstop so that many users together cannot overwhelm the server even
// though each is within their own limit. Call once from main().
//
// Opening a notebook in Deep costs about two reads for every post on the
// page, and the Map tab fires a burst of reads per click, so the per-user
// Read limit has to be generous. The defaults are estimates, not
// measurements; adjust them with the env vars once real use shows more.
func NewRateLimiters(cfg Config) *RateLimiters {
	ceiling := rate.NewLimiter(cfg.RateCeilingTokens, cfg.RateCeilingBurst)
	pool := func(tokens rate.Limit, burst int) *RateLimitMiddleware {
		rl := NewRateLimitMiddleware(tokens, burst)
		rl.ceiling = ceiling
		return rl
	}
	return &RateLimiters{
		Read:  pool(cfg.RateReadTokens, cfg.RateReadBurst),
		Write: pool(cfg.RateWriteTokens, cfg.RateWriteBurst),
		Admin: pool(cfg.RateAdminTokens, cfg.RateAdminBurst),
		Bulk:  pool(cfg.RateBulkTokens, cfg.RateBulkBurst),
	}
}
