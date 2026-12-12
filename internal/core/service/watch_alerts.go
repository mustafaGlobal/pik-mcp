package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
)

const (
	WebhookFormatAuto     = "auto"
	WebhookFormatJSON     = "json"
	WebhookFormatNtfy     = "ntfy"
	WebhookFormatDiscord  = "discord"
	WebhookFormatTelegram = "telegram"
)

var cgnatPrefix = netip.MustParsePrefix("100.64.0.0/10")

// ValidateWebhookFormat normalizes and validates an optional webhook payload format.
// Empty format is allowed and treated as auto-detection.
func ValidateWebhookFormat(format string) (string, error) {
	f := strings.ToLower(strings.TrimSpace(format))
	switch f {
	case "", WebhookFormatAuto, WebhookFormatJSON, WebhookFormatNtfy, WebhookFormatDiscord, WebhookFormatTelegram:
		return f, nil
	default:
		return "", fmt.Errorf("invalid webhook_format %q (expected auto, json, ntfy, discord, or telegram)", format)
	}
}

// ValidateWebhookURL validates a webhook target URL for safe remote delivery.
// It requires HTTPS and rejects loopback, private, link-local, CGNAT, multicast,
// unspecified IP literals, and local/internal hostnames to mitigate SSRF.
func ValidateWebhookURL(rawURL string) (string, error) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return "", fmt.Errorf("webhook URL cannot be empty")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", fmt.Errorf("invalid webhook URL %q: %w", rawURL, err)
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return "", fmt.Errorf("webhook URL %q must use https scheme", rawURL)
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" {
		return "", fmt.Errorf("webhook URL %q must include a host", rawURL)
	}
	cleanHost := strings.TrimSuffix(host, ".")
	if cleanHost == "localhost" ||
		cleanHost == "ip6-localhost" ||
		cleanHost == "ip6-loopback" ||
		strings.HasSuffix(cleanHost, ".localhost") ||
		strings.HasSuffix(cleanHost, ".local") ||
		strings.HasSuffix(cleanHost, ".internal") ||
		strings.HasSuffix(cleanHost, ".localdomain") {
		return "", fmt.Errorf("webhook host %q is not allowed", host)
	}
	if addr, err := netip.ParseAddr(cleanHost); err == nil {
		if isBlockedWebhookAddr(addr) {
			return "", fmt.Errorf("webhook IP %q is not allowed (private/local address)", host)
		}
	}
	return trimmed, nil
}

// ValidateWebhookURLWithPolicy validates a webhook URL. With allowPrivate
// false it is ValidateWebhookURL. With allowPrivate true (an operator's
// explicit opt-in for self-hosted receivers on a LAN) it accepts http and
// https URLs to any host, including loopback and private addresses.
func ValidateWebhookURLWithPolicy(rawURL string, allowPrivate bool) (string, error) {
	if !allowPrivate {
		return ValidateWebhookURL(rawURL)
	}
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return "", fmt.Errorf("webhook URL cannot be empty")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", fmt.Errorf("invalid webhook URL %q: %w", rawURL, err)
	}
	if !strings.EqualFold(u.Scheme, "https") && !strings.EqualFold(u.Scheme, "http") {
		return "", fmt.Errorf("webhook URL %q must use http or https", rawURL)
	}
	if strings.TrimSpace(u.Hostname()) == "" {
		return "", fmt.Errorf("webhook URL %q must include a host", rawURL)
	}
	return trimmed, nil
}

// NewWebhookHTTPClient returns NewSafeWebhookHTTPClient, or with allowPrivate
// a client that may reach private and loopback addresses but still ignores
// proxy environment variables, times out, and limits redirects to http(s).
func NewWebhookHTTPClient(allowPrivate bool) *http.Client {
	if !allowPrivate {
		return NewSafeWebhookHTTPClient()
	}
	return &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{
			Proxy:               nil,
			DialContext:         (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			TLSHandshakeTimeout: 5 * time.Second,
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return fmt.Errorf("stopped after 3 redirects")
			}
			if _, err := ValidateWebhookURLWithPolicy(req.URL.String(), true); err != nil {
				return fmt.Errorf("blocked webhook redirect: %w", err)
			}
			return nil
		},
	}
}

// ValidateWebhookURLs validates and deduplicates a list of webhook URLs.
func ValidateWebhookURLs(urls []string) ([]string, error) {
	if len(urls) == 0 {
		return []string{}, nil
	}
	out := make([]string, 0, len(urls))
	seen := make(map[string]struct{}, len(urls))
	for _, raw := range urls {
		v, err := ValidateWebhookURL(raw)
		if err != nil {
			return nil, err
		}
		if _, dup := seen[v]; dup {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out, nil
}

func isBlockedWebhookAddr(addr netip.Addr) bool {
	if !addr.IsValid() {
		return true
	}
	addr = addr.Unmap()
	if embedded, ok := embeddedIPv4(addr); ok && isBlockedWebhookAddr(embedded) {
		return true
	}
	for _, prefix := range reservedWebhookPrefixes {
		if prefix.Contains(addr) {
			return true
		}
	}
	return addr.IsLoopback() ||
		addr.IsPrivate() ||
		addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() ||
		addr.IsInterfaceLocalMulticast() ||
		addr.IsMulticast() ||
		addr.IsUnspecified() ||
		cgnatPrefix.Contains(addr)
}

// reservedWebhookPrefixes are special-use ranges that are neither private nor
// loopback in netip's terms but must not be reachable from a webhook either.
var reservedWebhookPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),      // "this network"
	netip.MustParsePrefix("192.0.0.0/24"),   // IETF protocol assignments
	netip.MustParsePrefix("198.18.0.0/15"),  // benchmarking
	netip.MustParsePrefix("240.0.0.0/4"),    // reserved, including broadcast
	netip.MustParsePrefix("100::/64"),       // IPv6 discard-only
	netip.MustParsePrefix("2001:db8::/32"),  // IPv6 documentation
	netip.MustParsePrefix("64:ff9b:1::/48"), // local-use NAT64
}

// nat64Prefix and sixToFourPrefix embed an IPv4 address in an IPv6 one, so a
// NAT64 or 6to4 gateway could route them to a blocked IPv4 target.
var (
	nat64Prefix     = netip.MustParsePrefix("64:ff9b::/96")
	sixToFourPrefix = netip.MustParsePrefix("2002::/16")
)

func embeddedIPv4(addr netip.Addr) (netip.Addr, bool) {
	if !addr.Is6() {
		return netip.Addr{}, false
	}
	b := addr.As16()
	switch {
	case nat64Prefix.Contains(addr):
		return netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]}), true
	case sixToFourPrefix.Contains(addr):
		return netip.AddrFrom4([4]byte{b[2], b[3], b[4], b[5]}), true
	}
	return netip.Addr{}, false
}

// NewSafeWebhookHTTPClient returns an HTTP client hardened against SSRF and DNS
// rebinding by validating all resolved IP addresses before dialing and validating
// any redirect target URLs.
func NewSafeWebhookHTTPClient() *http.Client {
	dialer := &net.Dialer{
		Timeout:   5 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	transport := &http.Transport{
		Proxy: nil, // ignore ambient proxy env vars for SSRF-checked webhook delivery
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(address)
			if err != nil {
				return nil, err
			}
			ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
			if err != nil {
				return nil, err
			}
			if len(ips) == 0 {
				return nil, fmt.Errorf("no IP addresses resolved for webhook host %q", host)
			}
			var allowed []netip.Addr
			for _, ip := range ips {
				if isBlockedWebhookAddr(ip) {
					return nil, fmt.Errorf("webhook host %q resolved to blocked address %s", host, ip)
				}
				allowed = append(allowed, ip.Unmap())
			}
			var lastErr error
			for _, ip := range allowed {
				conn, derr := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
				if derr == nil {
					return conn, nil
				}
				lastErr = derr
			}
			return nil, lastErr
		},
		TLSHandshakeTimeout: 5 * time.Second,
	}
	return &http.Client{
		Timeout:   10 * time.Second,
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return fmt.Errorf("stopped after 3 redirects")
			}
			if _, err := ValidateWebhookURL(req.URL.String()); err != nil {
				return fmt.Errorf("blocked webhook redirect: %w", err)
			}
			return nil
		},
	}
}

// AlertSinkConfig configures buyer alert delivery for new and price_drop watch events.
type AlertSinkConfig struct {
	Webhooks        []string
	WebhookFormat   string
	ExecCmd         string
	Desktop         bool
	HTTPClient      *http.Client
	ExecRunner      func(ctx context.Context, cmd string, env []string, stdin []byte) error
	DesktopNotifier func(ctx context.Context, title, body string) error
}

// HasSinks reports whether at least one alert sink is enabled.
func (c AlertSinkConfig) HasSinks() bool {
	return len(c.Webhooks) > 0 || strings.TrimSpace(c.ExecCmd) != "" || c.Desktop
}

// FilterAlertEvents keeps only events that should trigger buyer alerts:
// new listings and strict price drops.
func FilterAlertEvents(events []domain.WatchEvent) []domain.WatchEvent {
	var out []domain.WatchEvent
	for _, ev := range events {
		if ev.IsAlertable() {
			out = append(out, ev)
		}
	}
	return out
}

// DispatchWatchAlerts delivers alertable events (new and price_drop) to all
// configured sinks (webhooks, exec hook, desktop notify-send). Sink failures are
// collected and returned without aborting remaining sinks.
func DispatchWatchAlerts(ctx context.Context, watchName string, events []domain.WatchEvent, cfg AlertSinkConfig) []error {
	if !cfg.HasSinks() {
		return nil
	}
	alertable := FilterAlertEvents(events)
	if len(alertable) == 0 {
		return nil
	}

	var errs []error
	for _, rawURL := range cfg.Webhooks {
		rawURL = strings.TrimSpace(rawURL)
		if rawURL == "" {
			continue
		}
		if err := sendWebhookAlert(ctx, rawURL, cfg.WebhookFormat, watchName, alertable, cfg.HTTPClient); err != nil {
			errs = append(errs, fmt.Errorf("webhook %s: %w", rawURL, err))
		}
	}

	if cmd := strings.TrimSpace(cfg.ExecCmd); cmd != "" {
		runner := cfg.ExecRunner
		if runner == nil {
			runner = defaultExecRunner
		}
		for _, ev := range alertable {
			payload, _ := json.Marshal(ev)
			env := eventEnvVars(ev)
			if err := runner(ctx, cmd, env, payload); err != nil {
				errs = append(errs, fmt.Errorf("exec %q for #%d: %w", cmd, ev.ID, err))
			}
		}
	}

	if cfg.Desktop {
		notifier := cfg.DesktopNotifier
		if notifier == nil {
			notifier = defaultDesktopNotifier
		}
		title := fmt.Sprintf("PIK Watch: %s (%d)", watchName, len(alertable))
		if watchName == "" {
			title = fmt.Sprintf("PIK Watch (%d alerts)", len(alertable))
		}
		body := FormatWatchAlertText(watchName, alertable)
		if err := notifier(ctx, title, body); err != nil {
			errs = append(errs, fmt.Errorf("desktop notification: %w", err))
		}
	}

	return errs
}

// FormatWatchAlertText formats alertable watch events into concise human-readable lines.
func FormatWatchAlertText(watchName string, events []domain.WatchEvent) string {
	var lines []string
	for _, ev := range events {
		prefix := "NEW"
		pricePart := domain.FormatMoney(ev.Price, domain.CurrencyKM)
		if ev.IsPriceDrop() {
			prefix = "DROP"
			pricePart = fmt.Sprintf("%s -> %s",
				domain.FormatMoney(ev.OldPrice, domain.CurrencyKM),
				domain.FormatMoney(ev.Price, domain.CurrencyKM))
		}
		dealTag := ""
		if ev.IsDeal && ev.Deal != nil {
			dealTag = fmt.Sprintf(" [DEAL -%.0f%%]", ev.Deal.DiscountPct)
		}
		watchPrefix := ""
		if ev.Name != "" && (watchName == "" || ev.Name != watchName) {
			watchPrefix = "[" + ev.Name + "] "
		}
		line := fmt.Sprintf("%s%s: %s (%s)%s %s", watchPrefix, prefix, ev.Title, pricePart, dealTag, ev.URL)
		lines = append(lines, strings.TrimSpace(line))
	}
	return strings.Join(lines, "\n")
}

// DetectWebhookFormat determines the webhook payload format from explicit override or URL.
func DetectWebhookFormat(rawURL, format string) string {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case WebhookFormatJSON, WebhookFormatNtfy, WebhookFormatDiscord, WebhookFormatTelegram:
		return strings.ToLower(strings.TrimSpace(format))
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return WebhookFormatJSON
	}
	host := strings.ToLower(u.Host)
	path := strings.ToLower(u.Path)
	switch {
	case strings.Contains(host, "discord.com") || strings.Contains(host, "discordapp.com"):
		return WebhookFormatDiscord
	case strings.Contains(host, "api.telegram.org"):
		return WebhookFormatTelegram
	case strings.Contains(host, "ntfy.sh") || strings.HasPrefix(host, "ntfy.") || strings.Contains(path, "/ntfy/"):
		return WebhookFormatNtfy
	default:
		return WebhookFormatJSON
	}
}

func sendWebhookAlert(ctx context.Context, rawURL, format, watchName string, events []domain.WatchEvent, client *http.Client) error {
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	resolvedFormat := DetectWebhookFormat(rawURL, format)
	summary := FormatWatchAlertText(watchName, events)
	if watchName != "" && resolvedFormat != WebhookFormatNtfy {
		summary = fmt.Sprintf("PIK Watch [%s]: %d update(s)\n%s", watchName, len(events), summary)
	}

	var (
		body        []byte
		contentType = "application/json"
		headers     = map[string]string{}
		targetURL   = rawURL
	)

	switch resolvedFormat {
	case WebhookFormatDiscord:
		// Discord rejects content > 2000 chars.
		content := summary
		if len(content) > 1950 {
			content = content[:1947] + "..."
		}
		var err error
		body, err = json.Marshal(map[string]any{"content": content})
		if err != nil {
			return err
		}

	case WebhookFormatTelegram:
		u, err := url.Parse(rawURL)
		if err != nil {
			return err
		}
		q := u.Query()
		chatID := q.Get("chat_id")
		payload := map[string]any{
			"text":                     summary,
			"disable_web_page_preview": false,
		}
		if chatID != "" {
			payload["chat_id"] = chatID
			q.Del("chat_id")
			u.RawQuery = q.Encode()
			targetURL = u.String()
		}
		body, err = json.Marshal(payload)
		if err != nil {
			return err
		}

	case WebhookFormatNtfy:
		contentType = "text/plain; charset=utf-8"
		body = []byte(summary)
		title := fmt.Sprintf("PIK Watch: %s (%d)", watchName, len(events))
		if watchName == "" {
			title = fmt.Sprintf("PIK Watch (%d alerts)", len(events))
		}
		headers["Title"] = title
		if events[0].URL != "" {
			headers["Click"] = events[0].URL
		}

	default: // json
		var err error
		body, err = json.Marshal(map[string]any{
			"schema_version": domain.SchemaVersion,
			"watch":          watchName,
			"event_count":    len(events),
			"events":         events,
			"text":           summary,
		})
		if err != nil {
			return err
		}
	}

	return postWebhookPayload(ctx, client, targetURL, contentType, headers, body)
}

func postWebhookPayload(ctx context.Context, client *http.Client, targetURL, contentType string, headers map[string]string, body []byte) error {
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, targetURL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", contentType)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(snippet)))
	}
	return nil
}

func eventEnvVars(ev domain.WatchEvent) []string {
	kind := ev.Type
	if ev.IsPriceDrop() {
		kind = "price_drop"
	}
	isDeal := "0"
	discountPct := ""
	if ev.IsDeal && ev.Deal != nil {
		isDeal = "1"
		discountPct = fmt.Sprintf("%.2f", ev.Deal.DiscountPct)
	}
	return append(os.Environ(),
		"PIK_WATCH_NAME="+ev.Name,
		"PIK_EVENT_TYPE="+ev.Type,
		"PIK_EVENT_KIND="+kind,
		fmt.Sprintf("PIK_LISTING_ID=%d", ev.ID),
		"PIK_LISTING_TITLE="+ev.Title,
		"PIK_LISTING_URL="+ev.URL,
		fmt.Sprintf("PIK_LISTING_PRICE=%.2f", ev.Price),
		fmt.Sprintf("PIK_OLD_PRICE=%.2f", ev.OldPrice),
		"PIK_IS_DEAL="+isDeal,
		"PIK_DISCOUNT_PCT="+discountPct,
	)
}

func defaultExecRunner(ctx context.Context, cmdStr string, env []string, stdin []byte) error {
	runCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, "sh", "-c", cmdStr)
	cmd.Env = env
	cmd.Stdin = bytes.NewReader(stdin)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return fmt.Errorf("%w (%s)", err, msg)
		}
		return err
	}
	return nil
}

func defaultDesktopNotifier(ctx context.Context, title, body string) error {
	bin, err := exec.LookPath("notify-send")
	if err != nil {
		return fmt.Errorf("notify-send not found in PATH: %w", err)
	}
	runCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, bin, title, body)
	return cmd.Run()
}
