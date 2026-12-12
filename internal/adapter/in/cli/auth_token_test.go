package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mustafaGlobal/pik-mcp/internal/adapter/out/pik"
	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
)

const cliSocialToken = "163|cli-social-token"

func newTokenLoginTestGateway(t *testing.T, meStatus *atomic.Int32, calls *atomic.Int32) port.PikGateway {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/me" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if code := int(meStatus.Load()); code != 0 {
			w.WriteHeader(code)
			_, _ = w.Write([]byte(`{"message":"nope"}`))
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+cliSocialToken {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"message":"Unauthenticated."}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"user": map[string]any{"id": 51, "username": "socialcli", "email": "s@example.ba"},
		})
	}))
	t.Cleanup(srv.Close)
	t.Setenv("PIK_BASE_URL", srv.URL)
	return pik.NewClientWithOptions(port.HTTPOptions{
		BaseURL: srv.URL, NoCache: true, RPS: 100, Concurrency: 2, MaxRetries: 0,
	})
}

func saveAuthHooks(t *testing.T) {
	t.Helper()
	origStdin, origStderr, origTerm, origPass := authStdin, authStderr, isTermFn, readPassFn
	t.Cleanup(func() {
		authStdin, authStderr, isTermFn, readPassFn = origStdin, origStderr, origTerm, origPass
	})
}

func TestCLILoginTokenInteractive(t *testing.T) {
	cfgDir := t.TempDir()
	t.Setenv("PIK_CONFIG_DIR", cfgDir)
	t.Setenv("PIK_PROFILE", "")
	t.Setenv("PIK_TOKEN", "")
	var meStatus, calls atomic.Int32
	gw := newTokenLoginTestGateway(t, &meStatus, &calls)
	saveAuthHooks(t)

	isTermFn = func() bool { return true }
	var prompt bytes.Buffer
	authStderr = &prompt
	authStdin = strings.NewReader("should-not-be-read\n")
	readPassFn = func() ([]byte, error) { return []byte("Bearer " + cliSocialToken), nil }

	var out bytes.Buffer
	if code := Run(context.Background(), []string{"pik", "login", "--token"}, gw, &out); code != 0 {
		t.Fatalf("login --token exited %d: %s", code, out.String())
	}
	if !strings.Contains(out.String(), "Logged in as socialcli") || !strings.Contains(out.String(), "(mode 0600)") {
		t.Fatalf("unexpected output: %q", out.String())
	}
	if !strings.Contains(prompt.String(), "PIK token (input hidden)") || !strings.Contains(prompt.String(), "Authorization: Bearer") {
		t.Fatalf("prompt missing guidance: %q", prompt.String())
	}
	for _, buf := range []string{out.String(), prompt.String()} {
		if strings.Contains(buf, "cli-social-token") {
			t.Fatalf("token echoed: %q", buf)
		}
	}
	path := filepath.Join(cfgDir, "auth.json")
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("auth.json stat err=%v mode=%v", err, info)
	}
	raw, _ := os.ReadFile(path)
	if !strings.Contains(string(raw), cliSocialToken) || strings.Contains(string(raw), "Bearer ") {
		t.Fatalf("auth.json should hold the bare token")
	}

	// The saved token is used by the next command.
	out.Reset()
	if code := Run(context.Background(), []string{"pik", "auth", "status", "--json"}, gw, &out); code != 0 {
		t.Fatalf("auth status exited %d: %s", code, out.String())
	}
	var st domain.AuthStatus
	if err := json.Unmarshal(out.Bytes(), &st); err != nil || !st.Authenticated || st.Username != "socialcli" {
		t.Fatalf("auth status after token login: %+v err=%v", st, err)
	}
}

func TestCLILoginTokenPipedAndProfile(t *testing.T) {
	cfgDir := t.TempDir()
	t.Setenv("PIK_CONFIG_DIR", cfgDir)
	t.Setenv("PIK_PROFILE", "")
	t.Setenv("PIK_TOKEN", "")
	var meStatus, calls atomic.Int32
	gw := newTokenLoginTestGateway(t, &meStatus, &calls)
	saveAuthHooks(t)

	isTermFn = func() bool { return false }
	readPassFn = func() ([]byte, error) { return nil, errors.New("must not prompt when stdin is piped") }
	var stderr bytes.Buffer
	authStderr = &stderr
	authStdin = strings.NewReader(cliSocialToken + "\r\n")

	var out bytes.Buffer
	if code := Run(context.Background(), []string{"pik", "login", "--token", "--profile", "shop", "--json"}, gw, &out); code != 0 {
		t.Fatalf("piped login --token exited %d: %s", code, out.String())
	}
	var st domain.AuthStatus
	if err := json.Unmarshal(out.Bytes(), &st); err != nil {
		t.Fatalf("decode: %v (%s)", err, out.String())
	}
	want := filepath.Join(cfgDir, "profiles", "shop.json")
	if !st.Authenticated || st.ActiveProfile != "shop" || st.ConfigPath != want {
		t.Fatalf("unexpected status: %+v", st)
	}
	if strings.Contains(out.String(), "cli-social-token") || stderr.Len() != 0 {
		t.Fatalf("piped login must not echo the token or print prompts: out=%q err=%q", out.String(), stderr.String())
	}
	if _, err := os.Stat(filepath.Join(cfgDir, "auth.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("profile login must not touch auth.json, err=%v", err)
	}
	info, err := os.Stat(want)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("profile file stat err=%v mode=%v", err, info)
	}
}

func TestCLILoginTokenErrors(t *testing.T) {
	cfgDir := t.TempDir()
	t.Setenv("PIK_CONFIG_DIR", cfgDir)
	t.Setenv("PIK_PROFILE", "")
	t.Setenv("PIK_TOKEN", "")
	var meStatus, calls atomic.Int32
	gw := newTokenLoginTestGateway(t, &meStatus, &calls)
	saveAuthHooks(t)
	isTermFn = func() bool { return false }
	authStderr = &bytes.Buffer{}

	run := func(stdin, username string) (int, string) {
		t.Helper()
		authStdin = strings.NewReader(stdin)
		var out bytes.Buffer
		cmd := &LoginCmd{Token: true, Username: username, DeviceName: "pik-mcp"}
		if err := cmd.Run(context.Background(), gw, &out); err != nil {
			return 1, out.String() + err.Error()
		}
		return 0, out.String()
	}

	cases := []struct {
		name      string
		stdin     string
		username  string
		meStatus  int
		want      string
		wantCalls bool
	}{
		{name: "empty", stdin: "\n", want: "PIK token is required"},
		{name: "malformed", stdin: "163|has space\n", want: "does not look like a PIK token"},
		{name: "two lines", stdin: "163|a\n163|b\n", want: "more than one line"},
		{name: "too large", stdin: strings.Repeat("a", maxTokenInputBytes+1), want: "larger than"},
		{name: "username conflict", stdin: cliSocialToken, username: "x", want: "cannot be used together"},
		{name: "expired", stdin: "163|expired-secret\n", want: "copy a fresh token", wantCalls: true},
		{name: "blocked", stdin: cliSocialToken, meStatus: 403, want: "blocked or suspended", wantCalls: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			meStatus.Store(int32(tc.meStatus))
			calls.Store(0)
			code, out := run(tc.stdin, tc.username)
			if code == 0 {
				t.Fatalf("expected failure, got exit 0: %s", out)
			}
			if !strings.Contains(out, tc.want) {
				t.Fatalf("output missing %q:\n%s", tc.want, out)
			}
			if strings.Contains(out, "expired-secret") || strings.Contains(out, "cli-social-token") {
				t.Fatalf("error output echoes the token:\n%s", out)
			}
			if !tc.wantCalls && calls.Load() != 0 {
				t.Fatalf("expected no HTTP call, got %d", calls.Load())
			}
			if _, err := os.Stat(filepath.Join(cfgDir, "auth.json")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("failed login must not write auth.json, err=%v", err)
			}
		})
	}
}
