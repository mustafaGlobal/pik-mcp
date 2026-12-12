package mcp

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
)

// scriptedTokenVerifier returns a fixed error (or profile) and counts calls.
type scriptedTokenVerifier struct {
	err     error
	profile domain.UserProfile
	calls   atomic.Int32
}

func (s *scriptedTokenVerifier) VerifyToken(_ context.Context, _ string) (domain.UserProfile, error) {
	s.calls.Add(1)
	if s.err != nil {
		return domain.UserProfile{}, s.err
	}
	return s.profile, nil
}

func (s *scriptedTokenVerifier) ExchangeCredentials(context.Context, string, string, string) (string, domain.UserProfile, error) {
	return "", domain.UserProfile{}, port.ErrUnauthorized
}

func TestConsentTokenErrorStates(t *testing.T) {
	cases := []struct {
		name        string
		token       string
		verifierErr error
		profile     domain.UserProfile
		want        string
		wantCalls   int32
	}{
		{name: "missing", token: "  ", want: "Paste your PIK token"},
		{name: "bearer only", token: "Bearer ", want: "Paste your PIK token"},
		{name: "malformed spaces", token: "163|secret part", want: "does not look like a PIK token"},
		{name: "malformed non-ascii", token: "163|tajnaćevap", want: "does not look like a PIK token"},
		{name: "expired", token: "163|secret-expired", verifierErr: &port.APIError{Status: 401, Err: port.ErrUnauthorized}, want: "copy a fresh token", wantCalls: 1},
		{name: "blocked", token: "163|secret-blocked", verifierErr: &port.APIError{Status: 403, Err: port.ErrBlocked}, want: "blocked or suspended", wantCalls: 1},
		{name: "rate limited", token: "163|secret-rl", verifierErr: &port.APIError{Status: 429, Err: port.ErrRateLimited}, want: "wait a minute", wantCalls: 1},
		{name: "unreachable", token: "163|secret-net", verifierErr: fmt.Errorf("dial tcp: refused for 163|secret-net"), want: "could not reach PIK", wantCalls: 1},
		{name: "no profile", token: "163|secret-empty", profile: domain.UserProfile{}, want: "did not return an account profile", wantCalls: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dataDir := t.TempDir()
			t.Setenv("PIK_CONFIG_DIR", dataDir)
			v := &scriptedTokenVerifier{err: tc.verifierErr, profile: tc.profile}
			oa, err := newOAuthServerWithConfig("", "", dataDir, oauthOptions{Exchanger: v, TokenVerifier: v})
			if err != nil {
				t.Fatal(err)
			}
			ts := httptest.NewServer(oa.Handler(http.NotFoundHandler()))
			t.Cleanup(ts.Close)
			oa.issuer = ts.URL

			clientID := registerClient(t, ts)
			_, challenge := pkcePair()
			authURL := fmt.Sprintf("%s/oauth/authorize?client_id=%s&redirect_uri=%s&response_type=code&state=s&code_challenge=%s&code_challenge_method=S256",
				ts.URL, url.QueryEscape(clientID), url.QueryEscape("http://127.0.0.1:9/cb"), challenge)

			resp, err := noRedirectClient().PostForm(authURL, url.Values{
				"auth_mode": {"token"},
				"pik_token": {tc.token},
			})
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			page := string(body)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status %d, want 200 (re-rendered consent page)", resp.StatusCode)
			}
			if !strings.Contains(page, tc.want) {
				t.Fatalf("page missing %q", tc.want)
			}
			if strings.Contains(page, "secret") {
				t.Fatalf("consent page echoes the submitted token")
			}
			if got := v.calls.Load(); got != tc.wantCalls {
				t.Fatalf("verifier calls = %d, want %d", got, tc.wantCalls)
			}
			if !strings.Contains(page, `name="auth_mode" id="auth_mode" value="token"`) {
				t.Fatalf("token mode not preserved")
			}
			helpOpen := strings.Contains(page, `<details class="token-help" open>`)
			if !helpOpen {
				t.Fatalf("token help should open after a token error")
			}
			// Strict session enforcement: a failed token sign-in persists nothing.
			_ = filepath.WalkDir(dataDir, func(path string, d fs.DirEntry, err error) error {
				if err != nil || d.IsDir() {
					return nil
				}
				if data, readErr := os.ReadFile(path); readErr == nil && strings.Contains(string(data), "secret") {
					t.Fatalf("failed token sign-in persisted the token in %s", filepath.Base(path))
				}
				return nil
			})
		})
	}
}

func TestConsentTokenHelpClosedWithoutError(t *testing.T) {
	dataDir := t.TempDir()
	t.Setenv("PIK_CONFIG_DIR", dataDir)
	v := &scriptedTokenVerifier{}
	oa, err := newOAuthServerWithConfig("", "", dataDir, oauthOptions{Exchanger: v, TokenVerifier: v})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(oa.Handler(http.NotFoundHandler()))
	t.Cleanup(ts.Close)
	oa.issuer = ts.URL
	clientID := registerClient(t, ts)
	_, challenge := pkcePair()
	authURL := fmt.Sprintf("%s/oauth/authorize?client_id=%s&redirect_uri=%s&response_type=code&state=s&code_challenge=%s&code_challenge_method=S256",
		ts.URL, url.QueryEscape(clientID), url.QueryEscape("http://127.0.0.1:9/cb"), challenge)
	resp, err := http.Get(authURL)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	page := string(body)
	if strings.Contains(page, `<details class="token-help" open>`) {
		t.Fatal("token help should start closed")
	}
	for _, want := range []string{"pik login --token", "Network", "fresh one"} {
		if !strings.Contains(page, want) {
			t.Fatalf("consent page missing guidance %q", want)
		}
	}
}
