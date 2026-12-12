// Package bhposta reads BH Post Express shipment scans from posta.ba.
//
// Contract (checked in a browser, December 2026):
//
//   - The public tracking page is
//     GET https://www.posta.ba/pracenje-posiljaka/?prijemniBroj=<S10 number>.
//   - The page is served behind Google reCAPTCHA: a fresh browser session sees
//     only the reCAPTCHA badge and no tracking content, and no public JSON
//     endpoint or documented API was found.
//
// Because of that the client is OFF by default and only runs when
// PIK_BHPOSTA_TRACKING=1 is set. When posta.ba answers with the reCAPTCHA gate
// the client reports port.ErrCarrierBlocked and makes no attempt to get past
// it; callers then fall back to the OLX.ba order status.
//
// UNVERIFIED: the markup of a successful result was never seen. The parser
// reads the first HTML table whose rows have cells, picks columns by header
// words (datum/vrijeme, mjesto/pošta, status/opis, napomena) and otherwise by
// position (time, location, status, note).
package bhposta

import (
	"context"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
)

const (
	// DefaultBaseURL is posta.ba's site root.
	DefaultBaseURL = "https://www.posta.ba"
	// EnableEnv switches carrier lookups on when set to 1/true/yes/on.
	EnableEnv = "PIK_BHPOSTA_TRACKING"
	// DefaultTTL is how long a successful lookup is reused.
	DefaultTTL = 15 * time.Minute

	maxBodyBytes = 2 << 20
	userAgent    = "pik-mcp (+https://github.com/mustafaGlobal/pik-mcp)"
)

// Client implements port.CarrierTracker for posta.ba.
type Client struct {
	// Enabled must be true for any request to be made.
	Enabled bool
	BaseURL string
	HTTP    *http.Client
	TTL     time.Duration
	Now     func() time.Time

	mu    sync.Mutex
	cache map[string]cacheEntry
}

type cacheEntry struct {
	at  time.Time
	res domain.ShipmentTracking
}

var _ port.CarrierTracker = (*Client)(nil)

// NewFromEnv returns a client that is enabled only when EnableEnv is set.
func NewFromEnv() *Client {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(EnableEnv)))
	return &Client{Enabled: v == "1" || v == "true" || v == "yes" || v == "on"}
}

func (c *Client) baseURL() string {
	if strings.TrimSpace(c.BaseURL) == "" {
		return DefaultBaseURL
	}
	return strings.TrimRight(strings.TrimSpace(c.BaseURL), "/")
}

func (c *Client) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Client) ttl() time.Duration {
	if c.TTL > 0 {
		return c.TTL
	}
	return DefaultTTL
}

// TrackShipment implements port.CarrierTracker.
func (c *Client) TrackShipment(ctx context.Context, trackingNumber string) (domain.ShipmentTracking, error) {
	number, err := domain.ParseTrackingNumber(trackingNumber)
	if err != nil {
		return domain.ShipmentTracking{}, err
	}
	if c == nil || !c.Enabled {
		return domain.ShipmentTracking{}, fmt.Errorf("%w (set %s=1 to read posta.ba)", port.ErrCarrierDisabled, EnableEnv)
	}
	if res, ok := c.cached(number); ok {
		return res, nil
	}
	body, err := c.fetch(ctx, number)
	if err != nil {
		return domain.ShipmentTracking{}, err
	}
	res, err := parseTrackingPage(body, number)
	if err != nil {
		return domain.ShipmentTracking{}, err
	}
	c.store(number, res)
	return copyTracking(res), nil
}

func (c *Client) cached(number string) (domain.ShipmentTracking, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.cache[number]
	if !ok || c.now().Sub(e.at) >= c.ttl() {
		return domain.ShipmentTracking{}, false
	}
	return copyTracking(e.res), true
}

func (c *Client) store(number string, res domain.ShipmentTracking) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cache == nil {
		c.cache = map[string]cacheEntry{}
	}
	c.cache[number] = cacheEntry{at: c.now(), res: copyTracking(res)}
}

func copyTracking(res domain.ShipmentTracking) domain.ShipmentTracking {
	res.Events = append([]domain.ShipmentEvent{}, res.Events...)
	return res
}

func (c *Client) fetch(ctx context.Context, number string) ([]byte, error) {
	u := c.baseURL() + "/pracenje-posiljaka/?prijemniBroj=" + url.QueryEscape(number)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, fmt.Errorf("building posta.ba request: %w", err)
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml")
	req.Header.Set("Accept-Language", "bs,hr;q=0.8,en;q=0.5")
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 15 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetching posta.ba tracking: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	if err != nil {
		return nil, fmt.Errorf("reading posta.ba tracking: %w", err)
	}
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return nil, port.ErrShipmentNotFound
	case resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests:
		return nil, fmt.Errorf("%w (posta.ba answered HTTP %d)", port.ErrCarrierBlocked, resp.StatusCode)
	case resp.StatusCode < 200 || resp.StatusCode > 299:
		return nil, fmt.Errorf("posta.ba answered HTTP %d", resp.StatusCode)
	}
	return body, nil
}

var (
	reScript = regexp.MustCompile(`(?is)<(script|style|noscript)\b[^>]*>.*?</(script|style|noscript)>`)
	reTable  = regexp.MustCompile(`(?is)<table\b[^>]*>(.*?)</table>`)
	reRow    = regexp.MustCompile(`(?is)<tr\b[^>]*>(.*?)</tr>`)
	reCell   = regexp.MustCompile(`(?is)<t([hd])\b[^>]*>(.*?)</t[hd]>`)
	reTag    = regexp.MustCompile(`(?s)<[^>]*>`)
)

type cell struct {
	header bool
	text   string
}

// parseTrackingPage turns a posta.ba result page into a tracking result.
func parseTrackingPage(body []byte, number string) (domain.ShipmentTracking, error) {
	raw := string(body)
	lower := strings.ToLower(raw)
	content := reScript.ReplaceAllString(raw, " ")

	var events []domain.ShipmentEvent
	for _, tm := range reTable.FindAllStringSubmatch(content, -1) {
		events = parseTable(tm[1])
		if len(events) > 0 {
			break
		}
	}
	if len(events) == 0 {
		text := foldText(textOf(content))
		switch {
		case strings.Contains(lower, "recaptcha"):
			return domain.ShipmentTracking{}, fmt.Errorf("%w (reCAPTCHA)", port.ErrCarrierBlocked)
		case containsAny(text, "nema podataka", "nije pronaden", "nije pronadena", "ne postoji", "nepostojeci", "pogresan broj", "no data", "not found"):
			return domain.ShipmentTracking{}, port.ErrShipmentNotFound
		default:
			return domain.ShipmentTracking{}, port.ErrCarrierUnrecognized
		}
	}

	allTimed := true
	for _, e := range events {
		if e.Time == nil {
			allTimed = false
			break
		}
	}
	if allTimed {
		sort.SliceStable(events, func(i, j int) bool { return *events[i].Time < *events[j].Time })
	}
	latest := events[len(events)-1]
	res := domain.ShipmentTracking{
		TrackingNumber: number,
		Carrier:        domain.CarrierBHPostExpress,
		Source:         domain.ShipmentSourceCarrier,
		CurrentStatus:  latest.Status,
		Events:         events,
	}
	if allTimed {
		t := *latest.Time
		res.LastUpdated = &t
	}
	if isDeliveredStatus(latest.Status) {
		yes := true
		res.Delivered = &yes
	}
	return res, nil
}

const (
	colNone = iota
	colTime
	colLocation
	colStatus
	colNote
)

func parseTable(table string) []domain.ShipmentEvent {
	var rows [][]cell
	for _, rm := range reRow.FindAllStringSubmatch(table, -1) {
		var cells []cell
		for _, cm := range reCell.FindAllStringSubmatch(rm[1], -1) {
			cells = append(cells, cell{header: strings.EqualFold(cm[1], "h"), text: textOf(cm[2])})
		}
		if len(cells) > 0 {
			rows = append(rows, cells)
		}
	}
	if len(rows) == 0 {
		return nil
	}
	var columns []int
	if cols, ok := headerColumns(rows[0]); ok {
		columns = cols
		rows = rows[1:]
	}
	var events []domain.ShipmentEvent
	for _, r := range rows {
		cols := columns
		if cols == nil {
			cols = positionalColumns(len(r))
		}
		var e domain.ShipmentEvent
		for i, cl := range r {
			if i >= len(cols) {
				break
			}
			switch cols[i] {
			case colTime:
				e.RawTime = cl.text
			case colLocation:
				e.Location = cl.text
			case colStatus:
				e.Status = cl.text
			case colNote:
				e.Note = cl.text
			}
		}
		if e.Status == "" {
			continue
		}
		if e.RawTime != "" {
			if t, ok := parseScanTime(e.RawTime); ok {
				e.Time = &t
				e.RawTime = ""
			}
		}
		events = append(events, e)
	}
	return events
}

// headerColumns maps a header row's cells to columns. It needs a status
// column and at least one other known column.
func headerColumns(row []cell) ([]int, bool) {
	cols := make([]int, len(row))
	known, status := 0, false
	for i, cl := range row {
		tokens := strings.FieldsFunc(foldText(cl.text), func(r rune) bool { return !unicode.IsLetter(r) })
		cols[i] = colNone
		for _, tok := range tokens {
			switch tok {
			case "datum", "vrijeme", "vreme", "date", "time":
				cols[i] = colTime
			case "mjesto", "mesto", "posta", "lokacija", "jedinica", "location", "office":
				cols[i] = colLocation
			case "status", "opis", "dogadaj", "stanje", "event", "description":
				cols[i] = colStatus
			case "napomena", "note", "info":
				cols[i] = colNote
			default:
				continue
			}
			break
		}
		if cols[i] != colNone {
			known++
		}
		if cols[i] == colStatus {
			status = true
		}
	}
	if !status || known < 2 {
		return nil, false
	}
	return cols, true
}

func positionalColumns(n int) []int {
	switch n {
	case 1:
		return []int{colStatus}
	case 2:
		return []int{colTime, colStatus}
	case 3:
		return []int{colTime, colLocation, colStatus}
	default:
		return []int{colTime, colLocation, colStatus, colNote}
	}
}

var sarajevo = func() *time.Location {
	if loc, err := time.LoadLocation("Europe/Sarajevo"); err == nil {
		return loc
	}
	return time.FixedZone("CET", 3600)
}()

var scanTimeLayouts = []string{
	"02.01.2006 15:04:05",
	"02.01.2006. 15:04:05",
	"02.01.2006 15:04",
	"02.01.2006. 15:04",
	"2.1.2006 15:04:05",
	"2.1.2006 15:04",
	"2006-01-02 15:04:05",
	"2006-01-02 15:04",
	"2006-01-02T15:04:05",
	"02.01.2006.",
	"02.01.2006",
}

// parseScanTime reads a posta.ba local time (Europe/Sarajevo) as UTC RFC3339.
func parseScanTime(s string) (string, bool) {
	s = strings.Join(strings.Fields(s), " ")
	for _, layout := range scanTimeLayouts {
		if t, err := time.ParseInLocation(layout, s, sarajevo); err == nil {
			return t.UTC().Format(time.RFC3339), true
		}
	}
	return "", false
}

func isDeliveredStatus(status string) bool {
	tokens := strings.FieldsFunc(foldText(status), func(r rune) bool { return !unicode.IsLetter(r) })
	delivered := false
	for _, tok := range tokens {
		switch tok {
		case "nije", "ne", "neurucen", "neurucena", "neuspjesno", "neuspjesna", "pokusaj", "vraca", "vracena", "vracen", "not", "failed":
			return false
		case "urucen", "urucena", "uruceno", "isporucen", "isporucena", "isporuceno", "delivered":
			delivered = true
		}
	}
	return delivered
}

// textOf strips tags, decodes entities, drops control characters and
// collapses whitespace.
func textOf(fragment string) string {
	s := html.UnescapeString(reTag.ReplaceAllString(fragment, " "))
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

var folder = strings.NewReplacer("č", "c", "ć", "c", "đ", "d", "š", "s", "ž", "z", "dž", "dz")

func foldText(s string) string {
	return folder.Replace(strings.ToLower(s))
}

// containsAny matches whole phrases: each phrase must sit between word
// boundaries in s.
func containsAny(s string, phrases ...string) bool {
	padded := " " + strings.Join(strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }), " ") + " "
	for _, p := range phrases {
		if strings.Contains(padded, " "+p+" ") {
			return true
		}
	}
	return false
}
