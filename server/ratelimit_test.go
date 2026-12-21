package main

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"golang.org/x/time/rate"
)

// slow refills so slowly that no token comes back during a test.
var slow = rate.Every(time.Hour)

func okHandler(w http.ResponseWriter, r *http.Request, vr VerifiedRequest) {
	w.WriteHeader(http.StatusOK)
}

// call sends one request through rl.Limit and returns the recorded response.
func call(rl *RateLimitMiddleware, app, user string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	rl.Limit(okHandler)(w, httptest.NewRequest(http.MethodGet, "/fetch", nil),
		VerifiedRequest{App: app, Principal: user})
	return w
}

func TestRateLimitBurstThenRefuse(t *testing.T) {
	rl := NewRateLimitMiddleware(slow, 3)
	for i := 0; i < 3; i++ {
		if w := call(rl, "deep", "u1"); w.Code != http.StatusOK {
			t.Fatalf("request %d: status %d, want 200", i+1, w.Code)
		}
	}
	w := call(rl, "deep", "u1")
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("status %d, want 429", w.Code)
	}
	if n, err := strconv.Atoi(w.Header().Get("Retry-After")); err != nil || n < 1 {
		t.Errorf("Retry-After = %q, want a whole number of seconds >= 1", w.Header().Get("Retry-After"))
	}
	if got := w.Header().Get("X-RateLimit-Limit"); got != "3" {
		t.Errorf("X-RateLimit-Limit = %q, want 3", got)
	}
}

func TestRateLimitSeparatesAppsAndUsers(t *testing.T) {
	rl := NewRateLimitMiddleware(slow, 1)
	if call(rl, "deep", "u1").Code != http.StatusOK {
		t.Fatal("first request refused")
	}
	if call(rl, "deep", "u1").Code != http.StatusTooManyRequests {
		t.Fatal("second request by the same user in the same app was allowed")
	}
	// The same user in another app has a bucket of their own.
	if call(rl, "reader", "u1").Code != http.StatusOK {
		t.Error("one app used up another app's allowance")
	}
	// Another user in the same app has a bucket of their own.
	if call(rl, "deep", "u2").Code != http.StatusOK {
		t.Error("one user used up another user's allowance")
	}
}

func TestRateLimitNoAppCountsAsDirect(t *testing.T) {
	rl := NewRateLimitMiddleware(slow, 1)
	if call(rl, "", "u1").Code != http.StatusOK {
		t.Fatal("first request refused")
	}
	if call(rl, "direct", "u1").Code != http.StatusTooManyRequests {
		t.Error("a request with no app and one from \"direct\" should share a bucket")
	}
}

func TestRateLimitKeyCannotCollide(t *testing.T) {
	a := limiterKey(VerifiedRequest{App: "ab", Principal: "c"})
	b := limiterKey(VerifiedRequest{App: "a", Principal: "bc"})
	if a == b {
		t.Errorf("different (app, user) pairs share the key %q", a)
	}
}

func TestRateLimitRequiresIdentity(t *testing.T) {
	rl := NewRateLimitMiddleware(slow, 5)
	if w := call(rl, "deep", ""); w.Code != http.StatusUnauthorized {
		t.Errorf("status %d, want 401", w.Code)
	}
}

func TestRateLimitCeilingAppliesToEveryone(t *testing.T) {
	rl := NewRateLimitMiddleware(slow, 10)
	rl.ceiling = rate.NewLimiter(slow, 2)
	if call(rl, "deep", "u1").Code != http.StatusOK || call(rl, "reader", "u2").Code != http.StatusOK {
		t.Fatal("requests under the ceiling were refused")
	}
	w := call(rl, "other", "u3")
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("status %d, want 429 from the ceiling", w.Code)
	}
	if w.Header().Get("Retry-After") == "" {
		t.Error("ceiling refusal has no Retry-After")
	}
}

// A client over its own limit must be refused without using any of the
// shared ceiling, or one abusive client could lock everyone else out.
func TestRateLimitOverLimitClientDoesNotDrainCeiling(t *testing.T) {
	rl := NewRateLimitMiddleware(slow, 1)
	rl.ceiling = rate.NewLimiter(slow, 3)
	call(rl, "deep", "u1") // uses 1 of the ceiling's 3
	for i := 0; i < 50; i++ {
		if call(rl, "deep", "u1").Code != http.StatusTooManyRequests {
			t.Fatal("u1 was allowed past its own limit")
		}
	}
	// If the 50 refusals had used the ceiling, these would fail.
	if call(rl, "deep", "u2").Code != http.StatusOK || call(rl, "deep", "u3").Code != http.StatusOK {
		t.Error("an over-limit client used up the shared ceiling")
	}
}

func TestPoolsShareOneCeiling(t *testing.T) {
	cfg := Config{
		RateReadTokens: slow, RateReadBurst: 10,
		RateWriteTokens: slow, RateWriteBurst: 10,
		RateAdminTokens: slow, RateAdminBurst: 10,
		RateCeilingTokens: slow, RateCeilingBurst: 2,
	}
	rls := NewRateLimiters(cfg)
	call(rls.Read, "deep", "u1")
	call(rls.Write, "deep", "u1")
	if call(rls.Admin, "deep", "u1").Code != http.StatusTooManyRequests {
		t.Error("the third request across pools should hit the shared ceiling of 2")
	}
}

func TestConfigDefaultsAndAppKeys(t *testing.T) {
	t.Setenv("HATCHECK_SIGNING_KEY", "test-key")
	t.Setenv("HATCHECK_ALLOWED_USERS", "*")
	t.Setenv("HATCHECK_APP_KEYS", "deep=0123456789abcdef")
	// An empty value counts as unset, so limits exported in the shell that
	// runs the tests cannot change what the defaults are.
	for _, pool := range []string{"READ", "WRITE", "ADMIN", "BULK", "CEILING"} {
		t.Setenv("HATCHECK_RATE_"+pool+"_INTERVAL", "")
		t.Setenv("HATCHECK_RATE_"+pool+"_BURST", "")
	}
	cfg := LoadConfig()

	if cfg.RateReadBurst != 200 || cfg.RateWriteBurst != 50 || cfg.RateCeilingBurst != 2000 {
		t.Errorf("burst defaults = %d/%d/%d, want 200/50/2000",
			cfg.RateReadBurst, cfg.RateWriteBurst, cfg.RateCeilingBurst)
	}
	if cfg.RateBulkBurst != 2000 || cfg.RateBulkTokens != rate.Every(2*time.Millisecond) {
		t.Errorf("bulk default = %v/%d, want 2ms/2000", cfg.RateBulkTokens, cfg.RateBulkBurst)
	}
	if want := rate.Every(20 * time.Millisecond); cfg.RateReadTokens != want {
		t.Errorf("read rate = %v, want %v", cfg.RateReadTokens, want)
	}
	if want := rate.Every(100 * time.Millisecond); cfg.RateWriteTokens != want {
		t.Errorf("write rate = %v, want %v", cfg.RateWriteTokens, want)
	}
	if name, ok := cfg.AppKeys.Lookup("0123456789abcdef"); !ok || name != "deep" {
		t.Errorf("app key lookup = %q, %v", name, ok)
	}
}
