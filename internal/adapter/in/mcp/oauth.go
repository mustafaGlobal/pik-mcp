package mcp

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	oauth2 "github.com/go-oauth2/oauth2/v4"
	oauth2errors "github.com/go-oauth2/oauth2/v4/errors"
	"github.com/go-oauth2/oauth2/v4/manage"
	"github.com/go-oauth2/oauth2/v4/models"
	oauthserver "github.com/go-oauth2/oauth2/v4/server"
	"github.com/go-oauth2/oauth2/v4/store"
	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"golang.org/x/sync/singleflight"

	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
	"github.com/mustafaGlobal/pik-mcp/internal/core/service"
)

const (
	oauthAccessTokenExp  = 24 * time.Hour
	oauthRefreshTokenExp = 30 * 24 * time.Hour
	oauthCodeExp         = 10 * time.Minute

	// maxRegisteredClients caps dynamic client registrations so an
	// unauthenticated caller cannot grow clients.json without bound.
	maxRegisteredClients = 256
	maxRedirectURIs      = 16
)

// oauthServer is an embedded OAuth 2.0 authorization server (authorization
// code + PKCE, public clients via dynamic registration) fronting the MCP
// endpoint. Every user signs in with their own PIK account on the consent
// page, their OAuth grant is bound to their PIK user ID, and all MCP
// requests strictly require that user's PIK session (no anonymous fallback).
type oauthServer struct {
	srv           *oauthserver.Server
	issuer        string
	gateToken     string
	bearerToken   string
	clients       *fileClientStore
	enableWrites  bool
	exchanger     port.PikCredentialExchanger
	tokenVerifier port.PikTokenVerifier
	users         *userAuthStore
	renewSF       singleflight.Group
}

type oauthOptions struct {
	EnableWrites  bool
	Exchanger     port.PikCredentialExchanger
	TokenVerifier port.PikTokenVerifier
	CredentialKey string
}

func newOAuthServerWithConfig(issuer, gateToken, dataDir string, opts oauthOptions) (*oauthServer, error) {
	if opts.Exchanger == nil {
		return nil, errors.New("OAuth requires a PIK credential exchanger")
	}
	mgr := manage.NewDefaultManager()
	mgr.SetAuthorizeCodeExp(oauthCodeExp)
	mgr.SetAuthorizeCodeTokenCfg(&manage.Config{
		AccessTokenExp:    oauthAccessTokenExp,
		RefreshTokenExp:   oauthRefreshTokenExp,
		IsGenerateRefresh: true,
	})

	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, err
	}
	ts, err := store.NewFileTokenStore(filepath.Join(dataDir, "tokens.json"))
	if err != nil {
		return nil, fmt.Errorf("token store: %w", err)
	}
	mgr.MustTokenStorage(ts, err)

	clients, err := newFileClientStore(filepath.Join(dataDir, "clients.json"))
	if err != nil {
		return nil, fmt.Errorf("client store: %w", err)
	}
	mgr.MapClientStorage(clients)
	// The library's default validator only checks that the redirect host ends
	// with the host of the client's first registered URI (so "evilexample.com"
	// passes for "example.com" and any path is accepted). Redirect URIs are
	// instead matched exactly against the registered list in authorize(); the
	// token endpoint is protected because each code is bound to the redirect
	// URI it was issued for.
	mgr.SetValidateURIHandler(func(string, string) error { return nil })

	srv := oauthserver.NewServer(oauthserver.NewConfig(), mgr)
	// Public clients authenticate either with HTTP Basic (empty secret) or by
	// sending client_id in the token request body; accept both.
	srv.ClientInfoHandler = func(r *http.Request) (string, string, error) {
		if id, secret, ok := r.BasicAuth(); ok {
			return id, secret, nil
		}
		id := r.FormValue("client_id")
		if id == "" {
			return "", "", oauth2errors.ErrInvalidClient
		}
		return id, r.FormValue("client_secret"), nil
	}
	srv.Config.AllowedResponseTypes = []oauth2.ResponseType{oauth2.Code}
	srv.Config.AllowedGrantTypes = []oauth2.GrantType{oauth2.AuthorizationCode, oauth2.Refreshing}
	srv.Config.AllowedCodeChallengeMethods = []oauth2.CodeChallengeMethod{
		oauth2.CodeChallengeS256, oauth2.CodeChallengePlain,
	}
	srv.Config.ForcePKCE = true

	tokenVerifier := opts.TokenVerifier
	if tokenVerifier == nil {
		if tv, ok := opts.Exchanger.(port.PikTokenVerifier); ok {
			tokenVerifier = tv
		}
	}

	credKey, err := loadOrGenerateCredentialKey(dataDir, opts.CredentialKey)
	if err != nil {
		return nil, fmt.Errorf("credential key: %w", err)
	}

	o := &oauthServer{
		srv:           srv,
		issuer:        strings.TrimSuffix(issuer, "/"),
		gateToken:     gateToken,
		clients:       clients,
		enableWrites:  opts.EnableWrites,
		exchanger:     opts.Exchanger,
		tokenVerifier: tokenVerifier,
		users:         newUserAuthStoreWithKey(dataDir, credKey),
	}
	srv.SetUserAuthorizationHandler(func(w http.ResponseWriter, r *http.Request) (string, error) {
		return o.consent(w, r)
	})
	srv.SetAuthorizeScopeHandler(func(_ http.ResponseWriter, r *http.Request) (string, error) {
		return normalizeGrantedScope(r.FormValue("granted_scope"), r.FormValue("scope"))
	})
	srv.SetRefreshingScopeHandler(func(tgr *oauth2.TokenGenerateRequest, oldScope string) (bool, error) {
		if strings.TrimSpace(tgr.Scope) == "" {
			return true, nil
		}
		return isScopeSubset(tgr.Scope, oldScope), nil
	})
	return o, nil
}

// Handler returns the full HTTP routing: the MCP endpoint protected by OAuth
// bearer-token validation, plus the OAuth endpoints (discovery, dynamic client
// registration, authorize, token) that are public.
func (o *oauthServer) Handler(mcpHandler http.Handler) http.Handler {
	mux := http.NewServeMux()

	// The middleware and PRM are built per request so they always reflect the
	// current issuer (known only once the tunnel URL or test server exists).
	mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" && o.bearerToken != "" && constEqual(r.Header.Get("X-MCP-Token"), o.bearerToken) {
			clone := r.Clone(r.Context())
			clone.Header.Set("Authorization", "Bearer "+o.bearerToken)
			r = clone
		}
		auth.RequireBearerToken(o.verifier, &auth.RequireBearerTokenOptions{
			ResourceMetadataURL: o.issuer + "/oauth/resource_metadata",
		})(o.attachUserAuth(mcpHandler)).ServeHTTP(w, r)
	}))

	prmHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth.ProtectedResourceMetadataHandler(&oauthex.ProtectedResourceMetadata{
			Resource:               o.issuer + "/",
			AuthorizationServers:   []string{o.issuer},
			ResourceName:           "PIK MCP",
			ScopesSupported:        []string{scopeRead, scopeWrite},
			BearerMethodsSupported: []string{"header"},
		}).ServeHTTP(w, r)
	})
	mux.Handle("/oauth/resource_metadata", prmHandler)
	mux.Handle("/.well-known/oauth-protected-resource", prmHandler)

	mux.HandleFunc("/.well-known/oauth-authorization-server", o.handleDiscovery)
	mux.HandleFunc("/oauth/authorize", func(w http.ResponseWriter, r *http.Request) {
		if err := o.checkRedirectURI(r); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err := o.srv.HandleAuthorizeRequest(w, r); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
		}
	})
	mux.HandleFunc("/oauth/token", func(w http.ResponseWriter, r *http.Request) {
		if err := o.srv.HandleTokenRequest(w, r); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
		}
	})
	mux.HandleFunc("/oauth/register", o.handleRegister)
	return mux
}

// checkRedirectURI rejects authorize requests whose redirect_uri is not one of
// the client's registered redirect URIs (exact string match, RFC 6749 §3.1.2.3).
// An empty redirect_uri is left to the library, which falls back to the
// client's first registered URI.
func (o *oauthServer) checkRedirectURI(r *http.Request) error {
	redirect := r.FormValue("redirect_uri")
	if redirect == "" {
		return nil
	}
	ci, err := o.clients.GetByID(r.Context(), r.FormValue("client_id"))
	if err != nil || ci == nil {
		// Unknown clients are rejected by the authorization server itself.
		return nil
	}
	rc, ok := ci.(*registeredClient)
	if !ok {
		return oauth2errors.ErrInvalidRedirectURI
	}
	for _, registered := range rc.RedirectURIs {
		if redirect == registered {
			return nil
		}
	}
	return oauth2errors.ErrInvalidRedirectURI
}

// verifier validates an OAuth bearer token against the authorization server,
// or falls back to the optional static bearer token when configured.
func (o *oauthServer) verifier(ctx context.Context, token string, req *http.Request) (*auth.TokenInfo, error) {
	if o.bearerToken != "" && constEqual(token, o.bearerToken) {
		scopes := []string{scopeRead}
		if o.enableWrites {
			scopes = append(scopes, scopeWrite)
		}
		return &auth.TokenInfo{
			Scopes:     scopes,
			Expiration: time.Now().Add(time.Hour),
			UserID:     "owner",
			Extra: map[string]any{
				"client_id": "bearer-token",
			},
		}, nil
	}
	clone := req.Clone(ctx)
	clone.Header.Set("Authorization", "Bearer "+token)
	ti, err := o.srv.ValidationBearerToken(clone)
	if err != nil {
		return nil, auth.ErrInvalidToken
	}
	extra := map[string]any{
		"client_id": ti.GetClientID(),
	}
	if c, err := o.clients.GetByID(ctx, ti.GetClientID()); err == nil && c != nil {
		if rc, ok := c.(*registeredClient); ok && strings.TrimSpace(rc.Name) != "" {
			extra["client_name"] = strings.TrimSpace(rc.Name)
		}
	}
	return &auth.TokenInfo{
		Scopes:     strings.Fields(ti.GetScope()),
		Expiration: ti.GetAccessCreateAt().Add(ti.GetAccessExpiresIn()),
		UserID:     ti.GetUserID(),
		Extra:      extra,
	}, nil
}

func (o *oauthServer) writeUnauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer resource_metadata="%s/oauth/resource_metadata"`, o.issuer))
	http.Error(w, "PIK authentication required", http.StatusUnauthorized)
}

// attachUserAuth enforces strict per-user PIK authentication: every request
// must have a valid stored PIK session, stale single-user "owner" OAuth
// grants are rejected, and anonymous fallback is disabled on all PIK requests.
func (o *oauthServer) attachUserAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ti := auth.TokenInfoFromContext(r.Context())
		if ti == nil {
			o.writeUnauthorized(w)
			return
		}
		uid := strings.TrimSpace(ti.UserID)
		isStaticBearer := ti.Extra != nil && ti.Extra["client_id"] == "bearer-token"
		if isStaticBearer && uid == ownerUserID {
			r = r.WithContext(port.WithRequestAuth(r.Context(), port.RequestAuth{
				UserID:      ownerUserID,
				RequireAuth: true,
			}))
		} else {
			if uid == "" || uid == ownerUserID || o.users == nil {
				o.writeUnauthorized(w)
				return
			}
			stored, ok, err := o.users.Load(uid)
			if err != nil || !ok || strings.TrimSpace(stored.Token) == "" {
				o.writeUnauthorized(w)
				return
			}
			reqAuth := port.RequestAuth{
				UserID:      uid,
				BearerToken: stored.Token,
				Username:    stored.Username,
				Email:       stored.Email,
				Strict:      true,
				RequireAuth: true,
			}
			if stored.EncryptedCreds != "" && o.exchanger != nil && o.users.HasCredentialKey() {
				reqAuth.Renew = o.makeUserRenewer(uid)
			}
			r = r.WithContext(port.WithRequestAuth(r.Context(), reqAuth))
		}
		next.ServeHTTP(w, r)
	})
}

func isPermanentAuthRejection(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, port.ErrUnauthorized) || errors.Is(err, port.ErrBlocked) || errors.Is(err, port.ErrValidation) {
		return true
	}
	var apiErr *port.APIError
	if errors.As(err, &apiErr) {
		return apiErr.Status == http.StatusUnauthorized || apiErr.Status == http.StatusForbidden || apiErr.Status == http.StatusUnprocessableEntity
	}
	return false
}

func (o *oauthServer) makeUserRenewer(userID string) func(ctx context.Context, failedToken string) (string, error) {
	return func(ctx context.Context, failedToken string) (string, error) {
		v, err, _ := o.renewSF.Do("renew:"+userID, func() (any, error) {
			stored, ok, err := o.users.Load(userID)
			if err != nil {
				return "", err
			}
			if ok && stored.Token != "" && stored.Token != failedToken {
				return stored.Token, nil
			}
			if !ok || stored.EncryptedCreds == "" {
				return "", &port.APIError{
					Status:  http.StatusUnauthorized,
					Message: "PIK session expired for this user; re-authorize via OAuth to sign in again",
					Err:     port.ErrUnauthorized,
				}
			}
			creds, err := o.users.decryptCreds(userID, stored.EncryptedCreds)
			if err != nil {
				_ = o.users.ClearCredentials(userID)
				return "", &port.APIError{
					Status:  http.StatusUnauthorized,
					Message: "saved PIK credentials could not be decrypted; re-authorize via OAuth to sign in again",
					Err:     port.ErrUnauthorized,
				}
			}
			newTok, profile, err := o.exchanger.ExchangeCredentials(ctx, creds.Login, creds.Password, "pik-mcp")
			if err != nil {
				if isPermanentAuthRejection(err) {
					_ = o.users.ClearCredentials(userID)
					return "", &port.APIError{
						Status:  http.StatusUnauthorized,
						Message: "saved PIK credentials were rejected and have been cleared; re-authorize via OAuth to sign in again",
						Err:     port.ErrUnauthorized,
					}
				}
				return "", err
			}
			resolvedUser := strings.TrimSpace(profile.Username)
			if resolvedUser == "" {
				resolvedUser = stored.Username
			}
			resolvedEmail := strings.ToLower(strings.TrimSpace(profile.Email))
			if resolvedEmail == "" {
				resolvedEmail = stored.Email
			}
			if err := o.users.UpdateToken(userID, newTok, resolvedUser, resolvedEmail); err != nil {
				return "", err
			}
			return newTok, nil
		})
		if err != nil {
			return "", err
		}
		return v.(string), nil
	}
}

const (
	authModePassword = "password"
	authModeToken    = "token"
)

func wantsRememberCredentials(r *http.Request) bool {
	v := strings.ToLower(strings.TrimSpace(r.FormValue("remember_credentials")))
	return v == "1" || v == "true" || v == "yes" || v == "on"
}

// tokenErrorMessage turns a token format or verification error into the
// consent page's message. token is redacted from any echoed upstream detail.
func tokenErrorMessage(err error, token string) string {
	te := service.ExplainTokenError(err, token)
	if te == nil {
		return ""
	}
	msg := te.Message
	switch te.Problem {
	case service.TokenProblemMissing:
		msg = "Paste your PIK token. Open \u201cHow to find your PIK token\u201d below for the steps."
	case service.TokenProblemMalformed, service.TokenProblemRejected:
		msg += ". See \u201cHow to find your PIK token\u201d below."
	default:
		msg += "."
	}
	return msg
}

func requestedAuthMode(r *http.Request) string {
	mode := strings.ToLower(strings.TrimSpace(r.FormValue("auth_mode")))
	if mode == authModeToken {
		return authModeToken
	}
	if mode == "" && strings.TrimSpace(r.FormValue("pik_token")) != "" &&
		strings.TrimSpace(r.FormValue("pik_username")) == "" && r.FormValue("pik_password") == "" {
		return authModeToken
	}
	return authModePassword
}

// consent is the UserAuthorizationHandler: the approval page.
// GET renders the form; POST approves when the gate token and the caller's
// PIK credentials (username/password or bearer token) are valid.
func (o *oauthServer) consent(w http.ResponseWriter, r *http.Request) (string, error) {
	switch r.Method {
	case http.MethodGet:
		o.consentPage(w, r, "")
		return "", nil
	case http.MethodPost:
		if o.gateToken != "" {
			got := r.FormValue("gate_token")
			if !constEqual(got, o.gateToken) {
				o.consentPage(w, r, "invalid access token")
				return "", nil
			}
		}
		if _, err := normalizeGrantedScope(r.FormValue("granted_scope"), r.FormValue("scope")); err != nil {
			o.consentPage(w, r, err.Error())
			return "", nil
		}

		if requestedAuthMode(r) == authModeToken {
			if o.tokenVerifier == nil || o.users == nil {
				o.consentPage(w, r, "PIK token sign-in is not configured on this server")
				return "", nil
			}
			// Reject values that cannot be a token before calling PIK, and
			// never echo the submitted token back into the page.
			tok, err := service.NormalizePikToken(r.FormValue("pik_token"))
			if err != nil {
				o.consentPage(w, r, tokenErrorMessage(err, ""))
				return "", nil
			}
			profile, err := o.tokenVerifier.VerifyToken(r.Context(), tok)
			if err != nil {
				o.consentPage(w, r, tokenErrorMessage(err, tok))
				return "", nil
			}
			resolvedUser := strings.TrimSpace(profile.Username)
			resolvedEmail := strings.ToLower(strings.TrimSpace(profile.Email))
			if profile.ID <= 0 && resolvedUser == "" {
				o.consentPage(w, r, "PIK accepted the token but did not return an account profile, so this session cannot be tied to a PIK user. Try a fresh token, or sign in with a password.")
				return "", nil
			}
			userID := deriveMultiUserID(profile, resolvedUser)
			if err := o.users.Save(userID, tok, resolvedUser, resolvedEmail); err != nil {
				o.consentPage(w, r, "failed to save PIK session: "+err.Error())
				return "", nil
			}
			return userID, nil
		}

		username := strings.TrimSpace(r.FormValue("pik_username"))
		password := r.FormValue("pik_password")
		if username == "" || password == "" {
			o.consentPage(w, r, "PIK username/email and password are required")
			return "", nil
		}
		if o.exchanger == nil || o.users == nil {
			o.consentPage(w, r, "PIK login is not configured on this server")
			return "", nil
		}

		tok, profile, err := o.exchanger.ExchangeCredentials(r.Context(), username, password, "pik-mcp")
		if err != nil {
			o.consentPage(w, r, "PIK sign-in failed: "+err.Error())
			return "", nil
		}
		resolvedUser := strings.TrimSpace(profile.Username)
		if resolvedUser == "" {
			resolvedUser = username
		}
		resolvedEmail := strings.ToLower(strings.TrimSpace(profile.Email))
		if resolvedEmail == "" && strings.Contains(username, "@") {
			resolvedEmail = strings.ToLower(strings.TrimSpace(username))
		}
		userID := deriveMultiUserID(profile, resolvedUser)
		var saveErr error
		if wantsRememberCredentials(r) && o.users.HasCredentialKey() {
			saveErr = o.users.SaveWithCredentials(userID, tok, resolvedUser, resolvedEmail, username, password)
		} else {
			saveErr = o.users.Save(userID, tok, resolvedUser, resolvedEmail)
		}
		if saveErr != nil {
			o.consentPage(w, r, "failed to save PIK session: "+saveErr.Error())
			return "", nil
		}
		return userID, nil
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return "", nil
	}
}

func splitScopeTokens(raw string) []string {
	return strings.FieldsFunc(raw, func(r rune) bool {
		return r == ' ' || r == '\t' || r == ','
	})
}

func normalizeGrantedScope(granted, requested string) (string, error) {
	source := strings.TrimSpace(granted)
	explicit := source != ""
	if !explicit {
		source = strings.TrimSpace(requested)
	}
	if source == "" {
		return scopeRead, nil
	}
	hasWrite := false
	hasRead := false
	for _, tok := range splitScopeTokens(source) {
		switch strings.ToLower(tok) {
		case scopeRead:
			hasRead = true
		case scopeWrite:
			hasWrite = true
		default:
			if explicit {
				return "", fmt.Errorf("unsupported scope %q (allowed: read, read write)", tok)
			}
		}
	}
	if hasWrite {
		return scopeRead + " " + scopeWrite, nil
	}
	if hasRead || !explicit {
		return scopeRead, nil
	}
	return scopeRead, nil
}

func isScopeSubset(requested, granted string) bool {
	allowed := map[string]bool{}
	for _, tok := range splitScopeTokens(granted) {
		allowed[strings.ToLower(tok)] = true
	}
	for _, tok := range splitScopeTokens(requested) {
		if !allowed[strings.ToLower(tok)] {
			return false
		}
	}
	return true
}

type consentData struct {
	ClientName               string
	RedirectURI              string
	RequestedScope           string
	DefaultGrant             string
	EnableWrites             bool
	RequireGateToken         bool
	AllowTokenAuth           bool
	AllowRememberCredentials bool
	RememberCredentials      bool
	AuthMode                 string
	PikUsername              string
	Error                    string
	Fields                   map[string]string // hidden echo of the authorize params
}

var consentTmpl = template.Must(template.New("consent").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="color-scheme" content="light dark">
<title>Sign in — PIK MCP</title>
<style>
:root {
  --bg: #f4f6f8;
  --bg-accent: radial-gradient(circle at 18% 0%, rgba(0, 164, 159, 0.14), transparent 46%),
               radial-gradient(circle at 85% 100%, rgba(0, 47, 52, 0.10), transparent 48%);
  --card: #ffffff;
  --border: #dfe5ea;
  --border-strong: #c2ccd4;
  --text: #0f1f24;
  --muted: #54666e;
  --brand: #002f34;
  --brand-hover: #00434a;
  --brand-text: #ffffff;
  --accent: #008a85;
  --accent-soft: rgba(0, 138, 133, 0.08);
  --accent-border: #008a85;
  --input-bg: #ffffff;
  --err-bg: #fef2f2;
  --err-border: #fecaca;
  --err-text: #991b1b;
  --shadow: 0 12px 32px -12px rgba(0, 47, 52, 0.14), 0 2px 6px rgba(0, 47, 52, 0.05);
}
@media (prefers-color-scheme: dark) {
  :root {
    --bg: #0b1417;
    --bg-accent: radial-gradient(circle at 18% 0%, rgba(35, 229, 219, 0.12), transparent 46%),
                 radial-gradient(circle at 85% 100%, rgba(0, 164, 159, 0.10), transparent 48%);
    --card: #111d21;
    --border: #22333a;
    --border-strong: #324a54;
    --text: #ecf3f5;
    --muted: #93a8b1;
    --brand: #23e5db;
    --brand-hover: #47efe6;
    --brand-text: #042124;
    --accent: #23e5db;
    --accent-soft: rgba(35, 229, 219, 0.10);
    --accent-border: #23e5db;
    --input-bg: #0c161a;
    --err-bg: rgba(185, 28, 28, 0.18);
    --err-border: rgba(248, 113, 113, 0.45);
    --err-text: #fecaca;
    --shadow: 0 18px 42px -16px rgba(0, 0, 0, 0.6);
  }
}
*, *::before, *::after { box-sizing: border-box; }
body {
  margin: 0;
  min-height: 100svh;
  display: grid;
  place-items: center;
  padding: 1.5rem 1rem;
  font-family: system-ui, -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif;
  background-color: var(--bg);
  background-image: var(--bg-accent);
  color: var(--text);
  line-height: 1.5;
  -webkit-font-smoothing: antialiased;
}
.card {
  width: 100%;
  max-width: 27rem;
  background: var(--card);
  border: 1px solid var(--border);
  border-radius: 16px;
  padding: 1.75rem;
  box-shadow: var(--shadow);
}
.header {
  display: flex;
  align-items: center;
  gap: 0.75rem;
  margin-bottom: 1rem;
}
.logo {
  width: 40px;
  height: 40px;
  border-radius: 11px;
  background: #002f34;
  color: #23e5db;
  display: grid;
  place-items: center;
  font-weight: 800;
  font-size: 0.9rem;
  letter-spacing: -0.03em;
  flex-shrink: 0;
  border: 1px solid rgba(35, 229, 219, 0.28);
}
.title-wrap h1 {
  margin: 0;
  font-size: 1.2rem;
  font-weight: 700;
  letter-spacing: -0.02em;
}
.subtitle {
  margin: 0.15rem 0 0;
  font-size: 0.875rem;
  color: var(--muted);
}
.client-pill {
  display: inline-block;
  font-weight: 600;
  color: var(--text);
}
.alert {
  display: flex;
  align-items: flex-start;
  gap: 0.55rem;
  background: var(--err-bg);
  border: 1px solid var(--err-border);
  color: var(--err-text);
  border-radius: 10px;
  padding: 0.7rem 0.85rem;
  font-size: 0.875rem;
  margin-bottom: 1.1rem;
}
.alert svg { flex-shrink: 0; margin-top: 0.1rem; }
[hidden] { display: none !important; }
.mode-tabs {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 0.3rem;
  padding: 0.25rem;
  margin-bottom: 1.05rem;
  background: var(--input-bg);
  border: 1px solid var(--border);
  border-radius: 11px;
}
.mode-tab {
  appearance: none;
  border: 1px solid transparent;
  background: transparent;
  color: var(--muted);
  font: inherit;
  font-size: 0.84rem;
  font-weight: 600;
  padding: 0.45rem 0.65rem;
  border-radius: 8px;
  cursor: pointer;
  transition: background-color 0.15s ease, color 0.15s ease, border-color 0.15s ease;
}
.mode-tab:hover { color: var(--text); }
.mode-tab[aria-selected="true"] {
  background: var(--card);
  color: var(--text);
  border-color: var(--border-strong);
}
.mode-tab:focus-visible { outline: 2px solid var(--accent-border); outline-offset: 1px; }
.social-hint {
  margin: -0.15rem 0 1rem;
  padding: 0.65rem 0.8rem;
  border: 1px solid var(--border);
  border-radius: 10px;
  background: var(--accent-soft);
  font-size: 0.8rem;
  color: var(--muted);
  line-height: 1.45;
}
.social-hint strong { color: var(--text); font-weight: 600; }
.link-btn {
  appearance: none;
  background: none;
  border: 0;
  padding: 0;
  font: inherit;
  font-weight: 600;
  color: var(--accent);
  text-decoration: underline;
  text-underline-offset: 2px;
  cursor: pointer;
}
.link-btn:hover { opacity: 0.85; }
.link-btn:focus-visible { outline: 2px solid var(--accent-border); outline-offset: 2px; border-radius: 3px; }
.token-help {
  margin: -0.2rem 0 1rem;
  font-size: 0.8rem;
  color: var(--muted);
}
.token-help summary {
  cursor: pointer;
  user-select: none;
  font-weight: 600;
  color: var(--accent);
}
.token-help ol {
  margin: 0.45rem 0 0;
  padding-left: 1.15rem;
}
.token-help li { margin-bottom: 0.3rem; }
.token-intro { margin: -0.35rem 0 0.6rem; font-size: 0.8rem; color: var(--muted); }
.token-note { margin: 0.4rem 0 0; font-size: 0.78rem; color: var(--muted); }
.token-help code { font-family: ui-monospace, SFMono-Regular, Menlo, monospace; font-size: 0.75rem; }
.field { margin-bottom: 0.95rem; }
.field label {
  display: block;
  font-size: 0.825rem;
  font-weight: 600;
  margin-bottom: 0.35rem;
}
.input-wrap {
  position: relative;
  display: flex;
  align-items: center;
}
.input {
  width: 100%;
  padding: 0.65rem 0.8rem;
  font: inherit;
  font-size: 0.95rem;
  color: var(--text);
  background: var(--input-bg);
  border: 1px solid var(--border-strong);
  border-radius: 10px;
  transition: border-color 0.15s ease, box-shadow 0.15s ease;
}
.input-pw { padding-right: 2.75rem; }
.input:focus {
  outline: none;
  border-color: var(--accent-border);
  box-shadow: 0 0 0 3px var(--accent-soft);
}
.pw-toggle {
  position: absolute;
  right: 0.45rem;
  background: transparent;
  border: 0;
  color: var(--muted);
  cursor: pointer;
  padding: 0.35rem;
  border-radius: 7px;
  display: grid;
  place-items: center;
}
.pw-toggle:hover { color: var(--text); }
.pw-toggle:focus-visible { outline: 2px solid var(--accent-border); outline-offset: 1px; }
.section-label {
  font-size: 0.825rem;
  font-weight: 600;
  margin: 1.15rem 0 0.45rem;
  display: block;
}
.scopes {
  display: grid;
  gap: 0.5rem;
  margin-bottom: 1.15rem;
}
.scope-card {
  display: flex;
  align-items: flex-start;
  gap: 0.65rem;
  padding: 0.7rem 0.8rem;
  border: 1px solid var(--border);
  border-radius: 11px;
  cursor: pointer;
  transition: border-color 0.15s ease, background-color 0.15s ease;
}
.scope-card:hover { border-color: var(--border-strong); }
.scope-card:has(input:checked) {
  border-color: var(--accent-border);
  background: var(--accent-soft);
}
.scope-card input {
  margin: 0.22rem 0 0;
  accent-color: var(--accent);
  flex-shrink: 0;
}
.scope-title {
  display: flex;
  align-items: center;
  gap: 0.45rem;
  font-size: 0.88rem;
  font-weight: 600;
}
.badge {
  font-size: 0.7rem;
  font-weight: 600;
  padding: 0.08rem 0.42rem;
  border-radius: 999px;
  background: var(--accent-soft);
  color: var(--accent);
}
.scope-desc {
  display: block;
  font-size: 0.8rem;
  color: var(--muted);
  margin-top: 0.12rem;
}
.remember-card {
  display: flex;
  align-items: flex-start;
  gap: 0.65rem;
  padding: 0.65rem 0.8rem;
  margin-bottom: 0.95rem;
  border: 1px solid var(--border);
  border-radius: 11px;
  cursor: pointer;
  transition: border-color 0.15s ease, background-color 0.15s ease;
}
.remember-card:hover { border-color: var(--border-strong); }
.remember-card:has(input:checked) {
  border-color: var(--accent-border);
  background: var(--accent-soft);
}
.remember-card input {
  margin: 0.2rem 0 0;
  accent-color: var(--accent);
  flex-shrink: 0;
}
.privacy {
  display: flex;
  align-items: flex-start;
  gap: 0.5rem;
  font-size: 0.79rem;
  color: var(--muted);
  margin: 0 0 1.15rem;
}
.privacy svg { flex-shrink: 0; margin-top: 0.1rem; color: var(--accent); }
.submit {
  width: 100%;
  padding: 0.75rem 1rem;
  font: inherit;
  font-size: 0.95rem;
  font-weight: 600;
  color: var(--brand-text);
  background: var(--brand);
  border: 0;
  border-radius: 10px;
  cursor: pointer;
  transition: background-color 0.15s ease, transform 0.08s ease, opacity 0.15s ease;
}
.submit:hover { background: var(--brand-hover); }
.submit:active { transform: translateY(1px); }
.submit:focus-visible { outline: 2px solid var(--accent-border); outline-offset: 2px; }
.submit:disabled { opacity: 0.65; cursor: progress; }
.meta {
  margin-top: 1.1rem;
  padding-top: 0.9rem;
  border-top: 1px solid var(--border);
  font-size: 0.78rem;
  color: var(--muted);
}
.meta summary { cursor: pointer; user-select: none; }
.meta p { margin: 0.45rem 0 0; word-break: break-all; }
.meta code { font-family: ui-monospace, SFMono-Regular, Menlo, monospace; font-size: 0.75rem; }
</style>
</head>
<body>
<main class="card">
  <div class="header">
    <div class="logo" aria-hidden="true">PIK</div>
    <div class="title-wrap">
      <h1>Sign in with PIK</h1>
      <p class="subtitle"><span class="client-pill">{{.ClientName}}</span> wants to connect to PIK MCP</p>
    </div>
  </div>

  {{if .Error}}
  <div class="alert" role="alert">
    <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" aria-hidden="true"><circle cx="12" cy="12" r="10"/><line x1="12" y1="8" x2="12" y2="12"/><line x1="12" y1="16" x2="12.01" y2="16"/></svg>
    <span>{{.Error}}</span>
  </div>
  {{end}}

  <form method="post" action="/oauth/authorize" id="auth-form">
    {{range $k, $v := .Fields}}<input type="hidden" name="{{$k}}" value="{{$v}}">{{end}}
    <input type="hidden" name="auth_mode" id="auth_mode" value="{{.AuthMode}}">

    {{if .RequireGateToken}}
    <div class="field">
      <label for="gate_token">Server invite token</label>
      <input class="input" type="password" id="gate_token" name="gate_token" autocomplete="off" required>
    </div>
    {{end}}

    {{if .AllowTokenAuth}}
    <div class="mode-tabs" role="tablist" aria-label="Sign-in method">
      <button type="button" class="mode-tab" role="tab" id="tab-password" aria-controls="panel-password" aria-selected="{{if ne .AuthMode "token"}}true{{else}}false{{end}}">Password</button>
      <button type="button" class="mode-tab" role="tab" id="tab-token" aria-controls="panel-token" aria-selected="{{if eq .AuthMode "token"}}true{{else}}false{{end}}">PIK Token</button>
    </div>
    {{end}}

    <div id="panel-password" role="tabpanel" aria-labelledby="tab-password"{{if eq .AuthMode "token"}} hidden{{end}}>
      <div class="field">
        <label for="pik_username">PIK username or email</label>
        <input class="input" type="text" id="pik_username" name="pik_username" value="{{.PikUsername}}" autocomplete="username" autocapitalize="none" spellcheck="false"{{if ne .AuthMode "token"}} required autofocus{{end}}>
      </div>

      <div class="field">
        <label for="pik_password">PIK password</label>
        <div class="input-wrap">
          <input class="input input-pw" type="password" id="pik_password" name="pik_password" autocomplete="current-password"{{if ne .AuthMode "token"}} required{{end}}>
          <button class="pw-toggle" type="button" id="pw-toggle" aria-label="Show password" aria-pressed="false">
            <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M2 12s3.5-7 10-7 10 7 10 7-3.5 7-10 7-10-7-10-7Z"/><circle cx="12" cy="12" r="3"/></svg>
          </button>
        </div>
      </div>

      {{if .AllowRememberCredentials}}
      <label class="remember-card">
        <input type="checkbox" id="remember_credentials" name="remember_credentials" value="1"{{if .RememberCredentials}} checked{{end}}>
        <span>
          <span class="scope-title">Keep me signed in automatically</span>
          <span class="scope-desc">Store your email/username &amp; password encrypted (AES-256-GCM) on this server so expired PIK tokens renew automatically without re-authorizing.</span>
        </span>
      </label>
      {{end}}

      <p class="social-hint">
        <strong>Signed up with Google or Facebook?</strong> PIK does not support third-party social login for API apps. Set a password via PIK&rsquo;s <strong>Forgot password</strong> or <strong>Account Settings</strong>{{if .AllowTokenAuth}}, or <button type="button" class="link-btn" id="switch-to-token">sign in with a PIK token</button>{{end}}.
      </p>
    </div>

    {{if .AllowTokenAuth}}
    <div id="panel-token" role="tabpanel" aria-labelledby="tab-token"{{if ne .AuthMode "token"}} hidden{{end}}>
      <div class="field">
        <label for="pik_token">PIK bearer token</label>
        <div class="input-wrap">
          <input class="input input-pw" type="password" id="pik_token" name="pik_token" placeholder="e.g. 163|..." autocomplete="off" autocapitalize="none" spellcheck="false"{{if eq .AuthMode "token"}} required autofocus{{end}}>
          <button class="pw-toggle" type="button" id="tok-toggle" aria-label="Show token" aria-pressed="false">
            <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M2 12s3.5-7 10-7 10 7 10 7-3.5 7-10 7-10-7-10-7Z"/><circle cx="12" cy="12" r="3"/></svg>
          </button>
        </div>
      </div>

      <p class="token-intro">For accounts created with Google or Facebook. PIK checks the token before anything is saved.</p>
      <details class="token-help"{{if eq .AuthMode "token"}}{{if .Error}} open{{end}}{{end}}>
        <summary>How to find your PIK token</summary>
        <ol>
          <li>Sign in to <code>olx.ba</code> in your browser (Google or Facebook sign-in works).</li>
          <li>Press <code>F12</code> to open the developer tools, choose the <strong>Network</strong> tab and reload the page.</li>
          <li>Click any request to <code>api.olx.ba</code> and copy the value of its <code>Authorization: Bearer &hellip;</code> request header.</li>
          <li>Paste it above, with or without <code>Bearer </code>. If you use the <code>pik</code> CLI, <code>pik login --token</code> saves the same token locally.</li>
        </ol>
        <p class="token-note">The token stops working when you sign out on olx.ba. If it is rejected, sign in again and copy a fresh one.</p>
      </details>
    </div>
    {{end}}

    <span class="section-label">Permissions</span>
    <div class="scopes" role="radiogroup" aria-label="Access scope">
      <label class="scope-card">
        <input type="radio" name="granted_scope" value="read"{{if eq .DefaultGrant "read"}} checked{{end}}>
        <span>
          <span class="scope-title">Read only <span class="badge">Recommended</span></span>
          <span class="scope-desc">Search listings, analytics, saved watches, and view your own account.</span>
        </span>
      </label>
      <label class="scope-card">
        <input type="radio" name="granted_scope" value="read write"{{if eq .DefaultGrant "read write"}} checked{{end}}>
        <span>
          <span class="scope-title">Read &amp; write</span>
          <span class="scope-desc">Also create, edit, publish, hide, delete, and sponsor your own listings.</span>
        </span>
      </label>
    </div>

    <p class="privacy">
      <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect width="18" height="11" x="3" y="11" rx="2" ry="2"/><path d="M7 11V7a5 5 0 0 1 10 0v4"/></svg>
      <span id="privacy-text">{{if and .AllowRememberCredentials .RememberCredentials (ne .AuthMode "token")}}Your login and password will be encrypted (AES-256-GCM) on this server to renew your PIK session automatically. Re-authorize with this option unchecked to remove them.{{else}}Your password is sent directly to PIK to obtain a session token and is never stored. Your PIK session token is verified with PIK and stored isolated to your account.{{end}}</span>
    </p>

    <button class="submit" type="submit" id="submit-btn">Sign in &amp; Allow Access</button>
  </form>

  <details class="meta">
    <summary>Connection details</summary>
    <p>Redirect URI: <code>{{.RedirectURI}}</code></p>
    {{if .RequestedScope}}<p>Requested scope: <code>{{.RequestedScope}}</code></p>{{end}}
  </details>
</main>
<script>
(function () {
  function bindReveal(btnId, inputId, showLabel, hideLabel) {
    var btn = document.getElementById(btnId);
    var inp = document.getElementById(inputId);
    if (btn && inp) {
      btn.addEventListener('click', function () {
        var show = inp.type === 'password';
        inp.type = show ? 'text' : 'password';
        btn.setAttribute('aria-pressed', String(show));
        btn.setAttribute('aria-label', show ? hideLabel : showLabel);
      });
    }
  }
  bindReveal('pw-toggle', 'pik_password', 'Show password', 'Hide password');
  bindReveal('tok-toggle', 'pik_token', 'Show token', 'Hide token');

  var modeInput = document.getElementById('auth_mode');
  var tabPw = document.getElementById('tab-password');
  var tabTok = document.getElementById('tab-token');
  var panelPw = document.getElementById('panel-password');
  var panelTok = document.getElementById('panel-token');
  var userInp = document.getElementById('pik_username');
  var pwInp = document.getElementById('pik_password');
  var tokInp = document.getElementById('pik_token');
  var remInp = document.getElementById('remember_credentials');
  var privacyText = document.getElementById('privacy-text');

  function updatePrivacyNotice() {
    if (!privacyText) return;
    var isTok = modeInput && modeInput.value === 'token';
    if (!isTok && remInp && remInp.checked) {
      privacyText.textContent = 'Your login and password will be encrypted (AES-256-GCM) on this server to renew your PIK session automatically. Re-authorize with this option unchecked to remove them.';
    } else {
      privacyText.textContent = 'Your password is sent directly to PIK to obtain a session token and is never stored. Your PIK session token is verified with PIK and stored isolated to your account.';
    }
  }
  if (remInp) remInp.addEventListener('change', updatePrivacyNotice);

  function setMode(mode, focus) {
    if (!modeInput || !panelPw || !panelTok) return;
    var isTok = mode === 'token';
    modeInput.value = isTok ? 'token' : 'password';
    panelPw.hidden = isTok;
    panelTok.hidden = !isTok;
    if (tabPw) tabPw.setAttribute('aria-selected', String(!isTok));
    if (tabTok) tabTok.setAttribute('aria-selected', String(isTok));
    if (userInp) userInp.required = !isTok;
    if (pwInp) pwInp.required = !isTok;
    if (tokInp) tokInp.required = isTok;
    updatePrivacyNotice();
    if (focus) {
      var target = isTok ? tokInp : userInp;
      if (target) target.focus();
    }
  }
  if (tabPw) tabPw.addEventListener('click', function () { setMode('password', true); });
  if (tabTok) tabTok.addEventListener('click', function () { setMode('token', true); });
  var switchBtn = document.getElementById('switch-to-token');
  if (switchBtn) switchBtn.addEventListener('click', function () { setMode('token', true); });

  var form = document.getElementById('auth-form');
  var submit = document.getElementById('submit-btn');
  if (form && submit) {
    form.addEventListener('submit', function () {
      submit.disabled = true;
      submit.textContent = 'Signing in\u2026';
    });
  }
})();
</script>
</body>
</html>`))

func (o *oauthServer) consentPage(w http.ResponseWriter, r *http.Request, errMsg string) {
	name := r.FormValue("client_id")
	if c, err := o.clients.GetByID(r.Context(), r.FormValue("client_id")); err == nil && c != nil {
		if rc, ok := c.(*registeredClient); ok && rc.Name != "" {
			name = rc.Name
		}
	}
	reqScope := strings.TrimSpace(r.FormValue("scope"))
	defaultGrant := scopeRead
	if r.FormValue("granted_scope") != "" {
		if granted, err := normalizeGrantedScope(r.FormValue("granted_scope"), reqScope); err == nil && granted == scopeRead+" "+scopeWrite {
			defaultGrant = granted
		}
	}
	fields := map[string]string{
		"client_id":             r.FormValue("client_id"),
		"redirect_uri":          r.FormValue("redirect_uri"),
		"response_type":         r.FormValue("response_type"),
		"scope":                 r.FormValue("scope"),
		"state":                 r.FormValue("state"),
		"code_challenge":        r.FormValue("code_challenge"),
		"code_challenge_method": r.FormValue("code_challenge_method"),
	}
	allowTokenAuth := o.tokenVerifier != nil
	allowRemember := o.users != nil && o.users.HasCredentialKey()
	authMode := authModePassword
	if allowTokenAuth && requestedAuthMode(r) == authModeToken {
		authMode = authModeToken
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	if err := consentTmpl.Execute(w, consentData{
		ClientName:               name,
		RedirectURI:              r.FormValue("redirect_uri"),
		RequestedScope:           reqScope,
		DefaultGrant:             defaultGrant,
		EnableWrites:             o.enableWrites,
		RequireGateToken:         o.gateToken != "",
		AllowTokenAuth:           allowTokenAuth,
		AllowRememberCredentials: allowRemember,
		RememberCredentials:      allowRemember && wantsRememberCredentials(r),
		AuthMode:                 authMode,
		PikUsername:              strings.TrimSpace(r.FormValue("pik_username")),
		Error:                    errMsg,
		Fields:                   fields,
	}); err != nil {
		// Body already started; nothing useful to do.
		return
	}
}

// handleDiscovery serves RFC 8414 authorization server metadata.
func (o *oauthServer) handleDiscovery(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	json.NewEncoder(w).Encode(map[string]any{ //nolint:errcheck // response encoding
		"issuer":                                o.issuer,
		"authorization_endpoint":                o.issuer + "/oauth/authorize",
		"token_endpoint":                        o.issuer + "/oauth/token",
		"registration_endpoint":                 o.issuer + "/oauth/register",
		"scopes_supported":                      []string{scopeRead, scopeWrite},
		"response_types_supported":              []string{"code"},
		"grant_types_supported":                 []string{"authorization_code", "refresh_token"},
		"token_endpoint_auth_methods_supported": []string{"none"},
		"code_challenge_methods_supported":      []string{"S256", "plain"},
	})
}

// dcrRequest is RFC 7591 dynamic client registration metadata.
type dcrRequest struct {
	ClientName        string   `json:"client_name"`
	RedirectURIs      []string `json:"redirect_uris"`
	TokenEndpointAuth string   `json:"token_endpoint_auth_method"`
	ApplicationType   string   `json:"application_type"`
}

// handleRegister implements RFC 7591 for public clients only. Clients get no
// secret; all authorization uses PKCE.
func (o *oauthServer) handleRegister(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var dcr dcrRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&dcr); err != nil {
		http.Error(w, "invalid client metadata: "+err.Error(), http.StatusBadRequest)
		return
	}
	if dcr.TokenEndpointAuth != "" && dcr.TokenEndpointAuth != "none" {
		http.Error(w, "only public clients (token_endpoint_auth_method: none) are supported", http.StatusBadRequest)
		return
	}
	if len(dcr.RedirectURIs) == 0 {
		http.Error(w, "redirect_uris is required", http.StatusBadRequest)
		return
	}
	if len(dcr.RedirectURIs) > maxRedirectURIs {
		http.Error(w, fmt.Sprintf("at most %d redirect_uris are allowed", maxRedirectURIs), http.StatusBadRequest)
		return
	}
	for _, raw := range dcr.RedirectURIs {
		if err := validateRedirectURI(raw); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	client, err := o.clients.Create(dcr.ClientName, dcr.RedirectURIs)
	if errors.Is(err, errTooManyClients) {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(map[string]any{ //nolint:errcheck // response encoding
		"client_id":                  client.ID,
		"client_id_issued_at":        time.Now().Unix(),
		"client_name":                client.Name,
		"redirect_uris":              client.RedirectURIs,
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"token_endpoint_auth_method": "none",
	})
}

// validateRedirectURI enforces RFC 6749 §3.1.2: an absolute URI without a
// fragment.
func validateRedirectURI(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || (u.Host == "" && u.Opaque == "" && u.Path == "") {
		return fmt.Errorf("invalid redirect_uri %q: must be an absolute URI", raw)
	}
	if u.Fragment != "" || strings.Contains(raw, "#") {
		return fmt.Errorf("invalid redirect_uri %q: must not contain a fragment", raw)
	}
	return nil
}

var errTooManyClients = errors.New("too many registered OAuth clients")

func constEqual(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// registeredClient is a DCR-registered public client, persisted to disk.
type registeredClient struct {
	models.Client
	Name         string   `json:"name"`
	RedirectURIs []string `json:"redirect_uris"`
}

// fileClientStore is an oauth2.ClientStore persisted to JSON; it also records
// the registered redirect URIs and client names for the consent page.
type fileClientStore struct {
	mu   sync.Mutex
	path string
	byID map[string]*registeredClient
}

func newFileClientStore(path string) (*fileClientStore, error) {
	s := &fileClientStore{path: path, byID: map[string]*registeredClient{}}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if len(data) > 0 {
		if err := json.Unmarshal(data, &s.byID); err != nil {
			return nil, fmt.Errorf("corrupt client store %s: %w", path, err)
		}
	}
	return s, nil
}

func (s *fileClientStore) GetByID(ctx context.Context, id string) (oauth2.ClientInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c, ok := s.byID[id]; ok {
		return c, nil
	}
	return nil, errors.New("client not found")
}

func (s *fileClientStore) Create(name string, redirectURIs []string) (*registeredClient, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	c := &registeredClient{
		Client:       models.Client{ID: hex.EncodeToString(b), Domain: redirectURIs[0], Public: true},
		Name:         name,
		RedirectURIs: redirectURIs,
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.byID) >= maxRegisteredClients {
		return nil, errTooManyClients
	}
	s.byID[c.ID] = c
	if err := s.saveLocked(); err != nil {
		delete(s.byID, c.ID)
		return nil, err
	}
	return c, nil
}

func (s *fileClientStore) saveLocked() error {
	data, err := json.Marshal(s.byID)
	if err != nil {
		return err
	}
	return os.WriteFile(s.path, data, 0o600)
}
