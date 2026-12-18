package main

import (
	"log"
	"net/http"
	"strings"

	"github.com/steveknoblock/hatcheck/internal/allowlist"
	"github.com/steveknoblock/hatcheck/internal/appkeys"
	"github.com/steveknoblock/hatcheck/internal/auth"
)

// AuthMiddleware wraps handlers with JWT validation.
// It extracts the Bearer token from the Authorization header, validates it
// against Stytch, builds a VerifiedRequest from the identity, and passes
// it to the next handler in the chain.
//
// The middleware tries local JWT validation first (no network call) and
// falls back to remote validation if local validation fails.
type AuthMiddleware struct {
	Client *auth.Client
	// Allowed is who may use the server. The zero value allows nobody.
	Allowed allowlist.List
	// Apps maps app keys to application names. The zero value has no
	// applications: requests without a key are "direct" and any key is
	// refused.
	Apps appkeys.Registry
}

// RequireAuth validates the session JWT and builds a VerifiedRequest from
// the verified identity. It is the single point where VerifiedRequest is
// constructed — all subsequent middleware and handlers receive it by value.
func (am *AuthMiddleware) RequireAuth(
	next func(w http.ResponseWriter, req *http.Request, vr VerifiedRequest),
) func(w http.ResponseWriter, req *http.Request, vr VerifiedRequest) {
	return func(w http.ResponseWriter, req *http.Request, vr VerifiedRequest) {
		authHeader := req.Header.Get("Authorization")
		if authHeader == "" {
			http.Error(w, "missing Authorization header", http.StatusUnauthorized)
			return
		}

		if !strings.HasPrefix(authHeader, "Bearer ") {
			http.Error(w, "Authorization header must use Bearer scheme", http.StatusUnauthorized)
			return
		}

		sessionJWT := strings.TrimPrefix(authHeader, "Bearer ")
		if sessionJWT == "" {
			http.Error(w, "missing session JWT", http.StatusUnauthorized)
			return
		}

		// Which application is calling. This grants nothing; it only decides
		// whose share of the rate limits the request counts against. A key
		// that is present but unknown is refused rather than treated as
		// direct, so a mistyped key is noticed instead of quietly sharing
		// the direct allowance.
		app, ok := am.Apps.Lookup(req.Header.Get(appkeys.Header))
		if !ok {
			log.Printf("refused request with an unknown app key")
			http.Error(w, "unknown app key", http.StatusUnauthorized)
			return
		}

		identity, err := am.Client.ValidateSessionJWT(req.Context(), sessionJWT)
		if err != nil {
			http.Error(w, "invalid or expired session", http.StatusUnauthorized)
			return
		}

		// A valid session is not enough: the user must be on the list.
		if !am.Allowed.Allows(identity.UserID) {
			log.Printf("refused user not on the allow list: %s", identity.UserID)
			http.Error(w, "this user is not allowed to use this server", http.StatusForbidden)
			return
		}

		// Build the VerifiedRequest from the validated identity.
		// Capability fields are left zero — Protect fills them in if present.
		vr = VerifiedRequest{
			Principal: identity.UserID,
			Email:     identity.Email,
			App:       app,
		}

		next(w, req, vr)
	}
}

// Adapt converts a func(w, req, vr VerifiedRequest) to http.HandlerFunc
// for use with http.HandleFunc. It is the only place in the server where
// this conversion happens — all middleware and handlers use the inner
// signature throughout the chain.
func Adapt(inner func(http.ResponseWriter, *http.Request, VerifiedRequest)) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		inner(w, req, VerifiedRequest{})
	}
}
