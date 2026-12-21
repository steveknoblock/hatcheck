package main

import (
	"fmt"
	"log"
	"os"
	"strconv"
	"time"

	"golang.org/x/time/rate"

	"github.com/steveknoblock/hatcheck/internal/allowlist"
	"github.com/steveknoblock/hatcheck/internal/appkeys"
)

// Config holds all server configuration loaded from environment variables.
// Path and credential values are required; operational values have defaults
// that can be overridden.
type Config struct {
	// Required — server fails to start if these are missing.
	ObjPath    string // HATCHECK_DATA
	MetaPath   string // HATCHECK_META
	UIPath     string // HATCHECK_UI
	SigningKey []byte // HATCHECK_SIGNING_KEY

	// Required — who may use the server once signed in.
	AllowedUsers allowlist.List // HATCHECK_ALLOWED_USERS

	// Optional — identity and auth.
	BootstrapToken string // HATCHECK_BOOTSTRAP_TOKEN

	// Optional — which applications may identify themselves, as name=key
	// pairs. Used for rate limiting only; a key grants no access.
	AppKeys appkeys.Registry // HATCHECK_APP_KEYS

	// Operational — tunable without changing authorization semantics.
	CapabilityExpiry time.Duration // HATCHECK_CAPABILITY_EXPIRY (default: 8760h)

	// Per-user limits, counted separately for each (app, user) pair.
	RateReadTokens  rate.Limit // HATCHECK_RATE_READ_INTERVAL (default: 20ms)
	RateReadBurst   int        // HATCHECK_RATE_READ_BURST    (default: 200)
	RateWriteTokens rate.Limit // HATCHECK_RATE_WRITE_INTERVAL (default: 100ms)
	RateWriteBurst  int        // HATCHECK_RATE_WRITE_BURST   (default: 50)
	RateAdminTokens rate.Limit // HATCHECK_RATE_ADMIN_INTERVAL (default: 1s)
	RateAdminBurst  int        // HATCHECK_RATE_ADMIN_BURST   (default: 20)
	// Bulk reads are charged one token per entry or object returned.
	RateBulkTokens rate.Limit // HATCHECK_RATE_BULK_INTERVAL (default: 2ms per entry)
	RateBulkBurst  int        // HATCHECK_RATE_BULK_BURST    (default: 2000 entries)

	// Server-wide ceiling shared by every user, app and pool. "0s" turns it off.
	RateCeilingTokens rate.Limit // HATCHECK_RATE_CEILING_INTERVAL (default: 1ms)
	RateCeilingBurst  int        // HATCHECK_RATE_CEILING_BURST    (default: 2000)
}

// LoadConfig reads configuration from environment variables and returns a
// populated Config. It logs all resolved values at startup (excluding secrets)
// so the running configuration is visible in the server log.
func LoadConfig() Config {
	cfg := Config{
		// Paths with defaults.
		ObjPath:  envOr("HATCHECK_DATA", "./objects"),
		MetaPath: envOr("HATCHECK_META", "./metadata"),
		UIPath:   envOr("HATCHECK_UI", "./ui"),

		// Optional.
		BootstrapToken: os.Getenv("HATCHECK_BOOTSTRAP_TOKEN"),

		// Operational defaults.
		CapabilityExpiry: envDuration("HATCHECK_CAPABILITY_EXPIRY", 365*24*time.Hour),

		// Read and write defaults were raised a long way (read from 1/s
		// burst 30, write from 1 per 5s burst 4) because opening one page
		// of a Deep notebook takes over a hundred reads. They are
		// estimates; see NewRateLimiters in ratelimit.go.
		RateReadTokens:  rate.Every(envDuration("HATCHECK_RATE_READ_INTERVAL", 20*time.Millisecond)),
		RateReadBurst:   envInt("HATCHECK_RATE_READ_BURST", 200),
		RateWriteTokens: rate.Every(envDuration("HATCHECK_RATE_WRITE_INTERVAL", 100*time.Millisecond)),
		RateWriteBurst:  envInt("HATCHECK_RATE_WRITE_BURST", 50),
		RateAdminTokens: rate.Every(envDuration("HATCHECK_RATE_ADMIN_INTERVAL", time.Second)),
		RateAdminBurst:  envInt("HATCHECK_RATE_ADMIN_BURST", 20),
		RateBulkTokens:  rate.Every(envDuration("HATCHECK_RATE_BULK_INTERVAL", 2*time.Millisecond)),
		RateBulkBurst:   envInt("HATCHECK_RATE_BULK_BURST", 2000),

		RateCeilingTokens: rate.Every(envDuration("HATCHECK_RATE_CEILING_INTERVAL", time.Millisecond)),
		RateCeilingBurst:  envInt("HATCHECK_RATE_CEILING_BURST", 2000),
	}

	// Required — signing key must be set.
	signingKey := os.Getenv("HATCHECK_SIGNING_KEY")
	if signingKey == "" {
		log.Fatal("HATCHECK_SIGNING_KEY environment variable must be set")
	}
	cfg.SigningKey = []byte(signingKey)

	// Required — the allow list. There is no default, so that a server is
	// never open to anyone who can sign in without that being asked for.
	allowed, err := allowlist.Parse(os.Getenv("HATCHECK_ALLOWED_USERS"))
	if err != nil {
		log.Fatal("HATCHECK_ALLOWED_USERS must list the user IDs allowed to use this server, separated by commas (see SETUP.md)")
	}
	cfg.AllowedUsers = allowed
	if allowed.Open() {
		log.Printf("warning: HATCHECK_ALLOWED_USERS contains *, so anyone who can sign in has access")
	} else {
		log.Printf("config: %d allowed user(s)", allowed.Len())
	}

	// Optional — registered applications. Keys are secrets and are never
	// logged; the error message does not repeat them either.
	apps, err := appkeys.Parse(os.Getenv("HATCHECK_APP_KEYS"))
	if err != nil {
		log.Fatalf("HATCHECK_APP_KEYS is not valid: %v (expected name=key,name=key; see SETUP.md)", err)
	}
	cfg.AppKeys = apps
	log.Printf("config: apps=%v (requests with no app key count as %q)", apps.Names(), appkeys.Direct)

	// Log resolved configuration (secrets omitted).
	log.Printf("config: data=%s meta=%s ui=%s", cfg.ObjPath, cfg.MetaPath, cfg.UIPath)
	log.Printf("config: capability_expiry=%s", cfg.CapabilityExpiry)
	log.Printf("config: rate read_burst=%d write_burst=%d admin_burst=%d ceiling_burst=%d",
		cfg.RateReadBurst, cfg.RateWriteBurst, cfg.RateAdminBurst, cfg.RateCeilingBurst)
	if cfg.BootstrapToken != "" {
		log.Printf("config: bootstrap token set — disable after initial setup")
	}

	return cfg
}

// envOr returns the value of the named environment variable, or the default
// if the variable is unset or empty.
func envOr(key, defaultVal string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return defaultVal
}

// envInt returns the integer value of the named environment variable, or the
// default if the variable is unset, empty, or unparseable.
func envInt(key string, defaultVal int) int {
	v := os.Getenv(key)
	if v == "" {
		return defaultVal
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		log.Printf("warning: %s=%q is not a valid integer, using default %d", key, v, defaultVal)
		return defaultVal
	}
	return n
}

// envDuration returns the duration value of the named environment variable,
// or the default if the variable is unset, empty, or unparseable.
// Values must be in Go duration format, e.g. "8760h", "5s", "30m".
func envDuration(key string, defaultVal time.Duration) time.Duration {
	v := os.Getenv(key)
	if v == "" {
		return defaultVal
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		log.Printf("warning: %s=%q is not a valid duration, using default %s", key, v, defaultVal)
		return defaultVal
	}
	return d
}

// String returns a human-readable description of the Config for debugging.
func (c Config) String() string {
	return fmt.Sprintf(
		"Config{ObjPath:%s MetaPath:%s UIPath:%s CapabilityExpiry:%s "+
			"RateReadBurst:%d RateWriteBurst:%d RateAdminBurst:%d}",
		c.ObjPath, c.MetaPath, c.UIPath, c.CapabilityExpiry,
		c.RateReadBurst, c.RateWriteBurst, c.RateAdminBurst,
	)
}
