package server

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/samanx10/conduit/gateway/internal/auth"
	"github.com/samanx10/conduit/gateway/internal/ratelimit"
	"github.com/samanx10/conduit/gateway/internal/store"
)

// Signing the CLI in from a browser (Phase 11, C3), after RFC 8628:
//
//	POST /v1/cli/logins                 public: start; returns both codes
//	POST /v1/cli/token                  public: collect the key, once
//	GET  /v1/cli/logins/{code}          admin: what is asking
//	POST /v1/cli/logins/{code}/approve  admin, a person
//	POST /v1/cli/logins/{code}/deny     admin, a person

const (
	cliLoginTTL   = 10 * time.Minute
	cliKeyTTL     = 15 * time.Minute
	cliPollEvery  = 3 // seconds, told to the CLI
	cliBodyLimit  = 1 << 10
	cliNameLength = 64
	// userCodeAlphabet has no vowels, so no words, and nothing easy to misread.
	userCodeAlphabet = "BCDFGHJKLMNPQRSTVWXZ"
)

var cliLoginLimit = ratelimit.Limit{PerMinute: 10, Burst: 5}

func (s *Server) registerCLI(rt *router) {
	rt.public("POST /v1/cli/logins", s.startCLILogin)
	rt.public("POST /v1/cli/token", s.claimCLILogin)
	rt.handle("GET /v1/cli/logins/{code}", auth.RoleAdmin, s.withTenant(s.getCLILogin))
	rt.handle("POST /v1/cli/logins/{code}/approve", auth.RoleAdmin, s.withTenant(s.decideCLILogin(true)))
	rt.handle("POST /v1/cli/logins/{code}/deny", auth.RoleAdmin, s.withTenant(s.decideCLILogin(false)))
}

func hashDeviceCode(code string) string {
	sum := sha256.Sum256([]byte(code))
	return hex.EncodeToString(sum[:])
}

func newUserCode() (string, error) {
	code := make([]byte, 0, 9)
	for i := range 8 {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(userCodeAlphabet))))
		if err != nil {
			return "", err
		}
		if i == 4 {
			code = append(code, '-')
		}
		code = append(code, userCodeAlphabet[n.Int64()])
	}
	return string(code), nil
}

// cleanClientName keeps what a machine calls itself printable and short.
func cleanClientName(name string) string {
	name = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return -1
	}, name))
	if runes := []rune(name); len(runes) > cliNameLength {
		name = string(runes[:cliNameLength])
	}
	if name == "" {
		return "an unnamed machine"
	}
	return name
}

func (s *Server) startCLILogin(w http.ResponseWriter, r *http.Request) {
	if s.gov == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("Sign-in is not available on this gateway"))
		return
	}
	if s.gov.TokenLimiter != nil {
		ok, err := s.gov.TokenLimiter.Allow(r.Context(), "cli:login:"+clientIP(r, s.gov.TrustProxy), cliLoginLimit)
		if err != nil {
			s.log.Error("cli login rate limiter", "error", err)
		} else if !ok.Allowed {
			w.Header().Set("Retry-After", "60")
			writeJSON(w, http.StatusTooManyRequests, errorBody("Too many sign-ins from this address. Try again in a minute."))
			return
		}
	}
	var body struct {
		ClientName string `json:"client_name"`
	}
	if !decodeBody(w, r, cliBodyLimit, &body) {
		return
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		s.internalError(w, "device code", err, auth.Principal{})
		return
	}
	device := base64.RawURLEncoding.EncodeToString(secret)
	var code string
	err := store.ErrConflict
	for range 3 {
		if !errors.Is(err, store.ErrConflict) {
			break
		}
		if code, err = newUserCode(); err == nil {
			err = s.store.CreateCLILogin(r.Context(), hashDeviceCode(device), code, cleanClientName(body.ClientName), cliLoginTTL)
		}
	}
	if err != nil {
		s.internalError(w, "start cli login", err, auth.Principal{})
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"device_code": device, "user_code": code,
		"verification_url": s.gov.Agents.WebURL + "/app/cli?code=" + url.QueryEscape(code),
		"interval":         cliPollEvery, "expires_in": int(cliLoginTTL.Seconds()),
	})
}

func (s *Server) claimCLILogin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		DeviceCode string `json:"device_code"`
	}
	if !decodeBody(w, r, cliBodyLimit, &body) {
		return
	}
	var token string
	key, tenant, err := s.store.ClaimCLILogin(r.Context(), hashDeviceCode(body.DeviceCode), cliKeyTTL,
		func() (string, string, string, error) {
			id, err := auth.NewAPIKeyID()
			if err != nil {
				return "", "", "", err
			}
			t, secret, last4, err := auth.NewAPIKey(id)
			if err != nil {
				return "", "", "", err
			}
			token = t
			return id, auth.HashAPIKeySecret(secret), last4, nil
		})
	refuse := func(code, detail string) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"code": code, "detail": detail})
	}
	switch {
	case errors.Is(err, store.ErrLoginPending):
		refuse("authorization_pending", "Waiting for someone to approve this sign-in.")
	case errors.Is(err, store.ErrLoginSlow):
		refuse("slow_down", "Poll less often.")
	case errors.Is(err, store.ErrLoginDenied):
		refuse("access_denied", "The sign-in was refused.")
	case errors.Is(err, store.ErrLoginGone):
		refuse("expired_token", "This sign-in expired. Start again.")
	case errors.Is(err, store.ErrConflict):
		refuse("key_limit", "This workspace has as many API keys as it may. Revoke one in Settings.")
	case err != nil:
		s.internalError(w, "claim cli login", err, auth.Principal{})
	default:
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"api_key": token, "expires_at": key.ExpiresAt, "workspace": tenant})
	}
}

func userCodeOf(r *http.Request) string { return strings.ToUpper(r.PathValue("code")) }

func (s *Server) getCLILogin(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	login, err := s.store.PendingCLILogin(r.Context(), userCodeOf(r))
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeJSON(w, http.StatusNotFound, errorBody("No sign-in is waiting under this code. It may have expired."))
	case err != nil:
		s.internalError(w, "read cli login", err, p)
	default:
		writeJSON(w, http.StatusOK, login)
	}
}

func (s *Server) decideCLILogin(approve bool) HumanHandler {
	return func(w http.ResponseWriter, r *http.Request, p auth.Principal) {
		// A key can't hand out another key.
		if p.Kind == auth.KindAPIKey {
			writeJSON(w, http.StatusForbidden, errorBody("Only a person can approve a sign-in."))
			return
		}
		err := s.store.DecideCLILogin(r.Context(), p.Tenant, userCodeOf(r), approve, actorOf(p))
		switch {
		case errors.Is(err, store.ErrNotFound):
			writeJSON(w, http.StatusNotFound, errorBody("No sign-in is waiting under this code. It may have expired."))
		case err != nil:
			s.internalError(w, "decide cli login", err, p)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}
}
