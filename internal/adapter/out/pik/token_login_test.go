package pik

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
)

func TestLoginWithToken(t *testing.T) {
	cfgDir := t.TempDir()
	t.Setenv("PIK_CONFIG_DIR", cfgDir)
	t.Setenv("PIK_TOKEN", "")
	t.Setenv("PIK_USERNAME", "")
	t.Setenv("PIK_PASSWORD", "")

	var calls atomic.Int32
	var noProfile atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/me" || r.Method != http.MethodGet {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "Bearer 163|social-token" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"message":"Unauthenticated."}`))
			return
		}
		if noProfile.Load() {
			_, _ = w.Write([]byte(`{"user":{}}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"user": map[string]any{"id": 77, "username": "socialuser", "email": "social@example.com"},
		})
	}))
	defer srv.Close()

	c := newTestClient(srv.URL)
	ctx := context.Background()
	defaultPath := filepath.Join(cfgDir, "auth.json")

	// Empty token fails before any HTTP call.
	if _, err := c.LoginWithToken(ctx, " Bearer  "); err == nil {
		t.Fatal("expected error for empty token")
	}
	if calls.Load() != 0 {
		t.Fatalf("empty token hit the server %d times", calls.Load())
	}

	// A rejected token writes nothing and keeps memory state empty.
	if _, err := c.LoginWithToken(ctx, "163|expired"); !errors.Is(err, port.ErrUnauthorized) {
		t.Fatalf("rejected token: err=%v, want ErrUnauthorized", err)
	}
	if _, err := os.Stat(defaultPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("rejected token must not create auth.json, stat err=%v", err)
	}
	if tok, _, _, _ := c.auth.snapshot(); tok != "" {
		t.Fatalf("rejected token set in-memory auth: %q", tok)
	}

	// A /me response without an account is not accepted.
	noProfile.Store(true)
	if _, err := c.LoginWithToken(ctx, "163|social-token"); err == nil {
		t.Fatal("expected error when GET /me returns no profile")
	}
	if _, err := os.Stat(defaultPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("empty profile must not create auth.json, stat err=%v", err)
	}
	noProfile.Store(false)

	// A valid token (with Bearer prefix) is saved bare to auth.json, 0600.
	st, err := c.LoginWithToken(ctx, "Bearer 163|social-token")
	if err != nil {
		t.Fatalf("LoginWithToken(valid): %v", err)
	}
	if !st.Authenticated || st.Username != "socialuser" || st.ConfigPath != defaultPath || st.Profile == nil || st.Profile.ID != 77 {
		t.Fatalf("unexpected status: %+v", st)
	}
	if st.SavedAt == nil || st.SavedAt.Location().String() != "UTC" {
		t.Fatalf("saved_at must be UTC, got %v", st.SavedAt)
	}
	info, err := os.Stat(defaultPath)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("auth.json stat err=%v mode=%v", err, info)
	}
	stored, ok, err := readAuthFile(defaultPath)
	if err != nil || !ok || stored.Token != "163|social-token" || stored.Username != "socialuser" {
		t.Fatalf("stored auth = %+v ok=%v err=%v", stored, ok, err)
	}
	if tok, _, _, _ := c.auth.snapshot(); tok != "163|social-token" {
		t.Fatalf("in-memory token = %q", tok)
	}
	me, err := c.Me(ctx)
	if err != nil || me.ID != 77 {
		t.Fatalf("Me after token login: %+v err=%v", me, err)
	}

	// A named profile gets its own file and leaves auth.json alone.
	c2 := newTestClient(srv.URL)
	if err := c2.SetProfile("shop"); err != nil {
		t.Fatalf("SetProfile: %v", err)
	}
	st2, err := c2.LoginWithToken(ctx, "163|social-token")
	if err != nil {
		t.Fatalf("profile LoginWithToken: %v", err)
	}
	wantProfilePath := filepath.Join(cfgDir, "profiles", "shop.json")
	if st2.ActiveProfile != "shop" || st2.ConfigPath != wantProfilePath {
		t.Fatalf("profile status: %+v", st2)
	}
	info, err = os.Stat(wantProfilePath)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("profile file stat err=%v mode=%v", err, info)
	}
}
