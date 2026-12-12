package mcp

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
)

// McpCmd serves the MCP protocol. Default transport is stdio (takes over
// stdin/stdout — nothing else may write to stdout while it runs). With
// --http it serves streamable HTTP, e.g. behind a tunnel for web clients.
type McpCmd struct {
	HTTP         string `name:"http" help:"Serve streamable HTTP on this address (e.g. :8080) instead of stdio."`
	Tunnel       bool   `name:"tunnel" help:"Expose --http via a cloudflared quick tunnel (requires cloudflared in PATH)."`
	PublicURL    string `name:"public-url" env:"PIK_MCP_PUBLIC_URL" help:"External base URL (e.g. https://mcp.example.com) used as the OAuth issuer when running behind a named tunnel or reverse proxy."`
	Token        string `name:"token" help:"Require this token on HTTP requests via Authorization: Bearer <token> or X-MCP-Token. With --oauth it gates the consent page instead."`
	BearerToken   string `name:"bearer-token" env:"PIK_MCP_BEARER_TOKEN" help:"Optional static bearer token accepted alongside --oauth (via Authorization: Bearer <token> or X-MCP-Token) for clients without interactive OAuth."`
	CredentialKey string `name:"credential-key" env:"PIK_MCP_CREDENTIAL_KEY" help:"Optional encryption key for saved OAuth user credentials (auto-generated in data dir if unset)."`
	OAuth         bool   `name:"oauth" help:"Enable OAuth 2.0 (authorization code + PKCE) for --http; each user signs in with their own PIK account in the browser."`
	EnableWrites bool   `name:"enable-writes" help:"Expose seller write/mutation tools (listing CRUD, images, discounts, sponsorship). Also enabled by PIK_MCP_ENABLE_WRITES=1."`

	WatchInterval             time.Duration `name:"watch-interval" env:"PIK_MCP_WATCH_INTERVAL" help:"With --http --oauth, run every user's saved watches on this interval (minimum 5m, e.g. 15m) and deliver their webhook alerts. Off by default."`
	WatchAllowPrivateWebhooks bool          `name:"watch-allow-private-webhooks" help:"Let scheduled watch webhooks reach loopback/private addresses and plain http (only for trusted self-hosted receivers; weakens SSRF protection)."`
}

func envTruthy(v string) bool {
	s := strings.TrimSpace(strings.ToLower(v))
	return s == "1" || s == "true" || s == "yes"
}

func (c *McpCmd) Run(ctx context.Context, gateway port.PikGateway) error {
	port.ConfigureLatencyLog(gateway, os.Stderr)
	enableWrites := c.EnableWrites || envTruthy(os.Getenv("PIK_MCP_ENABLE_WRITES"))
	// In OAuth mode, write tools are always registered and gated per-user by
	// each user's chosen OAuth scope ("read" vs "read write").
	server, subs := newServerWithHub(gateway, ServerOptions{
		EnableWrites: enableWrites || c.OAuth,
	})

	if c.WatchInterval < 0 {
		return errors.New("--watch-interval cannot be negative")
	}
	if c.WatchInterval > 0 && (!c.OAuth || c.HTTP == "") {
		return errors.New("--watch-interval requires --http and --oauth (for a single user, use `pik watch service install`)")
	}
	if c.WatchAllowPrivateWebhooks && c.WatchInterval == 0 {
		return errors.New("--watch-allow-private-webhooks requires --watch-interval")
	}

	if c.HTTP == "" {
		if c.Tunnel || c.OAuth {
			return errors.New("--tunnel and --oauth require --http")
		}
		if c.Token != "" {
			return errors.New("--token requires --http")
		}
		if c.BearerToken != "" {
			return errors.New("--bearer-token requires --http")
		}
		if c.PublicURL != "" {
			return errors.New("--public-url requires --http")
		}
		return server.Run(ctx, &mcpsdk.StdioTransport{})
	}

	bearerToken := strings.TrimSpace(c.BearerToken)
	publicURL, err := normalizePublicURL(c.PublicURL)
	if err != nil {
		return err
	}

	// For non-OAuth HTTP listeners reachable from other hosts (or tunneled/public)
	// without --token or --bearer-token, auto-generate a random token so the
	// server is not exposed unauthenticated. In --oauth mode, every user must
	// authenticate with their own PIK account, so --token is an optional
	// invite gate (leave empty for open PIK login).
	token := strings.TrimSpace(c.Token)
	if !c.OAuth && (c.Tunnel || publicURL != "" || !isLoopbackListenAddr(c.HTTP)) && token == "" && bearerToken == "" {
		var err error
		token, err = randomToken()
		if err != nil {
			return fmt.Errorf("generating auth token: %w", err)
		}
		fmt.Fprintf(os.Stderr, "mcp: generated auth token: %s\n", token)
	}

	// Resolve the public base URL before building the handler: OAuth clients
	// discover the server through it, and the tunnel URL is only known once
	// cloudflared reports it.
	if c.Tunnel {
		target, err := localTarget(c.HTTP)
		if err != nil {
			return fmt.Errorf("--http %q is not a listen address: %w", c.HTTP, err)
		}
		tunnelURL, err := startQuickTunnel(ctx, target)
		if err != nil {
			return err
		}
		if publicURL == "" {
			publicURL = tunnelURL
		}
		fmt.Fprintf(os.Stderr, "mcp: tunnel URL: %s\n", tunnelURL)
	}

	// Stateless: no Mcp-Session-Id bookkeeping; the gateway holds no
	// per-session state anyway.
	var handler http.Handler = mcpsdk.NewStreamableHTTPHandler(
		func(*http.Request) *mcpsdk.Server { return server },
		&mcpsdk.StreamableHTTPOptions{
			Stateless: true,
			// Tunneled / proxied requests can arrive via loopback with the
			// public Host header, which DNS rebinding protection would 403.
			// The OAuth/token check is the access control instead.
			DisableLocalhostProtection: c.Tunnel || publicURL != "",
		},
	)

	if c.OAuth {
		issuer := publicURL
		if issuer == "" {
			var err error
			issuer, err = localTarget(c.HTTP)
			if err != nil {
				return fmt.Errorf("--http %q is not a listen address: %w", c.HTTP, err)
			}
		}
		dataDir, err := oauthDataDir()
		if err != nil {
			return err
		}
		exchanger, ok := port.AsCredentialExchanger(gateway)
		if !ok {
			return errors.New("--oauth requires a PIK gateway that supports credential exchange")
		}
		tokenVerifier, _ := port.AsTokenVerifier(gateway)
		oa, err := newOAuthServerWithConfig(issuer, token, dataDir, oauthOptions{
			EnableWrites:  enableWrites,
			Exchanger:     exchanger,
			TokenVerifier: tokenVerifier,
			CredentialKey: c.CredentialKey,
		})
		if err != nil {
			return fmt.Errorf("oauth: %w", err)
		}
		oa.bearerToken = bearerToken
		handler = oa.Handler(handler)
		fmt.Fprintf(os.Stderr, "mcp: OAuth enabled (multi-user PIK login required), discovery at %s/.well-known/oauth-authorization-server\n", issuer)
		if bearerToken != "" {
			fmt.Fprintln(os.Stderr, "mcp: static bearer token enabled alongside OAuth")
		}
	} else if token != "" || bearerToken != "" {
		handler = requireToken(handler, token, bearerToken)
	}

	srv := &http.Server{
		Addr:              c.HTTP,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		<-ctx.Done()
		srv.Shutdown(context.Background()) //nolint:errcheck // shutdown on cancellation
	}()

	if c.WatchInterval > 0 {
		dir, err := mcpConfigDir()
		if err != nil {
			return err
		}
		scheduler, err := newWatchScheduler(gateway, watchSchedulerOptions{
			Interval:             c.WatchInterval,
			UsersDir:             filepath.Join(dir, "users"),
			AllowPrivateWebhooks: c.WatchAllowPrivateWebhooks,
			Log:                  os.Stderr,
			notify:               subs.NotifyWatchUpdated,
		})
		if err != nil {
			return err
		}
		go scheduler.Run(ctx)
		fmt.Fprintf(os.Stderr, "mcp: watch scheduler enabled, running all users' watches every %s\n", c.WatchInterval)
		if c.WatchAllowPrivateWebhooks {
			fmt.Fprintln(os.Stderr, "mcp: warning: scheduled webhooks may reach private and loopback addresses")
		}
	}

	fmt.Fprintf(os.Stderr, "mcp: listening on %s\n", c.HTTP)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// oauthDataDir returns the directory that persists OAuth clients, tokens, and
// per-user state, honoring PIK_CONFIG_DIR / PIK_MCP_CONFIG_DIR before falling
// back to the XDG config dir.
func oauthDataDir() (string, error) {
	dir, err := mcpConfigDir()
	if err != nil {
		return "", fmt.Errorf("oauth config dir: %w", err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("oauth config dir: %w", err)
	}
	return dir, nil
}

// requireToken wraps h and rejects requests that do not carry one of the
// accepted tokens via Authorization: Bearer <token> or the X-MCP-Token header.
func requireToken(h http.Handler, tokens ...string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !tokenOK(r, tokens...) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="pik-mcp"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		h.ServeHTTP(w, r)
	})
}

func tokenOK(r *http.Request, wants ...string) bool {
	var got string
	if auth := r.Header.Get("Authorization"); strings.HasPrefix(auth, "Bearer ") {
		got = strings.TrimSpace(auth[len("Bearer "):])
	} else {
		got = r.Header.Get("X-MCP-Token")
	}
	if got == "" {
		return false
	}
	for _, want := range wants {
		if want != "" && subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1 {
			return true
		}
	}
	return false
}

func randomToken() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func normalizePublicURL(raw string) (string, error) {
	s := strings.TrimRight(strings.TrimSpace(raw), "/")
	if s == "" {
		return "", nil
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("--public-url %q must be an http:// or https:// URL with a host", raw)
	}
	return s, nil
}

// isLoopbackListenAddr reports whether addr only accepts connections from the
// local machine ("localhost:8080", "127.0.0.1:8080", "[::1]:8080"). An empty
// host (":8080") or a wildcard/LAN address is reachable from other hosts.
func isLoopbackListenAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// localTarget turns a listen address like ":8080" into the loopback URL a
// tunnel should forward to.
func localTarget(addr string) (string, error) {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", err
	}
	return "http://127.0.0.1:" + port, nil
}

var quickTunnelURL = regexp.MustCompile(`https://[a-z0-9-]+\.trycloudflare\.com`)

// startQuickTunnel launches `cloudflared tunnel --url <target>` and waits for
// the ephemeral trycloudflare.com URL. The process is killed when ctx is
// cancelled. cloudflared's output is only surfaced on failure.
func startQuickTunnel(ctx context.Context, target string) (string, error) {
	path, err := exec.LookPath("cloudflared")
	if err != nil {
		return "", errors.New("cloudflared not found in PATH; install it from https://developers.cloudflare.com/cloudflare-one/connections/connect-networks/downloads/")
	}

	var out syncBuffer
	cmd := exec.CommandContext(ctx, path, "tunnel", "--url", target, "--no-autoupdate")
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("starting cloudflared: %w", err)
	}
	exited := make(chan struct{})
	go func() {
		cmd.Wait() //nolint:errcheck // exit reason is not needed here
		close(exited)
	}()

	deadline := time.Now().Add(30 * time.Second)
	for {
		if m := quickTunnelURL.FindString(out.String()); m != "" {
			return m, nil
		}
		select {
		case <-exited:
			return "", fmt.Errorf("cloudflared exited before reporting a tunnel URL; output:\n%s", out.String())
		case <-time.After(200 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			return "", fmt.Errorf("cloudflared did not report a tunnel URL within 30s; output:\n%s", out.String())
		}
	}
}

// syncBuffer is a concurrency-safe buffer: exec writes a command's stdout and
// stderr from separate goroutines.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
