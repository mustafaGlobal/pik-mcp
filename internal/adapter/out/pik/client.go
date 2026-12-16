package pik

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
)

const (
	defaultGeneralRPS   = 2.5
	defaultSearchRPS    = 1.25
	defaultSearchBurst  = 3
	defaultListingRPS   = 2.5
	defaultListingBurst = 4

	categoryCacheTTL = 24 * time.Hour
	locationCacheTTL = 7 * 24 * time.Hour
	searchCacheTTL   = 3 * time.Minute
	listingCacheTTL  = 7 * time.Minute
)

// Client is an outbound adapter implementing port.PikGateway over the
// PIK JSON API.
type Client struct {
	mu             sync.RWMutex
	cfg            port.HTTPOptions
	http           *http.Client
	limiter        *rate.Limiter
	searchLimiter  *rate.Limiter
	listingLimiter *rate.Limiter
	sem            chan struct{}
	cache          *responseCache
	auth           *authState
	latencyLog     io.Writer

	cooldownMu    sync.Mutex
	cooldownUntil time.Time
}

// Compile-time check that the adapter satisfies the outbound ports.
var _ port.PikGateway = (*Client)(nil)
var _ port.PikDiscoveryGateway = (*Client)(nil)
var _ port.PikPublicProfileGateway = (*Client)(nil)
var _ port.PikAuthGateway = (*Client)(nil)
var _ port.PikCredentialExchanger = (*Client)(nil)
var _ port.PikTokenVerifier = (*Client)(nil)
var _ port.PikTokenLoginGateway = (*Client)(nil)
var _ port.PikProfileGateway = (*Client)(nil)
var _ port.PikAccountGateway = (*Client)(nil)
var _ port.PikWriteGateway = (*Client)(nil)
var _ port.PikMessagingGateway = (*Client)(nil)
var _ port.PikConversationSaveGateway = (*Client)(nil)
var _ port.PikQAGateway = (*Client)(nil)
var _ port.PikFavoritesGateway = (*Client)(nil)
var _ port.PikNotificationsGateway = (*Client)(nil)
var _ port.PikReviewsGateway = (*Client)(nil)
var _ port.PikOrdersGateway = (*Client)(nil)
var _ port.PikOffersGateway = (*Client)(nil)
var _ port.PikAuctionsGateway = (*Client)(nil)
var _ port.PikPromotionsGateway = (*Client)(nil)
var _ port.PikAnalyticsGateway = (*Client)(nil)
var _ port.PikShopsGateway = (*Client)(nil)
var _ port.PikPhoneGateway = (*Client)(nil)
var _ port.Configurable = (*Client)(nil)
var _ port.LatencyLogConfigurable = (*Client)(nil)
var _ port.ProfileConfigurable = (*Client)(nil)
var _ port.URLExplainer = (*Client)(nil)

// NewClient creates a PIK API client with the polite defaults: paced
// requests, retry/backoff and a small on-disk cache.
func NewClient() *Client {
	c := &Client{auth: newAuthState()}
	c.Configure(port.DefaultHTTPOptions())
	return c
}

// NewClientWithOptions creates a client with explicit options.
func NewClientWithOptions(opts port.HTTPOptions) *Client {
	c := &Client{auth: newAuthState()}
	c.Configure(opts)
	return c
}

// Configure implements port.Configurable.
func (c *Client) Configure(opts port.HTTPOptions) {
	if strings.TrimSpace(opts.BaseURL) == "" {
		opts.BaseURL = port.DefaultBaseURL()
	} else {
		opts.BaseURL = strings.TrimRight(strings.TrimSpace(opts.BaseURL), "/")
	}
	if opts.Timeout <= 0 {
		opts.Timeout = 20 * time.Second
	}
	if opts.RPS <= 0 {
		opts.RPS = defaultGeneralRPS
	}
	if opts.Concurrency <= 0 {
		opts.Concurrency = 4
	}
	if opts.MaxRetries <= 0 {
		opts.MaxRetries = 5
	}
	if opts.Log == nil {
		opts.Log = io.Discard
	}

	searchRPS := opts.SearchRPS
	searchBurst := defaultSearchBurst
	if searchRPS <= 0 {
		if opts.RPS > 4 {
			// Explicit high-throughput override (e.g. unit tests with RPS=100).
			searchRPS = opts.RPS
			searchBurst = max(defaultSearchBurst, int(opts.RPS))
		} else {
			searchRPS = math.Min(opts.RPS, defaultSearchRPS)
		}
	} else if int(searchRPS) > searchBurst {
		searchBurst = int(searchRPS)
	}

	listingRPS := opts.ListingRPS
	listingBurst := defaultListingBurst
	if listingRPS <= 0 {
		if opts.RPS > 4 {
			listingRPS = opts.RPS
			listingBurst = max(defaultListingBurst, int(opts.RPS))
		} else {
			listingRPS = math.Min(opts.RPS, defaultListingRPS)
		}
	} else if int(listingRPS) > listingBurst {
		listingBurst = int(listingRPS)
	}

	generalBurst := max(3, int(math.Ceil(opts.RPS)))

	c.mu.Lock()
	if c.auth == nil {
		c.auth = newAuthState()
	}
	c.cfg = opts
	c.http = &http.Client{Timeout: opts.Timeout}
	c.limiter = rate.NewLimiter(rate.Limit(opts.RPS), generalBurst)
	c.searchLimiter = rate.NewLimiter(rate.Limit(searchRPS), searchBurst)
	c.listingLimiter = rate.NewLimiter(rate.Limit(listingRPS), listingBurst)
	c.sem = make(chan struct{}, opts.Concurrency)
	c.cache = newResponseCache(opts.CacheDir, opts.NoCache)
	c.mu.Unlock()

	if strings.TrimSpace(opts.Profile) != "" {
		_ = c.SetProfile(opts.Profile)
	}
}

// SetLatencyLog implements port.LatencyLogConfigurable.
func (c *Client) SetLatencyLog(w io.Writer) {
	c.mu.Lock()
	c.latencyLog = w
	c.mu.Unlock()
}

func (c *Client) limiterFor(rawURL string) *rate.Limiter {
	endpoint := endpointPath(rawURL)
	c.mu.RLock()
	defer c.mu.RUnlock()
	if endpoint == "/search" || strings.HasSuffix(endpoint, "/search") {
		if c.searchLimiter != nil {
			return c.searchLimiter
		}
	}
	if strings.HasPrefix(endpoint, "/listings/") || strings.Contains(endpoint, "/listings/") {
		if c.listingLimiter != nil {
			return c.listingLimiter
		}
	}
	return c.limiter
}

func (c *Client) options() port.HTTPOptions {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.cfg
}

func (c *Client) baseURL() string {
	if base := c.options().BaseURL; base != "" {
		return base
	}
	return port.DefaultBaseURL()
}

// SearchURL implements port.URLExplainer.
func (c *Client) SearchURL(q domain.SearchQuery) string {
	return buildSearchURLWithBase(c.baseURL(), q)
}

// SearchAds implements port.PikGateway.
func (c *Client) SearchAds(ctx context.Context, q domain.SearchQuery) (domain.SearchResult, error) {
	var resp adListResponse
	if err := c.getJSON(ctx, c.SearchURL(q), &resp); err != nil {
		return domain.SearchResult{}, err
	}
	for i := range resp.Data {
		resp.Data[i].Enrich()
	}
	return domain.SearchResult{
		Ads: resp.Data,
		Meta: domain.SearchMeta{
			Total:       resp.Meta.Total,
			LastPage:    resp.Meta.LastPage,
			CurrentPage: resp.Meta.CurrentPage,
			PerPage:     resp.Meta.PerPage,
		},
	}, nil
}

// Listing implements port.PikGateway.
func (c *Client) Listing(ctx context.Context, id int) (domain.ListingDetail, error) {
	var resp domain.ListingDetail
	url := fmt.Sprintf("%s/listings/%d", c.baseURL(), id)
	err := c.getJSON(ctx, url, &resp)
	if err == nil {
		return resp, nil
	}
	// Draft/inactive seller listings return 403/404 unauthenticated; retry with
	// configured local credentials without caching or interactive elicitation.
	if (errors.Is(err, ErrNotFound) || errors.Is(err, ErrBlocked)) && !c.options().Offline {
		hasCreds := false
		if reqAuth, ok := port.RequestAuthFromContext(ctx); ok && reqAuth.Strict {
			hasCreds = strings.TrimSpace(reqAuth.BearerToken) != ""
		} else {
			path, _, pathErr := c.authFilePath()
			if creds, credErr := c.inspectCreds(path, pathErr); credErr == nil && !creds.isEmpty() {
				hasCreds = true
			}
		}
		if hasCreds {
			if body, authErr := c.doAuthed(ctx, http.MethodGet, url, nil, true, false); authErr == nil {
				if decErr := json.Unmarshal(body, &resp); decErr == nil {
					port.RecordFetch(ctx, url, time.Now().UTC(), false)
					return resp, nil
				}
			} else {
				return domain.ListingDetail{}, authErr
			}
		}
	}
	return domain.ListingDetail{}, err
}

// Categories implements port.PikGateway.
func (c *Client) Categories(ctx context.Context) ([]domain.Category, error) {
	var resp categoryListResponse
	if err := c.getJSON(ctx, c.baseURL()+"/categories?include_all=1", &resp); err != nil {
		return nil, err
	}
	return resp.Data, nil
}

// CategoryAttributes implements port.PikGateway.
func (c *Client) CategoryAttributes(ctx context.Context, categoryID int) ([]domain.CategoryAttribute, error) {
	var resp attributeListResponse
	url := fmt.Sprintf("%s/categories/%d/attributes", c.baseURL(), categoryID)
	if err := c.getJSON(ctx, url, &resp); err != nil {
		return nil, err
	}
	return resp.Data, nil
}

// Locations implements port.PikGateway.
func (c *Client) Locations(ctx context.Context) ([]domain.Country, error) {
	var resp locationListResponse
	if err := c.getJSON(ctx, c.baseURL()+"/country-states", &resp); err != nil {
		return nil, err
	}
	return resp.Data, nil
}

// Cities implements port.PikGateway.
func (c *Client) Cities(ctx context.Context, cantonID int) ([]domain.City, error) {
	var resp cityListResponse
	url := fmt.Sprintf("%s/cantons/%d/cities", c.baseURL(), cantonID)
	if err := c.getJSON(ctx, url, &resp); err != nil {
		return nil, err
	}
	return resp.Data, nil
}

// Brands implements port.PikGateway.
func (c *Client) Brands(ctx context.Context, categoryID int) ([]domain.Brand, domain.BrandMeta, error) {
	var resp brandListResponse
	url := fmt.Sprintf("%s/categories/%d/brands", c.baseURL(), categoryID)
	if err := c.getJSON(ctx, url, &resp); err != nil {
		return nil, domain.BrandMeta{}, err
	}
	return resp.Data, resp.Meta, nil
}

// Models implements port.PikGateway.
func (c *Client) Models(ctx context.Context, categoryID, brandID int) ([]domain.Model, error) {
	var resp modelListResponse
	url := fmt.Sprintf("%s/categories/%d/brands/%d/models", c.baseURL(), categoryID, brandID)
	if err := c.getJSON(ctx, url, &resp); err != nil {
		return nil, err
	}
	return resp.Data, nil
}

// SuggestCategories implements port.PikDiscoveryGateway.
func (c *Client) SuggestCategories(ctx context.Context, keyword string) ([]domain.CategorySuggestion, error) {
	var resp categorySuggestResponse
	u := fmt.Sprintf("%s/categories/suggest?keyword=%s", c.baseURL(), url.QueryEscape(strings.TrimSpace(keyword)))
	if err := c.getJSON(ctx, u, &resp); err != nil {
		return nil, err
	}
	return resp.Data, nil
}

// FindCategories implements port.PikDiscoveryGateway.
func (c *Client) FindCategories(ctx context.Context, name string) ([]domain.CategoryMatch, error) {
	u := fmt.Sprintf("%s/categories/find?name=%s", c.baseURL(), url.QueryEscape(strings.TrimSpace(name)))
	body, err := c.get(ctx, u)
	if err != nil {
		return nil, err
	}
	trimmed := bytes.TrimSpace(body)
	if bytes.HasPrefix(trimmed, []byte("{")) {
		var wrapped struct {
			Data []domain.CategoryMatch `json:"data"`
		}
		if err := json.Unmarshal(trimmed, &wrapped); err != nil {
			return nil, fmt.Errorf("error decoding JSON response: %w", err)
		}
		return wrapped.Data, nil
	}
	var out []domain.CategoryMatch
	if err := json.Unmarshal(trimmed, &out); err != nil {
		return nil, fmt.Errorf("error decoding JSON response: %w", err)
	}
	return out, nil
}

// CategoryChildren implements port.PikDiscoveryGateway.
func (c *Client) CategoryChildren(ctx context.Context, parentID int) ([]domain.CategoryDetail, error) {
	u := fmt.Sprintf("%s/categories/%d", c.baseURL(), parentID)
	var resp rawDataResponse
	if err := c.getJSON(ctx, u, &resp); err != nil {
		return nil, err
	}
	trimmed := bytes.TrimSpace(resp.Data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	// Live PIK returns a single category object when parentID is a leaf category.
	if bytes.HasPrefix(trimmed, []byte("{")) {
		return []domain.CategoryDetail{}, nil
	}
	var children []domain.CategoryDetail
	if err := json.Unmarshal(trimmed, &children); err != nil {
		return nil, fmt.Errorf("error decoding category children: %w", err)
	}
	return children, nil
}

// Category implements port.PikDiscoveryGateway.
func (c *Client) Category(ctx context.Context, id int) (domain.CategoryDetail, error) {
	u := fmt.Sprintf("%s/category/%d", c.baseURL(), id)
	var resp categoryDetailResponse
	if err := c.getJSON(ctx, u, &resp); err != nil {
		return domain.CategoryDetail{}, err
	}
	return resp.Data, nil
}

// AllCities implements port.PikDiscoveryGateway.
func (c *Client) AllCities(ctx context.Context) ([]domain.Country, error) {
	var resp locationListResponse
	if err := c.getJSON(ctx, c.baseURL()+"/cities", &resp); err != nil {
		return nil, err
	}
	return resp.Data, nil
}

// City implements port.PikDiscoveryGateway.
func (c *Client) City(ctx context.Context, id int) (domain.CityDetail, error) {
	u := fmt.Sprintf("%s/cities/%d", c.baseURL(), id)
	body, err := c.get(ctx, u)
	if err != nil {
		return domain.CityDetail{}, err
	}
	var direct domain.CityDetail
	if err := json.Unmarshal(body, &direct); err != nil {
		return domain.CityDetail{}, fmt.Errorf("error decoding JSON response: %w", err)
	}
	if direct.ID == 0 {
		var wrapped struct {
			Data domain.CityDetail `json:"data"`
		}
		if err := json.Unmarshal(body, &wrapped); err == nil && wrapped.Data.ID != 0 {
			return wrapped.Data, nil
		}
	}
	return direct, nil
}

// Countries implements port.PikDiscoveryGateway.
func (c *Client) Countries(ctx context.Context) ([]domain.Country, error) {
	var resp locationListResponse
	if err := c.getJSON(ctx, c.baseURL()+"/countries", &resp); err != nil {
		return nil, err
	}
	return resp.Data, nil
}

// UserListings implements port.PikDiscoveryGateway.
func (c *Client) UserListings(ctx context.Context, username string, page int) (domain.SearchResult, error) {
	uname := strings.TrimSpace(username)
	u := fmt.Sprintf("%s/users/%s/listings", c.baseURL(), url.PathEscape(uname))
	if page > 1 {
		u += "?page=" + strconv.Itoa(page)
	}
	var resp adListResponse
	if err := c.getJSON(ctx, u, &resp); err != nil {
		return domain.SearchResult{}, err
	}
	for i := range resp.Data {
		resp.Data[i].Enrich()
		if resp.Data[i].SellerUsername == "" {
			resp.Data[i].SellerUsername = uname
		}
	}
	return domain.SearchResult{
		Ads: resp.Data,
		Meta: domain.SearchMeta{
			Total:       resp.Meta.Total,
			LastPage:    resp.Meta.LastPage,
			CurrentPage: resp.Meta.CurrentPage,
			PerPage:     resp.Meta.PerPage,
		},
	}, nil
}

// UserProfile implements port.PikPublicProfileGateway via GET /users/:username.
func (c *Client) UserProfile(ctx context.Context, username string) (domain.UserProfile, error) {
	uname := strings.TrimSpace(username)
	if uname == "" {
		return domain.UserProfile{}, fmt.Errorf("username is required")
	}
	u := fmt.Sprintf("%s/users/%s", c.baseURL(), url.PathEscape(uname))
	body, err := c.get(ctx, u)
	if err != nil {
		return domain.UserProfile{}, err
	}
	prof, err := decodeUserProfile(body)
	if err != nil {
		return domain.UserProfile{}, err
	}
	if strings.TrimSpace(prof.Username) == "" {
		prof.Username = uname
	}
	if prof.PublicURL == "" {
		prof.PublicURL = "https://olx.ba/profil/" + prof.Username
	}
	return prof, nil
}

// getJSON performs a GET with PIK browser-mimicking headers, caching,
// retries and rate limiting, then decodes the body into out.
func (c *Client) getJSON(ctx context.Context, url string, out any) error {
	body, err := c.get(ctx, url)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("error decoding JSON response: %w", err)
	}
	return nil
}

func authPublicEnabled() bool {
	v := strings.TrimSpace(strings.ToLower(os.Getenv("PIK_AUTH_PUBLIC")))
	if v == "" {
		return true
	}
	return v != "0" && v != "false" && v != "no"
}

func (c *Client) get(ctx context.Context, rawURL string) ([]byte, error) {
	cfg := c.options()
	bypassCache := cfg.NoCache || port.NoCacheFromContext(ctx)
	reqAuth, hasReqAuth := port.RequestAuthFromContext(ctx)
	requireAuth := hasReqAuth && reqAuth.RequireAuth

	var creds resolvedCreds
	if requireAuth {
		resolved, credErr := c.resolveCreds(ctx, true, false)
		if credErr != nil {
			return nil, credErr
		}
		if resolved.isEmpty() {
			return nil, &port.APIError{
				Status:  http.StatusUnauthorized,
				Message: "PIK authentication is required; sign in with your PIK account",
				Err:     port.ErrUnauthorized,
			}
		}
		creds = resolved
	}

	if cfg.Offline {
		if body, fetchedAt, ok := c.cacheGetWithMeta(rawURL, true); ok {
			port.RecordFetch(ctx, rawURL, fetchedAt, true)
			return body, nil
		}
		return nil, fmt.Errorf("%w: %s", ErrCacheMiss, rawURL)
	}
	if !bypassCache {
		if body, fetchedAt, ok := c.cacheGetWithMeta(rawURL, false); ok {
			c.logf("cache hit %s", rawURL)
			port.RecordFetch(ctx, rawURL, fetchedAt, true)
			return body, nil
		}
	}

	if !requireAuth && authPublicEnabled() {
		if resolved, credErr := c.resolveCreds(ctx, true, false); credErr == nil && !resolved.isEmpty() {
			creds = resolved
		}
	}

	body, err := c.doWithRetries(ctx, http.MethodGet, rawURL, nil, creds)
	if err == nil {
		port.RecordFetch(ctx, rawURL, time.Now().UTC(), false)
		if !cfg.NoCache {
			c.cachePut(rawURL, body)
		}
		return body, nil
	}

	// Send configured non-interactive credentials on public GETs by default
	// (opt out with PIK_AUTH_PUBLIC=0) and fall back to anonymous when absent
	// or rejected. Never trigger interactive elicitation from a public endpoint.
	if errors.Is(err, ErrUnauthorized) {
		if !creds.isEmpty() {
			if renewed, ok, renewErr := c.renewOn401(ctx, creds, false); ok {
				if body, retryErr := c.doWithRetries(ctx, http.MethodGet, rawURL, nil, renewed); retryErr == nil {
					port.RecordFetch(ctx, rawURL, time.Now().UTC(), false)
					if !cfg.NoCache {
						c.cachePut(rawURL, body)
					}
					return body, nil
				} else {
					return nil, retryErr
				}
			} else if renewErr != nil {
				return nil, renewErr
			}
			if requireAuth {
				return nil, err
			}
			// Fall back to anonymous if a saved token was rejected on a public endpoint.
			if body, retryErr := c.doWithRetries(ctx, http.MethodGet, rawURL, nil, resolvedCreds{}); retryErr == nil {
				port.RecordFetch(ctx, rawURL, time.Now().UTC(), false)
				if !cfg.NoCache {
					c.cachePut(rawURL, body)
				}
				return body, nil
			}
		} else if resolved, credErr := c.resolveCreds(ctx, true, false); credErr == nil && !resolved.isEmpty() {
			body, retryErr := c.doWithRetries(ctx, http.MethodGet, rawURL, nil, resolved)
			if retryErr == nil {
				port.RecordFetch(ctx, rawURL, time.Now().UTC(), false)
				if !cfg.NoCache {
					c.cachePut(rawURL, body)
				}
				return body, nil
			}
			if errors.Is(retryErr, ErrUnauthorized) {
				if renewed, ok, renewErr := c.renewOn401(ctx, resolved, false); ok {
					b, rerr := c.doWithRetries(ctx, http.MethodGet, rawURL, nil, renewed)
					if rerr == nil {
						port.RecordFetch(ctx, rawURL, time.Now().UTC(), false)
					}
					return b, rerr
				} else if renewErr != nil {
					return nil, renewErr
				}
			}
			return nil, retryErr
		}
	}
	if !bypassCache && isStaticReferenceEndpoint(rawURL) && isStaleFallbackError(err) {
		if body, fetchedAt, ok := c.cacheGetWithMeta(rawURL, true); ok {
			c.logf("stale cache fallback %s (err=%v)", rawURL, err)
			port.RecordFetch(ctx, rawURL, fetchedAt, true)
			return body, nil
		}
	}
	return nil, err
}

func (c *Client) doAuthed(ctx context.Context, method, rawURL string, payload []byte, authRequired, allowElicit bool) ([]byte, error) {
	return c.doAuthedContentType(ctx, method, rawURL, payload, "application/json", authRequired, allowElicit)
}

func (c *Client) doAuthedContentType(ctx context.Context, method, rawURL string, payload []byte, contentType string, authRequired, allowElicit bool) ([]byte, error) {
	var creds resolvedCreds
	if authRequired {
		var err error
		creds, err = c.resolveCreds(ctx, true, allowElicit)
		if err != nil {
			return nil, err
		}
	}

	body, err := c.doWithRetriesContentType(ctx, method, rawURL, payload, contentType, creds)
	if err == nil {
		return body, nil
	}

	if authRequired && errors.Is(err, ErrUnauthorized) {
		renewed, ok, renewErr := c.renewOn401(ctx, creds, allowElicit)
		if renewErr != nil {
			return nil, renewErr
		}
		if ok {
			return c.doWithRetriesContentType(ctx, method, rawURL, payload, contentType, renewed)
		}
	}
	return nil, err
}

func (c *Client) doWithRetries(ctx context.Context, method, rawURL string, payload []byte, creds resolvedCreds) ([]byte, error) {
	return c.doWithRetriesContentType(ctx, method, rawURL, payload, "application/json", creds)
}

const failFastRetryAfterThreshold = 6 * time.Second

func (c *Client) recordCooldown(d time.Duration) {
	if d <= 0 {
		return
	}
	until := time.Now().Add(d)
	c.cooldownMu.Lock()
	if until.After(c.cooldownUntil) {
		c.cooldownUntil = until
	}
	c.cooldownMu.Unlock()
}

func (c *Client) remainingCooldown() time.Duration {
	c.cooldownMu.Lock()
	rem := time.Until(c.cooldownUntil)
	c.cooldownMu.Unlock()
	if rem < 0 {
		return 0
	}
	return rem
}

func (c *Client) doWithRetriesContentType(ctx context.Context, method, rawURL string, payload []byte, contentType string, creds resolvedCreds) ([]byte, error) {
	cfg := c.options()
	var lastErr error
	for attempt := 0; attempt <= cfg.MaxRetries; attempt++ {
		if attempt > 0 {
			wait := backoff(attempt, lastErr)
			c.logf("retry %d/%d in %s: %v", attempt, cfg.MaxRetries, wait.Round(time.Millisecond), lastErr)
			if err := sleepCtx(ctx, wait); err != nil {
				return nil, err
			}
		}

		// Global 429 cooldown check: fail fast if remaining cooldown exceeds
		// threshold instead of sending doomed requests or sleeping past MCP timeouts.
		if rem := c.remainingCooldown(); rem > 0 {
			if rem > failFastRetryAfterThreshold {
				secs := int(math.Ceil(rem.Seconds()))
				rounded := rem.Round(time.Second)
				if rounded <= 0 {
					rounded = time.Duration(secs) * time.Second
				}
				c.logLatency("%s %s -> 429 fail-fast (global cooldown %ds remaining)", method, rawURL, secs)
				return nil, &port.APIError{
					Status:     http.StatusTooManyRequests,
					Method:     method,
					Endpoint:   endpointPath(rawURL),
					RetryAfter: rounded,
					Message:    fmt.Sprintf("retry after %s (retry_after_seconds=%d)", rounded, secs),
					Err:        ErrRateLimited,
				}
			}
			c.logf("waiting %s for global cooldown before %s %s", rem.Round(time.Millisecond), method, rawURL)
			if err := sleepCtx(ctx, rem); err != nil {
				return nil, err
			}
		}

		body, status, retryAfter, err := c.doHTTP(ctx, method, rawURL, payload, contentType, creds)
		if err == nil {
			return body, nil
		}
		lastErr = err
		if status == http.StatusTooManyRequests && retryAfter > failFastRetryAfterThreshold {
			secs := int(math.Ceil(retryAfter.Seconds()))
			var apiErr *port.APIError
			if errors.As(err, &apiErr) {
				apiErr.RetryAfter = retryAfter
				if apiErr.Message == "" {
					apiErr.Message = fmt.Sprintf("retry after %s (retry_after_seconds=%d)", retryAfter.Round(time.Second), secs)
					if apiErr.Body != "" {
						apiErr.Message += " — " + apiErr.Body
					}
				}
			}
			return nil, err
		}
		if !retryable(method, status, err) {
			return nil, err
		}
		if status == http.StatusTooManyRequests && retryAfter > 0 {
			lastErr = &retryAfterError{err: err, wait: retryAfter}
		}
	}
	return nil, fmt.Errorf("request failed after %d retries: %w", cfg.MaxRetries, lastErr)
}

type retryAfterError struct {
	err  error
	wait time.Duration
}

func (e *retryAfterError) Error() string { return e.err.Error() }
func (e *retryAfterError) Unwrap() error { return e.err }

func backoff(attempt int, lastErr error) time.Duration {
	var ra *retryAfterError
	if errors.As(lastErr, &ra) && ra.wait > 0 {
		if ra.wait > 60*time.Second {
			return 60 * time.Second
		}
		return ra.wait
	}
	base := time.Second
	if !errors.Is(lastErr, ErrRateLimited) {
		base = 500 * time.Millisecond
	}
	d := base * time.Duration(1<<min(attempt-1, 6))
	if d > 60*time.Second {
		d = 60 * time.Second
	}
	// ±20% jitter so parallel workers do not retry in lockstep.
	jitter := time.Duration((rand.Float64()*0.4 - 0.2) * float64(d))
	return d + jitter
}

// retryable restricts 5xx and network/timeout retries strictly to GET so
// non-GET mutations cannot create duplicate resources or double-charge credits.
func retryable(method string, status int, err error) bool {
	if errors.Is(err, ErrRateLimited) {
		return true
	}
	if method != http.MethodGet {
		return false
	}
	if errors.Is(err, ErrServerError) || status >= 500 {
		return true
	}
	if errors.Is(err, context.Canceled) {
		return false
	}
	// Network/timeout errors have status 0 and no known non-retryable HTTP cause.
	return status == 0 &&
		!errors.Is(err, ErrUnauthorized) &&
		!errors.Is(err, ErrBlocked) &&
		!errors.Is(err, ErrNotFound) &&
		!errors.Is(err, ErrValidation)
}

// doHTTP performs one rate-limited HTTP request. It returns the body, status
// code, and the parsed Retry-After duration on 429.
func (c *Client) doHTTP(ctx context.Context, method, rawURL string, payload []byte, contentType string, creds resolvedCreds) ([]byte, int, time.Duration, error) {
	limiter := c.limiterFor(rawURL)
	c.mu.RLock()
	sem := c.sem
	client := c.http
	c.mu.RUnlock()

	select {
	case sem <- struct{}{}:
		defer func() { <-sem }()
	case <-ctx.Done():
		return nil, 0, 0, ctx.Err()
	}
	if err := limiter.Wait(ctx); err != nil {
		return nil, 0, 0, err
	}

	var bodyReader io.Reader
	if payload != nil {
		bodyReader = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, bodyReader)
	if err != nil {
		return nil, 0, 0, fmt.Errorf("could not create request: %w", err)
	}
	setHeaders(req)
	if payload != nil {
		if strings.TrimSpace(contentType) == "" {
			contentType = "application/json"
		}
		req.Header.Set("Content-Type", contentType)
	}
	creds.applyHeaders(req)

	start := time.Now()
	resp, err := client.Do(req)
	durMS := time.Since(start).Milliseconds()
	if err != nil {
		c.logLatency("%s %s -> error (%dms): %v", method, rawURL, durMS, err)
		var netErr net.Error
		if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
			return nil, 0, 0, &port.APIError{
				Method:   method,
				Endpoint: endpointPath(rawURL),
				Message:  err.Error(),
				Err:      port.ErrTimeout,
			}
		}
		return nil, 0, 0, fmt.Errorf("error fetching data from PIK: %w", err)
	}
	defer resp.Body.Close()
	c.logLatency("%s %s -> %d (%dms)", method, rawURL, resp.StatusCode, durMS)

	endpoint := endpointPath(rawURL)
	retryAfter := parseRetryAfter(resp.Header.Get("Retry-After"))
	switch {
	case resp.StatusCode == http.StatusTooManyRequests:
		if retryAfter > 0 {
			c.recordCooldown(retryAfter)
		}
		snippet := readBoundedSnippet(resp.Body)
		return nil, resp.StatusCode, retryAfter, &port.APIError{
			Status: resp.StatusCode, Method: method, Endpoint: endpoint, Body: snippet, RetryAfter: retryAfter, Err: ErrRateLimited,
		}
	case resp.StatusCode == http.StatusUnauthorized:
		snippet := readBoundedSnippet(resp.Body)
		return nil, resp.StatusCode, 0, &port.APIError{
			Status: resp.StatusCode, Method: method, Endpoint: endpoint, Body: snippet, Err: ErrUnauthorized,
		}
	case resp.StatusCode == http.StatusForbidden:
		snippet := readBoundedSnippet(resp.Body)
		return nil, resp.StatusCode, 0, &port.APIError{
			Status: resp.StatusCode, Method: method, Endpoint: endpoint, Body: snippet, Err: ErrBlocked,
		}
	case resp.StatusCode == http.StatusNotFound:
		snippet := readBoundedSnippet(resp.Body)
		return nil, resp.StatusCode, 0, &port.APIError{
			Status: resp.StatusCode, Method: method, Endpoint: endpoint, Body: snippet, Err: ErrNotFound,
		}
	case resp.StatusCode == http.StatusUnprocessableEntity:
		snippet := readBoundedSnippet(resp.Body)
		return nil, resp.StatusCode, 0, &port.APIError{
			Status: resp.StatusCode, Method: method, Endpoint: endpoint, Body: snippet, Err: ErrValidation,
		}
	case resp.StatusCode >= 500:
		snippet := readBoundedSnippet(resp.Body)
		return nil, resp.StatusCode, 0, &port.APIError{
			Status: resp.StatusCode, Method: method, Endpoint: endpoint, Body: snippet, Err: ErrServerError,
		}
	case resp.StatusCode < 200 || resp.StatusCode >= 300:
		snippet := readBoundedSnippet(resp.Body)
		return nil, resp.StatusCode, 0, &port.APIError{
			Status: resp.StatusCode, Method: method, Endpoint: endpoint, Body: snippet,
		}
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, resp.StatusCode, 0, fmt.Errorf("reading response: %w", err)
	}
	return body, resp.StatusCode, 0, nil
}

func endpointPath(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Path == "" {
		return rawURL
	}
	return u.Path
}

func setHeaders(req *http.Request) {
	req.Header.Set("accept", "application/json, text/plain, */*")
	req.Header.Set("accept-language", "en-US,en;q=0.9")
	req.Header.Set("priority", "u=1, i")
	req.Header.Set("sec-fetch-dest", "empty")
	req.Header.Set("sec-fetch-mode", "cors")
	req.Header.Set("sec-fetch-site", "same-origin")
	req.Header.Set("user-agent", "Mozilla/5.0 (Windows NT 11.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/138.0.0.0 Safari/537.36")
	req.Header.Set("x-xsrf-token", generateXSRFToken())
}

func (c *Client) cacheGet(url string, ignoreTTL bool) ([]byte, bool) {
	body, _, ok := c.cacheGetWithMeta(url, ignoreTTL)
	return body, ok
}

func isCategoryEndpoint(endpoint string) bool {
	return endpoint == "/categories" || strings.HasPrefix(endpoint, "/categories/") || strings.HasPrefix(endpoint, "/category/")
}

func isLocationEndpoint(endpoint string) bool {
	return endpoint == "/country-states" ||
		endpoint == "/countries" ||
		endpoint == "/cities" ||
		strings.HasPrefix(endpoint, "/cities/") ||
		strings.HasPrefix(endpoint, "/cantons/")
}

func isStaticReferenceEndpoint(rawURL string) bool {
	ep := endpointPath(rawURL)
	return isCategoryEndpoint(ep) || isLocationEndpoint(ep)
}

func isStaleFallbackError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	return errors.Is(err, ErrRateLimited) || errors.Is(err, ErrServerError) || errors.Is(err, port.ErrTimeout)
}

func (c *Client) cacheTTLFor(rawURL string, cfg port.HTTPOptions) time.Duration {
	endpoint := endpointPath(rawURL)
	switch {
	case isCategoryEndpoint(endpoint):
		// Category tree and metadata rarely change; cache for 24h in memory & disk.
		return categoryCacheTTL
	case isLocationEndpoint(endpoint):
		// Countries, cantons and cities are effectively static; cache for 7d.
		return locationCacheTTL
	case endpoint == "/search" || strings.HasSuffix(endpoint, "/search"):
		if cfg.CacheTTL > 0 && cfg.CacheTTL < searchCacheTTL {
			return cfg.CacheTTL
		}
		return searchCacheTTL
	case strings.HasPrefix(endpoint, "/listings/") || strings.Contains(endpoint, "/listings/"):
		if cfg.CacheTTL > 0 && cfg.CacheTTL < listingCacheTTL {
			return cfg.CacheTTL
		}
		return listingCacheTTL
	default:
		return cfg.CacheTTL
	}
}

func (c *Client) cacheGetWithMeta(url string, ignoreTTL bool) ([]byte, time.Time, bool) {
	cfg := c.options()
	if cfg.NoCache || c.cache == nil {
		return nil, time.Time{}, false
	}
	ttl := c.cacheTTLFor(url, cfg)
	if ignoreTTL {
		ttl = 0
	}
	return c.cache.getWithMeta(url, ttl)
}

func (c *Client) cachePut(url string, body []byte) {
	cfg := c.options()
	if cfg.NoCache || c.cache == nil {
		return
	}
	c.cache.put(url, body)
}

func (c *Client) invalidateListingCache(listingID int) {
	if c.cache == nil {
		return
	}
	if listingID > 0 {
		listingURL := fmt.Sprintf("%s/listings/%d", c.baseURL(), listingID)
		c.cache.deleteURL(listingURL)
		c.cache.deleteMatching(fmt.Sprintf("/listings/%d", listingID), "/users/")
		return
	}
	c.cache.deleteMatching("/users/")
}

func (c *Client) logf(format string, args ...any) {
	cfg := c.options()
	if cfg.Verbose && cfg.Log != nil {
		fmt.Fprintf(cfg.Log, "pik: "+format+"\n", args...)
	}
}

func (c *Client) logLatency(format string, args ...any) {
	c.mu.RLock()
	cfg := c.cfg
	lw := c.latencyLog
	c.mu.RUnlock()
	if cfg.Verbose && cfg.Log != nil {
		fmt.Fprintf(cfg.Log, "pik: "+format+"\n", args...)
		if lw == cfg.Log {
			return
		}
	}
	if lw != nil {
		fmt.Fprintf(lw, "pik: "+format+"\n", args...)
	}
}

func parseRetryAfter(v string) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	if secs, err := strconv.Atoi(v); err == nil {
		if secs < 0 {
			return 0
		}
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		d := time.Until(t)
		if d > 0 {
			return d
		}
	}
	return 0
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
