package pik

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/sync/singleflight"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
)

const (
	defaultDeviceName  = "pik-mcp"
	DefaultProfileName = "default"
)

// ValidateProfileName normalizes and validates an auth profile name.
// Empty or "default" maps to DefaultProfileName; named profiles must be
// safe path-segment identifiers.
func ValidateProfileName(name string) (string, error) {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" || trimmed == DefaultProfileName {
		return DefaultProfileName, nil
	}
	if len(trimmed) > 64 || strings.Contains(trimmed, "..") {
		return "", fmt.Errorf("invalid profile name %q: must be 1-64 chars without '..'", name)
	}
	for i := 0; i < len(trimmed); i++ {
		ch := trimmed[i]
		isAlphaNum := (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9')
		if i == 0 && !isAlphaNum {
			return "", fmt.Errorf("invalid profile name %q: must start with an alphanumeric character", name)
		}
		if !isAlphaNum && ch != '-' && ch != '_' && ch != '.' {
			return "", fmt.Errorf("invalid profile name %q: allowed characters are letters, digits, '.', '_', '-'", name)
		}
	}
	return trimmed, nil
}

type storedAuth struct {
	Token    string    `json:"token"`
	Username string    `json:"username,omitempty"`
	SavedAt  time.Time `json:"saved_at"`
}

type resolvedCreds struct {
	source      domain.AuthSource
	bearer      string
	clientID    string
	clientToken string
	username    string
	savedAt     *time.Time
}

func (r resolvedCreds) isEmpty() bool {
	return r.bearer == "" && (r.clientID == "" || r.clientToken == "")
}

func (r resolvedCreds) applyHeaders(req *http.Request) {
	if r.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+r.bearer)
		return
	}
	if r.clientID != "" && r.clientToken != "" {
		req.Header.Set("OLX-CLIENT-ID", r.clientID)
		req.Header.Set("OLX-CLIENT-TOKEN", r.clientToken)
	}
}

type authState struct {
	mu              sync.RWMutex
	profileExplicit bool
	profile         string
	memToken        string
	memSource       domain.AuthSource
	memUsername     string
	memSavedAt      *time.Time
	sf              singleflight.Group
}

func newAuthState() *authState {
	return &authState{memSource: domain.AuthSourceNone}
}

func (s *authState) activeProfileName() (string, error) {
	s.mu.RLock()
	explicit := s.profileExplicit
	profile := s.profile
	s.mu.RUnlock()
	if explicit {
		return ValidateProfileName(profile)
	}
	return ValidateProfileName(os.Getenv("PIK_PROFILE"))
}

func configDir() (string, error) {
	if dir := strings.TrimSpace(os.Getenv("PIK_CONFIG_DIR")); dir != "" {
		return dir, nil
	}
	if dir := strings.TrimSpace(os.Getenv("PIK_MCP_CONFIG_DIR")); dir != "" {
		return dir, nil
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("resolve config directory: %w", err)
	}
	return filepath.Join(base, "pik"), nil
}

func authFilePathForProfile(profile string) (path string, resolved string, err error) {
	resolved, err = ValidateProfileName(profile)
	if err != nil {
		return "", "", err
	}
	dir, err := configDir()
	if err != nil {
		return "", resolved, err
	}
	if resolved == DefaultProfileName {
		return filepath.Join(dir, "auth.json"), resolved, nil
	}
	return filepath.Join(dir, "profiles", resolved+".json"), resolved, nil
}

func (c *Client) authFilePath() (path string, profile string, err error) {
	profile, err = c.auth.activeProfileName()
	if err != nil {
		return "", "", err
	}
	return authFilePathForProfile(profile)
}

// SetProfile implements port.ProfileConfigurable. Passing an empty string clears
// any explicit profile override and falls back to PIK_PROFILE / "default".
func (c *Client) SetProfile(profile string) error {
	trimmed := strings.TrimSpace(profile)
	var normalized string
	if trimmed != "" {
		var err error
		normalized, err = ValidateProfileName(trimmed)
		if err != nil {
			return err
		}
	}

	c.auth.mu.Lock()
	defer c.auth.mu.Unlock()
	prev := c.auth.profile
	if !c.auth.profileExplicit {
		if envProf, err := ValidateProfileName(os.Getenv("PIK_PROFILE")); err == nil {
			prev = envProf
		} else {
			prev = DefaultProfileName
		}
	}
	var next string
	if trimmed == "" {
		c.auth.profileExplicit = false
		c.auth.profile = ""
		if envProf, err := ValidateProfileName(os.Getenv("PIK_PROFILE")); err == nil {
			next = envProf
		} else {
			next = DefaultProfileName
		}
	} else {
		c.auth.profileExplicit = true
		c.auth.profile = normalized
		next = normalized
	}
	if prev != next {
		c.auth.memToken = ""
		c.auth.memSource = domain.AuthSourceNone
		c.auth.memUsername = ""
		c.auth.memSavedAt = nil
	}
	return nil
}

// ListProfiles implements port.PikProfileGateway.
func (c *Client) ListProfiles() ([]domain.AuthProfileInfo, error) {
	dir, err := configDir()
	if err != nil {
		return nil, err
	}
	active, err := c.auth.activeProfileName()
	if err != nil {
		active = DefaultProfileName
	}

	var out []domain.AuthProfileInfo
	defaultPath := filepath.Join(dir, "auth.json")
	if a, ok, err := readAuthFile(defaultPath); err == nil && ok {
		saved := a.SavedAt
		out = append(out, domain.AuthProfileInfo{
			Name:       DefaultProfileName,
			Active:     active == DefaultProfileName,
			Username:   a.Username,
			ConfigPath: defaultPath,
			SavedAt:    &saved,
		})
	}

	profDir := filepath.Join(dir, "profiles")
	entries, err := os.ReadDir(profDir)
	if err == nil {
		var names []string
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
				continue
			}
			name := strings.TrimSuffix(entry.Name(), ".json")
			if _, vErr := ValidateProfileName(name); vErr != nil || name == DefaultProfileName {
				continue
			}
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			p := filepath.Join(profDir, name+".json")
			a, ok, rErr := readAuthFile(p)
			if rErr != nil || !ok {
				continue
			}
			saved := a.SavedAt
			out = append(out, domain.AuthProfileInfo{
				Name:       name,
				Active:     active == name,
				Username:   a.Username,
				ConfigPath: p,
				SavedAt:    &saved,
			})
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read profiles directory %s: %w", profDir, err)
	}
	return out, nil
}

func readAuthFile(path string) (storedAuth, bool, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return storedAuth{}, false, nil
	}
	if err != nil {
		return storedAuth{}, false, fmt.Errorf("read auth file %s: %w", path, err)
	}
	var a storedAuth
	if err := json.Unmarshal(raw, &a); err != nil {
		return storedAuth{}, false, fmt.Errorf("parse auth file %s: %w", path, err)
	}
	a.Token = strings.TrimSpace(a.Token)
	if a.Token == "" {
		return storedAuth{}, false, nil
	}
	return a, true, nil
}

func writeAuthFile(path string, a storedAuth) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create auth directory %s: %w", dir, err)
	}
	raw, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return fmt.Errorf("encode auth file: %w", err)
	}
	raw = append(raw, '\n')

	tmp, err := os.CreateTemp(dir, ".auth-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp auth file: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("chmod temp auth file: %w", err)
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("write temp auth file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return fmt.Errorf("close temp auth file: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		cleanup()
		return fmt.Errorf("replace auth file %s: %w", path, err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return fmt.Errorf("chmod auth file %s: %w", path, err)
	}
	return nil
}

func removeAuthFile(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove auth file %s: %w", path, err)
	}
	return nil
}

func (s *authState) setMemory(token string, source domain.AuthSource, username string, savedAt *time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.memToken = token
	s.memSource = source
	s.memUsername = username
	s.memSavedAt = savedAt
}

func (s *authState) snapshot() (token string, source domain.AuthSource, username string, savedAt *time.Time) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.memToken, s.memSource, s.memUsername, s.memSavedAt
}

func (s *authState) clear() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.memToken = ""
	s.memSource = domain.AuthSourceNone
	s.memUsername = ""
	s.memSavedAt = nil
}

// ExchangeCredentials implements port.PikCredentialExchanger. It exchanges
// username/password for a PIK bearer token and profile without mutating
// global client auth state or writing auth.json.
func (c *Client) ExchangeCredentials(ctx context.Context, username, password, deviceName string) (string, domain.UserProfile, error) {
	username = strings.TrimSpace(username)
	if username == "" {
		return "", domain.UserProfile{}, fmt.Errorf("username is required")
	}
	if password == "" {
		return "", domain.UserProfile{}, fmt.Errorf("password is required")
	}
	if strings.TrimSpace(deviceName) == "" {
		deviceName = defaultDeviceName
	}

	res, err := c.exchangeCredentials(ctx, username, password, deviceName)
	if err != nil {
		return "", domain.UserProfile{}, err
	}

	var profile domain.UserProfile
	if res.User != nil {
		profile = res.User.toDomain()
	}
	if strings.TrimSpace(profile.Username) == "" {
		profile.Username = username
	}
	return res.Token, profile, nil
}

// VerifyToken implements port.PikTokenVerifier. It validates a PIK bearer
// token directly against GET /me without mutating global client auth state or
// writing auth.json. An optional leading "Bearer " prefix is stripped.
func (c *Client) VerifyToken(ctx context.Context, token string) (domain.UserProfile, error) {
	token = strings.TrimSpace(token)
	if len(token) >= 7 && strings.EqualFold(token[:7], "bearer ") {
		token = strings.TrimSpace(token[7:])
	}
	if token == "" {
		return domain.UserProfile{}, fmt.Errorf("token is required")
	}

	body, err := c.doWithRetries(ctx, http.MethodGet, c.baseURL()+"/me", nil, resolvedCreds{
		source: domain.AuthSourceMemory,
		bearer: token,
	})
	if err != nil {
		return domain.UserProfile{}, err
	}
	return decodeUserProfile(body)
}

// Login implements port.PikAuthGateway.
func (c *Client) Login(ctx context.Context, username, password, deviceName string) (domain.AuthStatus, error) {
	username = strings.TrimSpace(username)
	if username == "" {
		return domain.AuthStatus{}, fmt.Errorf("username is required")
	}
	if password == "" {
		return domain.AuthStatus{}, fmt.Errorf("password is required")
	}
	if strings.TrimSpace(deviceName) == "" {
		deviceName = defaultDeviceName
	}

	res, err := c.exchangeCredentials(ctx, username, password, deviceName)
	if err != nil {
		return domain.AuthStatus{}, err
	}

	resolvedUser := username
	var profile *domain.UserProfile
	if res.User != nil {
		p := res.User.toDomain()
		profile = &p
		if strings.TrimSpace(p.Username) != "" {
			resolvedUser = p.Username
		}
	}

	now := time.Now().UTC()
	path, activeProfile, err := c.authFilePath()
	if err != nil {
		return domain.AuthStatus{}, err
	}
	if err := writeAuthFile(path, storedAuth{
		Token:    res.Token,
		Username: resolvedUser,
		SavedAt:  now,
	}); err != nil {
		return domain.AuthStatus{}, err
	}
	c.auth.setMemory(res.Token, domain.AuthSourceMemory, resolvedUser, &now)

	return domain.AuthStatus{
		Authenticated: true,
		Source:        domain.AuthSourceMemory,
		ActiveProfile: activeProfile,
		Username:      resolvedUser,
		ConfigPath:    path,
		SavedAt:       &now,
		Profile:       profile,
	}, nil
}

// LoginWithToken implements port.PikTokenLoginGateway. The token is verified
// with GET /me first (nothing is written when PIK rejects it), then saved to
// the active profile's auth.json (0600) and used for the rest of the process.
// An optional leading "Bearer " prefix is stripped by VerifyToken; the stored
// value is the bare token so later requests send exactly one prefix.
func (c *Client) LoginWithToken(ctx context.Context, token string) (domain.AuthStatus, error) {
	token = strings.TrimSpace(token)
	if len(token) >= 7 && strings.EqualFold(token[:7], "bearer ") {
		token = strings.TrimSpace(token[7:])
	}
	if token == "" || strings.EqualFold(token, "bearer") {
		return domain.AuthStatus{}, fmt.Errorf("token is required")
	}
	profile, err := c.VerifyToken(ctx, token)
	if err != nil {
		return domain.AuthStatus{}, fmt.Errorf("verify token: %w", err)
	}
	if profile.ID <= 0 && strings.TrimSpace(profile.Username) == "" {
		return domain.AuthStatus{}, fmt.Errorf("verify token: GET /me returned no account profile")
	}

	resolvedUser := strings.TrimSpace(profile.Username)
	now := time.Now().UTC()
	path, activeProfile, err := c.authFilePath()
	if err != nil {
		return domain.AuthStatus{}, err
	}
	if err := writeAuthFile(path, storedAuth{
		Token:    token,
		Username: resolvedUser,
		SavedAt:  now,
	}); err != nil {
		return domain.AuthStatus{}, err
	}
	c.auth.setMemory(token, domain.AuthSourceMemory, resolvedUser, &now)

	return domain.AuthStatus{
		Authenticated: true,
		Source:        domain.AuthSourceMemory,
		ActiveProfile: activeProfile,
		Username:      resolvedUser,
		ConfigPath:    path,
		SavedAt:       &now,
		Profile:       &profile,
	}, nil
}

// Logout implements port.PikAuthGateway.
func (c *Client) Logout(ctx context.Context) error {
	_ = ctx
	c.auth.clear()
	path, _, err := c.authFilePath()
	if err != nil {
		return err
	}
	return removeAuthFile(path)
}

// AuthStatus implements port.PikAuthGateway.
func (c *Client) AuthStatus(ctx context.Context, verify bool) (domain.AuthStatus, error) {
	if reqAuth, ok := port.RequestAuthFromContext(ctx); ok && reqAuth.Strict {
		status := domain.AuthStatus{
			Source:   domain.AuthSourceNone,
			Username: strings.TrimSpace(reqAuth.Username),
		}
		if strings.TrimSpace(reqAuth.BearerToken) == "" {
			return status, nil
		}
		status.Source = domain.AuthSourceMemory
		if !verify {
			status.Authenticated = true
			return status, nil
		}
		profile, err := c.meWithOptions(ctx, false)
		if err != nil {
			status.Error = err.Error()
			return status, err
		}
		status.Authenticated = true
		status.Profile = &profile
		if profile.Username != "" {
			status.Username = profile.Username
		}
		return status, nil
	}

	activeProfile, profErr := c.auth.activeProfileName()
	if profErr != nil {
		return domain.AuthStatus{
			Source: domain.AuthSourceNone,
			Error:  profErr.Error(),
		}, profErr
	}
	path, _, pathErr := authFilePathForProfile(activeProfile)
	status := domain.AuthStatus{
		Source:        domain.AuthSourceNone,
		ActiveProfile: activeProfile,
		ConfigPath:    path,
	}

	creds, err := c.inspectCreds(path, pathErr)
	if err != nil {
		status.Error = err.Error()
		return status, err
	}
	status.Source = creds.source
	status.Username = creds.username
	status.SavedAt = creds.savedAt

	if creds.source == domain.AuthSourceNone {
		return status, nil
	}
	if !verify {
		status.Authenticated = true
		return status, nil
	}

	// Verify live against GET /me without interactive elicitation.
	profile, err := c.meWithOptions(ctx, false)
	if err != nil {
		status.Error = err.Error()
		return status, err
	}
	status.Authenticated = true
	status.Profile = &profile
	if profile.Username != "" {
		status.Username = profile.Username
	}
	// Refresh source snapshot in case AuthSourceEnvCreds exchanged a token.
	_, src, uname, savedAt := c.auth.snapshot()
	if src != domain.AuthSourceNone {
		status.Source = src
		if uname != "" && status.Username == "" {
			status.Username = uname
		}
		if savedAt != nil {
			status.SavedAt = savedAt
		}
	}
	return status, nil
}

// Me implements port.PikAuthGateway.
func (c *Client) Me(ctx context.Context) (domain.UserProfile, error) {
	return c.meWithOptions(ctx, true)
}

func (c *Client) meWithOptions(ctx context.Context, allowElicit bool) (domain.UserProfile, error) {
	body, err := c.doAuthed(ctx, http.MethodGet, c.baseURL()+"/me", nil, true, allowElicit)
	if err != nil {
		return domain.UserProfile{}, err
	}
	return decodeUserProfile(body)
}

// inspectCreds reports the highest-precedence configured credential without
// performing network calls or elicitation.
func (c *Client) inspectCreds(path string, pathErr error) (resolvedCreds, error) {
	memTok, memSrc, memUser, memSaved := c.auth.snapshot()
	if memTok != "" && (memSrc == domain.AuthSourceMemory || memSrc == domain.AuthSourceEnvCreds) {
		return resolvedCreds{
			source:   memSrc,
			bearer:   memTok,
			username: memUser,
			savedAt:  memSaved,
		}, nil
	}

	if tok := strings.TrimSpace(os.Getenv("PIK_TOKEN")); tok != "" {
		return resolvedCreds{source: domain.AuthSourceEnvToken, bearer: tok}, nil
	}

	if pathErr == nil && path != "" {
		if a, ok, err := readAuthFile(path); err != nil {
			return resolvedCreds{}, err
		} else if ok {
			saved := a.SavedAt
			return resolvedCreds{
				source:   domain.AuthSourceFile,
				bearer:   a.Token,
				username: a.Username,
				savedAt:  &saved,
			}, nil
		}
	}

	if u, p := strings.TrimSpace(os.Getenv("PIK_USERNAME")), os.Getenv("PIK_PASSWORD"); u != "" && p != "" {
		return resolvedCreds{source: domain.AuthSourceEnvCreds, username: u}, nil
	}

	if id, tok := strings.TrimSpace(os.Getenv("PIK_CLIENT_ID")), strings.TrimSpace(os.Getenv("PIK_CLIENT_TOKEN")); id != "" && tok != "" {
		return resolvedCreds{source: domain.AuthSourceLegacy, clientID: id, clientToken: tok}, nil
	}

	return resolvedCreds{source: domain.AuthSourceNone}, nil
}

// resolveCreds resolves credentials according to the strict precedence order:
// 1. In-memory token (runtime login / env login)
// 2. PIK_TOKEN env var
// 3. auth.json on disk (re-read lazily while no runtime token is held)
// 4. PIK_USERNAME + PIK_PASSWORD env vars -> single-flight POST /auth/login (in-memory only)
// 5. Legacy PIK_CLIENT_ID + PIK_CLIENT_TOKEN env headers
// 6. MCP elicitation (when allowElicit is true and ctx has an ElicitorFunc)
func (c *Client) resolveCreds(ctx context.Context, allowEnvLogin, allowElicit bool) (resolvedCreds, error) {
	if reqAuth, ok := port.RequestAuthFromContext(ctx); ok && reqAuth.Strict {
		tok := strings.TrimSpace(reqAuth.BearerToken)
		if tok != "" {
			return resolvedCreds{
				source:   domain.AuthSourceMemory,
				bearer:   tok,
				username: strings.TrimSpace(reqAuth.Username),
			}, nil
		}
		return resolvedCreds{source: domain.AuthSourceNone}, &port.APIError{
			Status:  http.StatusUnauthorized,
			Message: "PIK session missing or expired for this user; re-authorize via OAuth to sign in again",
			Err:     port.ErrUnauthorized,
		}
	}

	memTok, memSrc, memUser, memSaved := c.auth.snapshot()
	if memTok != "" && (memSrc == domain.AuthSourceMemory || memSrc == domain.AuthSourceEnvCreds) {
		return resolvedCreds{
			source:   memSrc,
			bearer:   memTok,
			username: memUser,
			savedAt:  memSaved,
		}, nil
	}

	if tok := strings.TrimSpace(os.Getenv("PIK_TOKEN")); tok != "" {
		return resolvedCreds{source: domain.AuthSourceEnvToken, bearer: tok}, nil
	}

	path, activeProfile, pathErr := c.authFilePath()
	if pathErr == nil && path != "" {
		a, ok, err := readAuthFile(path)
		if err != nil {
			return resolvedCreds{}, err
		}
		if ok {
			saved := a.SavedAt
			c.auth.setMemory(a.Token, domain.AuthSourceFile, a.Username, &saved)
			return resolvedCreds{
				source:   domain.AuthSourceFile,
				bearer:   a.Token,
				username: a.Username,
				savedAt:  &saved,
			}, nil
		}
		// auth.json / profile file was removed externally (e.g. `pik logout` in another terminal).
		if memSrc == domain.AuthSourceFile {
			c.auth.clear()
		}
	}

	if allowEnvLogin {
		if u, p := strings.TrimSpace(os.Getenv("PIK_USERNAME")), os.Getenv("PIK_PASSWORD"); u != "" && p != "" {
			return c.singleFlightEnvLogin(ctx, u, p, activeProfile)
		}
	}

	if id, tok := strings.TrimSpace(os.Getenv("PIK_CLIENT_ID")), strings.TrimSpace(os.Getenv("PIK_CLIENT_TOKEN")); id != "" && tok != "" {
		return resolvedCreds{source: domain.AuthSourceLegacy, clientID: id, clientToken: tok}, nil
	}

	if allowElicit {
		if elicit, ok := port.ElicitorFromContext(ctx); ok {
			return c.singleFlightElicitLogin(ctx, elicit, activeProfile)
		}
	}

	return resolvedCreds{source: domain.AuthSourceNone}, &port.APIError{
		Status:  http.StatusUnauthorized,
		Message: "not logged in; run `pik login` (no MCP restart required) or set PIK_TOKEN / PIK_USERNAME + PIK_PASSWORD",
		Err:     port.ErrUnauthorized,
	}
}

func (c *Client) singleFlightEnvLogin(ctx context.Context, username, password, profile string) (resolvedCreds, error) {
	v, err, _ := c.auth.sf.Do("login:env:"+profile, func() (any, error) {
		// Another caller may have completed env login right before we entered.
		if tok, src, uname, saved := c.auth.snapshot(); tok != "" && src == domain.AuthSourceEnvCreds {
			return resolvedCreds{source: src, bearer: tok, username: uname, savedAt: saved}, nil
		}
		res, err := c.exchangeCredentials(ctx, username, password, defaultDeviceName)
		if err != nil {
			return resolvedCreds{}, err
		}
		resolvedUser := username
		if res.User != nil && strings.TrimSpace(res.User.Username) != "" {
			resolvedUser = res.User.Username
		}
		// Env-var login stays strictly in memory and never overwrites auth.json.
		c.auth.setMemory(res.Token, domain.AuthSourceEnvCreds, resolvedUser, nil)
		return resolvedCreds{
			source:   domain.AuthSourceEnvCreds,
			bearer:   res.Token,
			username: resolvedUser,
		}, nil
	})
	if err != nil {
		return resolvedCreds{}, err
	}
	return v.(resolvedCreds), nil
}

func (c *Client) singleFlightElicitLogin(ctx context.Context, elicit port.ElicitorFunc, profile string) (resolvedCreds, error) {
	v, err, _ := c.auth.sf.Do("login:elicit:"+profile, func() (any, error) {
		// Re-check disk/memory in case a parallel caller or another terminal logged in.
		if tok, src, uname, saved := c.auth.snapshot(); tok != "" && (src == domain.AuthSourceMemory || src == domain.AuthSourceEnvCreds) {
			return resolvedCreds{source: src, bearer: tok, username: uname, savedAt: saved}, nil
		}
		creds, err := elicit(ctx, "Sign in to PIK to access your account.")
		if err != nil {
			return resolvedCreds{}, err
		}
		res, err := c.exchangeCredentials(ctx, strings.TrimSpace(creds.Username), creds.Password, defaultDeviceName)
		if err != nil {
			return resolvedCreds{}, err
		}
		resolvedUser := strings.TrimSpace(creds.Username)
		if res.User != nil && strings.TrimSpace(res.User.Username) != "" {
			resolvedUser = res.User.Username
		}
		now := time.Now().UTC()
		path, _, pathErr := c.authFilePath()
		if pathErr == nil && path != "" {
			if err := writeAuthFile(path, storedAuth{
				Token:    res.Token,
				Username: resolvedUser,
				SavedAt:  now,
			}); err != nil {
				return resolvedCreds{}, err
			}
		}
		c.auth.setMemory(res.Token, domain.AuthSourceMemory, resolvedUser, &now)
		return resolvedCreds{
			source:   domain.AuthSourceMemory,
			bearer:   res.Token,
			username: resolvedUser,
			savedAt:  &now,
		}, nil
	})
	if err != nil {
		return resolvedCreds{}, err
	}
	return v.(resolvedCreds), nil
}

// renewOn401 attempts at most one credential renewal after an HTTP 401:
// 1. Reuse a newer in-memory token updated by a parallel request.
// 2. Re-read auth.json in case `pik login` ran in another terminal.
// 3. Re-authenticate via single-flight env login or MCP elicitation.
// Rejected tokens are intentionally preserved on failure so subsequent calls
// do not misreport "not logged in".
func (c *Client) renewOn401(ctx context.Context, sent resolvedCreds, allowElicit bool) (resolvedCreds, bool, error) {
	if reqAuth, ok := port.RequestAuthFromContext(ctx); ok && reqAuth.Strict {
		// Per-user OAuth sessions must never renew from or leak host credentials.
		if reqAuth.Renew == nil {
			return resolvedCreds{}, false, nil
		}
		newTok, err := reqAuth.Renew(ctx, sent.bearer)
		if err != nil {
			return resolvedCreds{}, false, err
		}
		newTok = strings.TrimSpace(newTok)
		if newTok == "" {
			return resolvedCreds{}, false, nil
		}
		return resolvedCreds{
			source:   domain.AuthSourceMemory,
			bearer:   newTok,
			username: strings.TrimSpace(reqAuth.Username),
		}, true, nil
	}

	// 1. Parallel request already rotated the in-memory token.
	memTok, memSrc, memUser, memSaved := c.auth.snapshot()
	if memTok != "" && sent.bearer != "" && memTok != sent.bearer {
		return resolvedCreds{source: memSrc, bearer: memTok, username: memUser, savedAt: memSaved}, true, nil
	}

	path, activeProfile, pathErr := c.authFilePath()

	// 2. Re-read auth.json / profile file if running from disk or runtime login (not env override).
	if (sent.source == domain.AuthSourceFile || sent.source == domain.AuthSourceMemory) && pathErr == nil && path != "" {
		if a, ok, err := readAuthFile(path); err == nil && ok && a.Token != sent.bearer {
			saved := a.SavedAt
			c.auth.setMemory(a.Token, domain.AuthSourceFile, a.Username, &saved)
			return resolvedCreds{
				source:   domain.AuthSourceFile,
				bearer:   a.Token,
				username: a.Username,
				savedAt:  &saved,
			}, true, nil
		}
	}

	// 3. Re-authenticate via single-flight env credentials or MCP elicitation.
	if u, p := strings.TrimSpace(os.Getenv("PIK_USERNAME")), os.Getenv("PIK_PASSWORD"); u != "" && p != "" && sent.source != domain.AuthSourceEnvToken {
		v, err, _ := c.auth.sf.Do("renew:env:"+activeProfile, func() (any, error) {
			if curTok, curSrc, curUser, curSaved := c.auth.snapshot(); curTok != "" && curTok != sent.bearer {
				return resolvedCreds{source: curSrc, bearer: curTok, username: curUser, savedAt: curSaved}, nil
			}
			res, err := c.exchangeCredentials(ctx, u, p, defaultDeviceName)
			if err != nil {
				return resolvedCreds{}, err
			}
			resolvedUser := u
			if res.User != nil && strings.TrimSpace(res.User.Username) != "" {
				resolvedUser = res.User.Username
			}
			c.auth.setMemory(res.Token, domain.AuthSourceEnvCreds, resolvedUser, nil)
			return resolvedCreds{source: domain.AuthSourceEnvCreds, bearer: res.Token, username: resolvedUser}, nil
		})
		if err != nil {
			return resolvedCreds{}, false, err
		}
		return v.(resolvedCreds), true, nil
	}

	if allowElicit && sent.source != domain.AuthSourceEnvToken && sent.source != domain.AuthSourceLegacy {
		if elicit, ok := port.ElicitorFromContext(ctx); ok {
			v, err, _ := c.auth.sf.Do("renew:elicit:"+activeProfile, func() (any, error) {
				if curTok, curSrc, curUser, curSaved := c.auth.snapshot(); curTok != "" && curTok != sent.bearer {
					return resolvedCreds{source: curSrc, bearer: curTok, username: curUser, savedAt: curSaved}, nil
				}
				creds, err := elicit(ctx, "Your PIK session expired or was rejected. Please sign in again.")
				if err != nil {
					return resolvedCreds{}, err
				}
				res, err := c.exchangeCredentials(ctx, strings.TrimSpace(creds.Username), creds.Password, defaultDeviceName)
				if err != nil {
					return resolvedCreds{}, err
				}
				resolvedUser := strings.TrimSpace(creds.Username)
				if res.User != nil && strings.TrimSpace(res.User.Username) != "" {
					resolvedUser = res.User.Username
				}
				now := time.Now().UTC()
				if p, _, pErr := c.authFilePath(); pErr == nil && p != "" {
					if err := writeAuthFile(p, storedAuth{
						Token:    res.Token,
						Username: resolvedUser,
						SavedAt:  now,
					}); err != nil {
						return resolvedCreds{}, err
					}
				}
				c.auth.setMemory(res.Token, domain.AuthSourceMemory, resolvedUser, &now)
				return resolvedCreds{source: domain.AuthSourceMemory, bearer: res.Token, username: resolvedUser, savedAt: &now}, nil
			})
			if err != nil {
				return resolvedCreds{}, false, err
			}
			return v.(resolvedCreds), true, nil
		}
	}

	return resolvedCreds{}, false, nil
}

func (c *Client) exchangeCredentials(ctx context.Context, username, password, deviceName string) (loginResponse, error) {
	payload, err := json.Marshal(loginRequest{
		Username:   username,
		Password:   password,
		DeviceName: deviceName,
	})
	if err != nil {
		return loginResponse{}, fmt.Errorf("encode login request: %w", err)
	}

	endpoint := c.baseURL() + "/auth/login"
	body, err := c.doWithRetries(ctx, http.MethodPost, endpoint, payload, resolvedCreds{})
	if err != nil {
		return loginResponse{}, err
	}

	var resp loginResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return loginResponse{}, fmt.Errorf("decode login response: %w", err)
	}
	if strings.TrimSpace(resp.Token) == "" {
		resp.Token = strings.TrimSpace(resp.AccessToken)
	}
	if resp.Token == "" {
		return loginResponse{}, fmt.Errorf("PIK login response did not include a token")
	}
	return resp, nil
}

// extractErrorSnippet parses a bounded JSON message or falls back to trimmed raw text.
func extractErrorSnippet(body []byte) string {
	const maxLen = 512
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return ""
	}
	var obj struct {
		Message string `json:"message"`
		Error   string `json:"error"`
	}
	if json.Unmarshal(trimmed, &obj) == nil {
		msg := strings.TrimSpace(obj.Message)
		if msg == "" {
			msg = strings.TrimSpace(obj.Error)
		}
		if msg != "" {
			return truncateUTF8(msg, maxLen)
		}
	}
	return truncateUTF8(strings.Join(strings.Fields(string(trimmed)), " "), maxLen)
}

// truncateUTF8 shortens s to at most maxBytes bytes (plus an ellipsis) without
// splitting a multi-byte rune such as "č" or "ž", which would otherwise leave
// invalid UTF-8 in error messages and JSON output.
func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

func readBoundedSnippet(r io.Reader) string {
	data, err := io.ReadAll(io.LimitReader(r, 4096))
	if err != nil {
		return ""
	}
	return extractErrorSnippet(data)
}
