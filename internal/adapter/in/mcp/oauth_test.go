package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-oauth2/oauth2/v4"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
	"github.com/mustafaGlobal/pik-mcp/internal/core/service"
)

// okHandler is the stand-in for the streamable MCP handler behind OAuth.
func okHandler(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }

// pkcePair returns a code_verifier and its S256 challenge.
func pkcePair() (verifier, challenge string) {
	verifier = strings.Repeat("a", 43) + "b" // 44 chars, valid 43-128
	sum := sha256.Sum256([]byte(verifier))
	challenge = base64.RawURLEncoding.EncodeToString(sum[:])
	return verifier, challenge
}

func newOAuthTestServer(t *testing.T) (*httptest.Server, *oauthServer) {
	t.Helper()
	exchanger := &fakeCredentialExchanger{
		accounts: map[string]struct {
			password string
			token    string
			profile  domain.UserProfile
		}{
			"testuser": {
				password: "test-password",
				token:    "pik-tok-test",
				profile:  domain.UserProfile{ID: 7, Username: "testuser"},
			},
		},
	}
	oa, err := newOAuthServerWithConfig("", "gate-token", t.TempDir(), oauthOptions{
		EnableWrites: true,
		Exchanger:    exchanger,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(oa.Handler(http.HandlerFunc(okHandler)))
	t.Cleanup(ts.Close)
	// Issuer must match the live server URL (it was empty at construction).
	oa.issuer = ts.URL
	return ts, oa
}

// noRedirectClient returns an HTTP client that surfaces redirects instead of
// following them, so tests can inspect the Location header.
func noRedirectClient() *http.Client {
	return &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func registerClient(t *testing.T, ts *httptest.Server) string {
	t.Helper()
	body := strings.NewReader(`{"client_name":"chatgpt","redirect_uris":["http://127.0.0.1:9/cb"]}`)
	req, err := http.NewRequest(http.MethodPost, ts.URL+"/oauth/register", body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("register: status %d", resp.StatusCode)
	}
	var out struct {
		ClientID string `json:"client_id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if out.ClientID == "" {
		t.Fatal("register: empty client_id")
	}
	return out.ClientID
}

func TestOAuthFullFlow(t *testing.T) {
	ts, _ := newOAuthTestServer(t)
	clientID := registerClient(t, ts)
	verifier, challenge := pkcePair()
	redirectURI := "http://127.0.0.1:9/cb"

	// 1. MCP endpoint without a token: 401 + resource_metadata challenge.
	resp, err := http.Post(ts.URL+"/", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no token: status %d, want 401", resp.StatusCode)
	}
	if wa := resp.Header.Get("WWW-Authenticate"); !strings.Contains(wa, "resource_metadata=") {
		t.Fatalf("no token: WWW-Authenticate %q lacks resource_metadata", wa)
	}

	// 2. Authorize: wrong gate token re-renders the consent page.
	authURL := fmt.Sprintf("%s/oauth/authorize?client_id=%s&redirect_uri=%s&response_type=code&state=s1&code_challenge=%s&code_challenge_method=S256",
		ts.URL, url.QueryEscape(clientID), url.QueryEscape(redirectURI), challenge)
	form := url.Values{"gate_token": {"wrong"}}
	resp, err = noRedirectClient().PostForm(authURL, form)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("wrong gate token: status %d, want 200 consent page", resp.StatusCode)
	}

	// 3. Authorize with the correct gate token + PIK credentials: redirect with code + state.
	form = url.Values{
		"gate_token":   {"gate-token"},
		"pik_username": {"testuser"},
		"pik_password": {"test-password"},
	}
	resp, err = noRedirectClient().PostForm(authURL, form)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("authorize: status %d, want 302", resp.StatusCode)
	}
	loc, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	if loc.Host != "127.0.0.1:9" || loc.Path != "/cb" {
		t.Fatalf("authorize: redirect %q", loc)
	}
	if loc.Query().Get("state") != "s1" || loc.Query().Get("code") == "" {
		t.Fatalf("authorize: missing state/code in %q", loc)
	}
	code := loc.Query().Get("code")

	// 4. Exchange the code (PKCE S256) for an access token.
	tokenForm := url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {clientID},
		"redirect_uri":  {redirectURI},
		"code":          {code},
		"code_verifier": {verifier},
	}
	resp, err = http.PostForm(ts.URL+"/oauth/token", tokenForm)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("token: status %d, want 200", resp.StatusCode)
	}
	var tok struct {
		AccessToken string `json:"access_token"`
		TokenType   string `json:"token_type"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&tok); err != nil {
		t.Fatal(err)
	}
	if tok.AccessToken == "" || tok.TokenType != "Bearer" {
		t.Fatalf("token: %+v", tok)
	}

	// 5. MCP endpoint with the token: reaches the handler.
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/", strings.NewReader("{}"))
	req.Header.Set("Authorization", "Bearer "+tok.AccessToken)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("authorized request: status %d, want 204", resp.StatusCode)
	}

	// 6. Wrong token still rejected.
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/", strings.NewReader("{}"))
	req.Header.Set("Authorization", "Bearer garbage")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("garbage token: status %d, want 401", resp.StatusCode)
	}
}

func TestOAuthDiscovery(t *testing.T) {
	ts, _ := newOAuthTestServer(t)

	resp, err := http.Get(ts.URL + "/.well-known/oauth-authorization-server")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("discovery: status %d", resp.StatusCode)
	}
	var meta map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&meta); err != nil {
		t.Fatal(err)
	}
	if meta["issuer"] != ts.URL {
		t.Fatalf("discovery issuer = %v, want %s", meta["issuer"], ts.URL)
	}
	if meta["authorization_endpoint"] != ts.URL+"/oauth/authorize" {
		t.Fatalf("discovery: %v", meta["authorization_endpoint"])
	}
	if meta["registration_endpoint"] != ts.URL+"/oauth/register" {
		t.Fatalf("discovery: %v", meta["registration_endpoint"])
	}

	// Protected resource metadata.
	resp, err = http.Get(ts.URL + "/oauth/resource_metadata")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("prm: status %d", resp.StatusCode)
	}
	var prm map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&prm); err != nil {
		t.Fatal(err)
	}
	if prm["resource"] != ts.URL+"/" {
		t.Fatalf("prm resource = %v", prm["resource"])
	}
}

func TestOAuthRejectsConfidentialClients(t *testing.T) {
	ts, _ := newOAuthTestServer(t)
	body := strings.NewReader(`{"client_name":"x","redirect_uris":["http://127.0.0.1:9/cb"],"token_endpoint_auth_method":"client_secret_basic"}`)
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/oauth/register", body)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("confidential client: status %d, want 400", resp.StatusCode)
	}
}

func TestOAuthVerifierRejectsGarbage(t *testing.T) {
	_, oa := newOAuthTestServer(t)
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	if _, err := oa.verifier(r.Context(), "not-a-token", r); err == nil {
		t.Fatal("verifier accepted a garbage token")
	}
}

func TestOAuthClientStorePersistence(t *testing.T) {
	dir := t.TempDir()
	s, err := newFileClientStore(dir + "/clients.json")
	if err != nil {
		t.Fatal(err)
	}
	c, err := s.Create("app", []string{"http://127.0.0.1:9/cb"})
	if err != nil {
		t.Fatal(err)
	}
	// Reload from disk.
	s2, err := newFileClientStore(dir + "/clients.json")
	if err != nil {
		t.Fatal(err)
	}
	got, err := s2.GetByID(t.Context(), c.ID)
	if err != nil {
		t.Fatalf("reloaded client missing: %v", err)
	}
	if got.GetID() != c.ID || got.GetDomain() != "http://127.0.0.1:9/cb" {
		t.Fatalf("reloaded client mismatch: %+v", got)
	}
	if !got.IsPublic() {
		t.Fatal("reloaded client not public")
	}
}

func TestOAuthAuthorizeRequiresExactRegisteredRedirectURI(t *testing.T) {
	ts, _ := newOAuthTestServer(t)
	clientID := registerClient(t, ts) // registered: http://127.0.0.1:9/cb
	_, challenge := pkcePair()

	for _, redirect := range []string{
		"http://127.0.0.1:9/evil",       // same host, different path
		"http://evil127.0.0.1:9/cb",     // host suffix match
		"https://attacker.example/cb#x", // unrelated host
	} {
		form := url.Values{
			"client_id":             {clientID},
			"redirect_uri":          {redirect},
			"response_type":         {"code"},
			"state":                 {"s"},
			"code_challenge":        {challenge},
			"code_challenge_method": {"S256"},
			"gate_token":            {"gate-token"},
		}
		resp, err := noRedirectClient().PostForm(ts.URL+"/oauth/authorize", form)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("redirect_uri %q: status %d, want 400 (Location %q)", redirect, resp.StatusCode, resp.Header.Get("Location"))
		}
	}
}

func TestOAuthRegisterValidatesRedirectURIs(t *testing.T) {
	ts, _ := newOAuthTestServer(t)
	for _, body := range []string{
		`{"redirect_uris":["/relative/cb"]}`,
		`{"redirect_uris":["https://example.com/cb#frag"]}`,
	} {
		resp, err := http.Post(ts.URL+"/oauth/register", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("register %s: status %d, want 400", body, resp.StatusCode)
		}
	}
}

func TestOAuthClientStoreCapsRegistrations(t *testing.T) {
	s, err := newFileClientStore(t.TempDir() + "/clients.json")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < maxRegisteredClients; i++ {
		if _, err := s.Create("c", []string{"http://127.0.0.1/cb"}); err != nil {
			t.Fatalf("Create #%d: %v", i, err)
		}
	}
	if _, err := s.Create("c", []string{"http://127.0.0.1/cb"}); err != errTooManyClients {
		t.Fatalf("expected errTooManyClients, got %v", err)
	}
}

func TestOAuthStaticBearerTokenFallback(t *testing.T) {
	ts, oa := newOAuthTestServer(t)
	oa.bearerToken = "cli-bearer-secret"

	// Static Bearer token works via Authorization header.
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/", strings.NewReader("{}"))
	req.Header.Set("Authorization", "Bearer cli-bearer-secret")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("bearer token: status %d, want 204", resp.StatusCode)
	}

	// Static Bearer token also works via X-MCP-Token header.
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/", strings.NewReader("{}"))
	req.Header.Set("X-MCP-Token", "cli-bearer-secret")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("X-MCP-Token: status %d, want 204", resp.StatusCode)
	}

	// Gate token alone is NOT accepted as a bearer token on /.
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/", strings.NewReader("{}"))
	req.Header.Set("Authorization", "Bearer gate-token")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("gate token on /: status %d, want 401", resp.StatusCode)
	}
}

type fakeCredentialExchanger struct {
	accounts map[string]struct {
		password string
		token    string
		profile  domain.UserProfile
	}
}

func (f *fakeCredentialExchanger) ExchangeCredentials(_ context.Context, username, password, _ string) (string, domain.UserProfile, error) {
	acc, ok := f.accounts[username]
	if !ok || acc.password != password {
		return "", domain.UserProfile{}, errors.New("invalid credentials")
	}
	return acc.token, acc.profile, nil
}

func (f *fakeCredentialExchanger) VerifyToken(_ context.Context, token string) (domain.UserProfile, error) {
	tok, _ := service.NormalizePikToken(token)
	for _, acc := range f.accounts {
		if acc.token == tok {
			return acc.profile, nil
		}
	}
	return domain.UserProfile{}, port.ErrUnauthorized
}

func TestMultiUserOAuthFlowAndIsolation(t *testing.T) {
	dataDir := t.TempDir()
	t.Setenv("PIK_CONFIG_DIR", dataDir)

	exchanger := &fakeCredentialExchanger{
		accounts: map[string]struct {
			password string
			token    string
			profile  domain.UserProfile
		}{
			"alice": {
				password: "alice-secret-password",
				token:    "pik-tok-alice",
				profile:  domain.UserProfile{ID: 101, Username: "alice"},
			},
			"bob": {
				password: "bob-secret-password",
				token:    "pik-tok-bob",
				profile:  domain.UserProfile{ID: 202, Username: "bob"},
			},
		},
	}

	oa, err := newOAuthServerWithConfig("", "invite-code", dataDir, oauthOptions{
		EnableWrites: false,
		Exchanger:    exchanger,
	})
	if err != nil {
		t.Fatal(err)
	}
	oa.bearerToken = "owner-static-token"

	var lastReqAuth port.RequestAuth
	var lastHasReqAuth bool
	inspectHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastReqAuth, lastHasReqAuth = port.RequestAuthFromContext(r.Context())
		w.WriteHeader(http.StatusNoContent)
	})
	ts := httptest.NewServer(oa.Handler(inspectHandler))
	t.Cleanup(ts.Close)
	oa.issuer = ts.URL

	clientID := registerClient(t, ts)
	redirectURI := "http://127.0.0.1:9/cb"

	// 1. GET consent page renders PIK username/password fields and privacy note.
	verifier, challenge := pkcePair()
	authURL := fmt.Sprintf("%s/oauth/authorize?client_id=%s&redirect_uri=%s&response_type=code&state=s1&code_challenge=%s&code_challenge_method=S256",
		ts.URL, url.QueryEscape(clientID), url.QueryEscape(redirectURI), challenge)
	getResp, err := http.Get(authURL)
	if err != nil {
		t.Fatal(err)
	}
	pageBytes, _ := io.ReadAll(getResp.Body)
	getResp.Body.Close()
	page := string(pageBytes)
	if !strings.Contains(page, `name="pik_username"`) || !strings.Contains(page, `name="pik_password"`) || !strings.Contains(page, "never stored") {
		t.Fatalf("multi-user consent page missing expected PIK login fields")
	}

	// 2. Wrong PIK password re-renders consent page (200) and issues no code.
	badResp, err := noRedirectClient().PostForm(authURL, url.Values{
		"gate_token":   {"invite-code"},
		"pik_username": {"alice"},
		"pik_password": {"wrong-pass"},
	})
	if err != nil {
		t.Fatal(err)
	}
	badBody, _ := io.ReadAll(badResp.Body)
	badResp.Body.Close()
	if badResp.StatusCode != http.StatusOK || !strings.Contains(string(badBody), "PIK sign-in failed") {
		t.Fatalf("wrong PIK password: status=%d, body=%s", badResp.StatusCode, string(badBody))
	}

	// Helper to complete PKCE authorization_code flow for a user.
	authorizeUser := func(username, password string) string {
		t.Helper()
		v, ch := pkcePair()
		u := fmt.Sprintf("%s/oauth/authorize?client_id=%s&redirect_uri=%s&response_type=code&state=st&code_challenge=%s&code_challenge_method=S256",
			ts.URL, url.QueryEscape(clientID), url.QueryEscape(redirectURI), ch)
		resp, err := noRedirectClient().PostForm(u, url.Values{
			"gate_token":    {"invite-code"},
			"pik_username":  {username},
			"pik_password":  {password},
			"granted_scope": {"read"},
		})
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusFound {
			t.Fatalf("authorize %s: status %d, want 302", username, resp.StatusCode)
		}
		loc, err := url.Parse(resp.Header.Get("Location"))
		if err != nil {
			t.Fatal(err)
		}
		code := loc.Query().Get("code")
		if code == "" {
			t.Fatalf("authorize %s: missing code", username)
		}
		tokResp, err := http.PostForm(ts.URL+"/oauth/token", url.Values{
			"grant_type":    {"authorization_code"},
			"code":          {code},
			"redirect_uri":  {redirectURI},
			"client_id":     {clientID},
			"code_verifier": {v},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer tokResp.Body.Close()
		if tokResp.StatusCode != http.StatusOK {
			t.Fatalf("token %s: status %d", username, tokResp.StatusCode)
		}
		var tok struct {
			AccessToken string `json:"access_token"`
		}
		if err := json.NewDecoder(tokResp.Body).Decode(&tok); err != nil {
			t.Fatal(err)
		}
		return tok.AccessToken
	}

	aliceMCPToken := authorizeUser("alice", "alice-secret-password")
	bobMCPToken := authorizeUser("bob", "bob-secret-password")

	// 3. Alice's request gets Alice's strict RequireAuth PIK RequestAuth.
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/", strings.NewReader("{}"))
	req.Header.Set("Authorization", "Bearer "+aliceMCPToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if !lastHasReqAuth || !lastReqAuth.Strict || !lastReqAuth.RequireAuth || lastReqAuth.UserID != "pik-101" || lastReqAuth.BearerToken != "pik-tok-alice" || lastReqAuth.Username != "alice" {
		t.Fatalf("alice RequestAuth = %+v (has=%v), want strict+requireAuth pik-101/pik-tok-alice", lastReqAuth, lastHasReqAuth)
	}

	// 4. Bob's request gets Bob's strict RequireAuth PIK RequestAuth.
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/", strings.NewReader("{}"))
	req.Header.Set("Authorization", "Bearer "+bobMCPToken)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if !lastHasReqAuth || !lastReqAuth.Strict || !lastReqAuth.RequireAuth || lastReqAuth.UserID != "pik-202" || lastReqAuth.BearerToken != "pik-tok-bob" || lastReqAuth.Username != "bob" {
		t.Fatalf("bob RequestAuth = %+v (has=%v), want strict+requireAuth pik-202/pik-tok-bob", lastReqAuth, lastHasReqAuth)
	}

	// 5. Owner static bearer token stays on owner mode but still requires PIK auth.
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/", strings.NewReader("{}"))
	req.Header.Set("Authorization", "Bearer owner-static-token")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if !lastHasReqAuth || lastReqAuth.Strict || !lastReqAuth.RequireAuth || lastReqAuth.UserID != ownerUserID {
		t.Fatalf("owner static token RequestAuth = %+v (has=%v), want non-strict RequireAuth owner", lastReqAuth, lastHasReqAuth)
	}

	// 6. Verify passwords are never persisted on disk.
	aliceAuthPath := filepath.Join(dataDir, "users", "pik-101", "auth.json")
	aliceAuthRaw, err := os.ReadFile(aliceAuthPath)
	if err != nil {
		t.Fatalf("read alice auth.json: %v", err)
	}
	if strings.Contains(string(aliceAuthRaw), "alice-secret-password") {
		t.Fatalf("alice password must never be stored on disk")
	}

	// 7. Deleting Alice's stored PIK token immediately rejects her MCP requests with 401.
	if err := os.Remove(aliceAuthPath); err != nil {
		t.Fatalf("remove alice auth.json: %v", err)
	}
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/", strings.NewReader("{}"))
	req.Header.Set("Authorization", "Bearer "+aliceMCPToken)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("alice with missing PIK token: status %d, want 401", resp.StatusCode)
	}
	if wa := resp.Header.Get("WWW-Authenticate"); !strings.Contains(wa, "resource_metadata=") {
		t.Fatalf("missing PIK token WWW-Authenticate %q lacks resource_metadata", wa)
	}

	// 8. Verify per-user watch store isolation.
	aliceCtx := port.WithRequestAuth(context.Background(), port.RequestAuth{UserID: "pik-101", Strict: true})
	bobCtx := port.WithRequestAuth(context.Background(), port.RequestAuth{UserID: "pik-202", Strict: true})

	aliceStore, err := watchStoreForRequest(aliceCtx, nil)
	if err != nil {
		t.Fatalf("alice watch store: %v", err)
	}
	bobStore, err := watchStoreForRequest(bobCtx, nil)
	if err != nil {
		t.Fatalf("bob watch store: %v", err)
	}
	if aliceStore.Path() == bobStore.Path() {
		t.Fatalf("expected distinct watch paths, both got %s", aliceStore.Path())
	}
	if _, err := aliceStore.Add(service.WatchAddOptions{Name: "golf", Query: &domain.WatchQuery{Keyword: "golf"}}); err != nil {
		t.Fatalf("alice add watch: %v", err)
	}
	bobList, err := bobStore.List()
	if err != nil {
		t.Fatalf("bob list watches: %v", err)
	}
	if len(bobList) != 0 {
		t.Fatalf("bob should not see alice's watches, got %+v", bobList)
	}

	_ = verifier // silence unused in initial GET check
}

func TestMultiUserRejectsStaleOwnerOAuthGrant(t *testing.T) {
	dataDir := t.TempDir()
	t.Setenv("PIK_CONFIG_DIR", dataDir)

	oa, err := newOAuthServerWithConfig("", "invite-code", dataDir, oauthOptions{
		Exchanger: &fakeCredentialExchanger{},
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(oa.Handler(http.HandlerFunc(okHandler)))
	t.Cleanup(ts.Close)
	oa.issuer = ts.URL

	clientID := registerClient(t, ts)

	// Simulate a pre-upgrade single-user "owner" access token persisted in tokens.json.
	ti, err := oa.srv.Manager.GenerateAuthToken(context.Background(), oauth2.Token, &oauth2.TokenGenerateRequest{
		ClientID: clientID,
		UserID:   ownerUserID,
		Scope:    scopeRead,
	})
	if err != nil {
		t.Fatalf("GenerateAuthToken: %v", err)
	}

	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/", strings.NewReader("{}"))
	req.Header.Set("Authorization", "Bearer "+ti.GetAccess())
	checkResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	checkResp.Body.Close()
	if checkResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("stale owner OAuth token: status %d, want 401", checkResp.StatusCode)
	}
}

func TestOAuthOpenLoginWithoutGateToken(t *testing.T) {
	dataDir := t.TempDir()
	t.Setenv("PIK_CONFIG_DIR", dataDir)

	exchanger := &fakeCredentialExchanger{
		accounts: map[string]struct {
			password string
			token    string
			profile  domain.UserProfile
		}{
			"alice": {
				password: "alice-password",
				token:    "pik-tok-alice",
				profile:  domain.UserProfile{ID: 101, Username: "alice"},
			},
		},
	}

	// Empty gateToken = open PIK login without an invite token.
	oa, err := newOAuthServerWithConfig("", "", dataDir, oauthOptions{
		Exchanger: exchanger,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(oa.Handler(http.HandlerFunc(okHandler)))
	t.Cleanup(ts.Close)
	oa.issuer = ts.URL

	clientID := registerClient(t, ts)
	redirectURI := "http://127.0.0.1:9/cb"
	_, challenge := pkcePair()
	authURL := fmt.Sprintf("%s/oauth/authorize?client_id=%s&redirect_uri=%s&response_type=code&state=s1&code_challenge=%s&code_challenge_method=S256",
		ts.URL, url.QueryEscape(clientID), url.QueryEscape(redirectURI), challenge)

	// GET must NOT show the gate_token input when gateToken is empty.
	getResp, err := http.Get(authURL)
	if err != nil {
		t.Fatal(err)
	}
	pageBytes, _ := io.ReadAll(getResp.Body)
	getResp.Body.Close()
	if strings.Contains(string(pageBytes), `name="gate_token"`) {
		t.Fatalf("open OAuth consent page should not render gate_token input")
	}

	// POST with only PIK credentials succeeds without any gate_token.
	postResp, err := noRedirectClient().PostForm(authURL, url.Values{
		"pik_username": {"alice"},
		"pik_password": {"alice-password"},
	})
	if err != nil {
		t.Fatal(err)
	}
	postResp.Body.Close()
	if postResp.StatusCode != http.StatusFound {
		t.Fatalf("open OAuth POST: status %d, want 302", postResp.StatusCode)
	}
}

func TestOAuthTokenSignInAndSocialHint(t *testing.T) {
	dataDir := t.TempDir()
	t.Setenv("PIK_CONFIG_DIR", dataDir)

	exchanger := &fakeCredentialExchanger{
		accounts: map[string]struct {
			password string
			token    string
			profile  domain.UserProfile
		}{
			"googleuser": {
				password: "",
				token:    "163|social-pik-token",
				profile:  domain.UserProfile{ID: 303, Username: "googleuser", Email: "googleuser@example.com"},
			},
		},
	}

	var lastReqAuth port.RequestAuth
	var lastHasReqAuth bool
	captureHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastReqAuth, lastHasReqAuth = port.RequestAuthFromContext(r.Context())
		w.WriteHeader(http.StatusNoContent)
	})

	oa, err := newOAuthServerWithConfig("", "", dataDir, oauthOptions{
		Exchanger:     exchanger,
		TokenVerifier: exchanger,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(oa.Handler(captureHandler))
	t.Cleanup(ts.Close)
	oa.issuer = ts.URL

	clientID := registerClient(t, ts)
	redirectURI := "http://127.0.0.1:9/cb"
	verifier, challenge := pkcePair()
	authURL := fmt.Sprintf("%s/oauth/authorize?client_id=%s&redirect_uri=%s&response_type=code&state=s-tok&code_challenge=%s&code_challenge_method=S256",
		ts.URL, url.QueryEscape(clientID), url.QueryEscape(redirectURI), challenge)

	// 1. GET consent page shows Google/Facebook hint and PIK Token tab.
	getResp, err := http.Get(authURL)
	if err != nil {
		t.Fatal(err)
	}
	pageBytes, _ := io.ReadAll(getResp.Body)
	getResp.Body.Close()
	page := string(pageBytes)
	if !strings.Contains(page, "Google or Facebook") {
		t.Fatalf("consent page missing Google/Facebook sign-in hint")
	}
	if !strings.Contains(page, `name="pik_token"`) || !strings.Contains(page, `id="tab-token"`) {
		t.Fatalf("consent page missing PIK Token tab/input")
	}

	// 2. Invalid token re-renders consent page in token mode without echoing the rejected token.
	badResp, err := noRedirectClient().PostForm(authURL, url.Values{
		"auth_mode": {"token"},
		"pik_token": {"secret-invalid-tok"},
	})
	if err != nil {
		t.Fatal(err)
	}
	badBodyBytes, _ := io.ReadAll(badResp.Body)
	badResp.Body.Close()
	if badResp.StatusCode != http.StatusOK {
		t.Fatalf("invalid token POST: status %d, want 200", badResp.StatusCode)
	}
	badBody := string(badBodyBytes)
	if !strings.Contains(badBody, "PIK rejected this token") || !strings.Contains(badBody, "copy a fresh token") {
		t.Fatalf("invalid token POST missing actionable rejection message")
	}
	if !strings.Contains(badBody, `name="auth_mode" id="auth_mode" value="token"`) {
		t.Fatalf("invalid token POST did not preserve token auth_mode")
	}
	if strings.Contains(badBody, "secret-invalid-tok") {
		t.Fatalf("invalid token POST must not echo raw token back into HTML")
	}

	// 3. Valid token (including leading "Bearer " prefix) succeeds and exchanges for an MCP token.
	okResp, err := noRedirectClient().PostForm(authURL, url.Values{
		"auth_mode": {"token"},
		"pik_token": {"Bearer 163|social-pik-token"},
	})
	if err != nil {
		t.Fatal(err)
	}
	okResp.Body.Close()
	if okResp.StatusCode != http.StatusFound {
		t.Fatalf("valid token POST: status %d, want 302", okResp.StatusCode)
	}
	loc, err := url.Parse(okResp.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	code := loc.Query().Get("code")
	if code == "" || loc.Query().Get("state") != "s-tok" {
		t.Fatalf("unexpected redirect: %s", loc)
	}

	tokResp, err := http.PostForm(ts.URL+"/oauth/token", url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {clientID},
		"redirect_uri":  {redirectURI},
		"code":          {code},
		"code_verifier": {verifier},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer tokResp.Body.Close()
	if tokResp.StatusCode != http.StatusOK {
		t.Fatalf("token exchange: status %d, want 200", tokResp.StatusCode)
	}
	var tokOut struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(tokResp.Body).Decode(&tokOut); err != nil {
		t.Fatal(err)
	}

	// 4. Subsequent MCP request carries the cleaned per-user PIK bearer token.
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/", strings.NewReader("{}"))
	req.Header.Set("Authorization", "Bearer "+tokOut.AccessToken)
	mcpResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	mcpResp.Body.Close()
	if mcpResp.StatusCode != http.StatusNoContent {
		t.Fatalf("MCP request: status %d, want 204", mcpResp.StatusCode)
	}
	if !lastHasReqAuth || !lastReqAuth.Strict || lastReqAuth.UserID != "pik-303" || lastReqAuth.BearerToken != "163|social-pik-token" || lastReqAuth.Username != "googleuser" || lastReqAuth.Email != "googleuser@example.com" {
		t.Fatalf("unexpected RequestAuth: %+v (has=%v)", lastReqAuth, lastHasReqAuth)
	}
}

type rotatingCredentialExchanger struct {
	calls    int
	password string
	nextTok  string
	profile  domain.UserProfile
	failErr  error
}

func (e *rotatingCredentialExchanger) ExchangeCredentials(_ context.Context, username, password, _ string) (string, domain.UserProfile, error) {
	e.calls++
	if e.failErr != nil {
		return "", domain.UserProfile{}, e.failErr
	}
	if username == "" || password != e.password {
		return "", domain.UserProfile{}, &port.APIError{
			Status:  http.StatusUnauthorized,
			Message: "invalid credentials",
			Err:     port.ErrUnauthorized,
		}
	}
	return e.nextTok, e.profile, nil
}

func TestOAuthRememberCredentialsAutoRenew(t *testing.T) {
	dataDir := t.TempDir()
	exchanger := &rotatingCredentialExchanger{
		password: "super-secret-password",
		nextTok:  "pik-tok-v1",
		profile:  domain.UserProfile{ID: 404, Username: "alice", Email: "alice@example.com"},
	}
	oa, err := newOAuthServerWithConfig("", "", dataDir, oauthOptions{
		EnableWrites: true,
		Exchanger:    exchanger,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Auto-generated credential key must exist with 0600 permissions and be reused on restart.
	keyPath := filepath.Join(dataDir, credentialKeyFileName)
	info, err := os.Stat(keyPath)
	if err != nil {
		t.Fatalf("expected auto-generated credential.key: %v", err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("credential.key mode = %o, want 0600", mode)
	}
	keyBefore, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	oaReloaded, err := newOAuthServerWithConfig("", "", dataDir, oauthOptions{
		EnableWrites: true,
		Exchanger:    exchanger,
	})
	if err != nil {
		t.Fatal(err)
	}
	keyAfter, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(keyBefore) != string(keyAfter) {
		t.Fatalf("credential.key changed across restart")
	}
	_ = oaReloaded

	var lastReqAuth port.RequestAuth
	ts := httptest.NewServer(oa.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastReqAuth, _ = port.RequestAuthFromContext(r.Context())
		w.WriteHeader(http.StatusNoContent)
	})))
	t.Cleanup(ts.Close)
	oa.issuer = ts.URL

	clientID := registerClient(t, ts)
	verifier, challenge := pkcePair()
	redirectURI := "http://127.0.0.1:9/cb"
	authURL := fmt.Sprintf("%s/oauth/authorize?client_id=%s&redirect_uri=%s&response_type=code&state=s-rem&code_challenge=%s&code_challenge_method=S256",
		ts.URL, url.QueryEscape(clientID), url.QueryEscape(redirectURI), challenge)

	// 1. Consent page renders remember_credentials checkbox unchecked by default.
	getResp, err := http.Get(authURL)
	if err != nil {
		t.Fatal(err)
	}
	pageBytes, _ := io.ReadAll(getResp.Body)
	getResp.Body.Close()
	page := string(pageBytes)
	if !strings.Contains(page, `name="remember_credentials"`) {
		t.Fatalf("consent page missing remember_credentials checkbox")
	}
	if strings.Contains(page, `id="remember_credentials" name="remember_credentials" value="1" checked`) {
		t.Fatalf("remember_credentials checkbox must be unchecked by default")
	}

	// 2. Authorize with remember_credentials=1.
	postResp, err := noRedirectClient().PostForm(authURL, url.Values{
		"pik_username":         {"alice@example.com"},
		"pik_password":         {"super-secret-password"},
		"remember_credentials": {"1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	postResp.Body.Close()
	if postResp.StatusCode != http.StatusFound {
		t.Fatalf("authorize POST: status %d, want 302", postResp.StatusCode)
	}
	loc, _ := url.Parse(postResp.Header.Get("Location"))
	code := loc.Query().Get("code")

	tokResp, err := http.PostForm(ts.URL+"/oauth/token", url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {clientID},
		"redirect_uri":  {redirectURI},
		"code":          {code},
		"code_verifier": {verifier},
	})
	if err != nil {
		t.Fatal(err)
	}
	var tokOut struct {
		AccessToken string `json:"access_token"`
	}
	_ = json.NewDecoder(tokResp.Body).Decode(&tokOut)
	tokResp.Body.Close()

	// 3. auth.json on disk must NOT contain plaintext password, MUST contain encrypted_creds,
	//    and AAD binding prevents decrypting under a different user ID.
	authPath := filepath.Join(dataDir, "users", "pik-404", "auth.json")
	rawAuth, err := os.ReadFile(authPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawAuth), "super-secret-password") {
		t.Fatalf("auth.json contains plaintext password!")
	}
	stored, ok, err := oa.users.Load("pik-404")
	if err != nil || !ok || stored.EncryptedCreds == "" {
		t.Fatalf("expected encrypted_creds in stored user auth, got %+v (ok=%v, err=%v)", stored, ok, err)
	}
	if _, err := oa.users.decryptCreds("pik-999", stored.EncryptedCreds); err == nil {
		t.Fatalf("expected AAD mismatch when decrypting under another userID")
	}

	// 4. Request attaches Strict RequestAuth with Renew callback.
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/", strings.NewReader("{}"))
	req.Header.Set("Authorization", "Bearer "+tokOut.AccessToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("MCP request: status %d, want 204", resp.StatusCode)
	}
	if lastReqAuth.Renew == nil {
		t.Fatalf("expected non-nil Renew callback for user with saved credentials")
	}

	// 5. Simulate token expiry: Renew exchanges credentials, rotates token on disk, preserves encrypted_creds.
	exchanger.nextTok = "pik-tok-v2"
	renewedTok, err := lastReqAuth.Renew(context.Background(), "pik-tok-v1")
	if err != nil {
		t.Fatalf("Renew failed: %v", err)
	}
	if renewedTok != "pik-tok-v2" {
		t.Fatalf("renewedTok = %q, want pik-tok-v2", renewedTok)
	}
	callsAfterFirstRenew := exchanger.calls

	// Parallel/stale caller passing old failed token gets the already-rotated token without re-calling PIK.
	reusedTok, err := lastReqAuth.Renew(context.Background(), "pik-tok-v1")
	if err != nil {
		t.Fatalf("second Renew with stale token failed: %v", err)
	}
	if reusedTok != "pik-tok-v2" {
		t.Fatalf("reusedTok = %q, want pik-tok-v2", reusedTok)
	}
	if exchanger.calls != callsAfterFirstRenew {
		t.Fatalf("expected cached rotated token without extra ExchangeCredentials call, calls=%d want %d", exchanger.calls, callsAfterFirstRenew)
	}

	stored2, ok, err := oa.users.Load("pik-404")
	if err != nil || !ok || stored2.Token != "pik-tok-v2" || stored2.EncryptedCreds == "" {
		t.Fatalf("expected updated token with preserved encrypted_creds, got %+v", stored2)
	}

	// 6. Simulate password change on PIK: 401 clears saved encrypted_creds to prevent lockout loops.
	exchanger.password = "changed-password"
	if _, err := lastReqAuth.Renew(context.Background(), "pik-tok-v2"); !errors.Is(err, port.ErrUnauthorized) {
		t.Fatalf("Renew after password change: err=%v, want ErrUnauthorized", err)
	}
	stored3, ok, err := oa.users.Load("pik-404")
	if err != nil || !ok || stored3.EncryptedCreds != "" {
		t.Fatalf("expected encrypted_creds to be cleared after 401 rejection, got %+v", stored3)
	}

	// 7. Re-authorize with remember_credentials=1, then re-authorize without it -> clears saved creds.
	exchanger.password = "changed-password"
	exchanger.nextTok = "pik-tok-v3"
	r1, err := noRedirectClient().PostForm(authURL, url.Values{
		"pik_username":         {"alice@example.com"},
		"pik_password":         {"changed-password"},
		"remember_credentials": {"1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	r1.Body.Close()
	if s, _, _ := oa.users.Load("pik-404"); s.EncryptedCreds == "" {
		t.Fatalf("expected encrypted_creds saved again")
	}

	exchanger.nextTok = "pik-tok-v4"
	r2, err := noRedirectClient().PostForm(authURL, url.Values{
		"pik_username": {"alice@example.com"},
		"pik_password": {"changed-password"},
	})
	if err != nil {
		t.Fatal(err)
	}
	r2.Body.Close()
	if s, _, _ := oa.users.Load("pik-404"); s.EncryptedCreds != "" || s.Token != "pik-tok-v4" {
		t.Fatalf("expected unchecked re-auth to clear encrypted_creds and save v4 token, got %+v", s)
	}
}
