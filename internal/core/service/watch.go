package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/alecthomas/kong"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
)

const (
	defaultWatchMaxPages  = 10
	maxWatchPages         = 50
	maxStoredUnseenEvents = 200
)

// DefaultWatchPath returns the path to watches.json, honoring PIK_CONFIG_DIR
// and falling back to <UserConfigDir>/pik/watches.json.
func DefaultWatchPath() (string, error) {
	if dir := strings.TrimSpace(os.Getenv("PIK_CONFIG_DIR")); dir != "" {
		return filepath.Join(dir, "watches.json"), nil
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("watch config dir: %w", err)
	}
	return filepath.Join(base, "pik", "watches.json"), nil
}

// WatchStore persists named watches and their last-seen listing snapshots.
//
// Every WatchStore for the same file shares one process-wide mutex, so a
// background scheduler run and a concurrent tool call on the same user's
// watches.json serialize their read-modify-write cycles instead of losing
// each other's updates.
type WatchStore struct {
	mu      *sync.Mutex
	path    string
	history *WatchHistoryStore
}

// watchStoreLocks maps a cleaned absolute watches.json path to its mutex.
var watchStoreLocks sync.Map

func watchStoreLock(path string) *sync.Mutex {
	key := filepath.Clean(path)
	if abs, err := filepath.Abs(key); err == nil {
		key = abs
	}
	mu, _ := watchStoreLocks.LoadOrStore(key, &sync.Mutex{})
	return mu.(*sync.Mutex)
}

// NewWatchStore creates a WatchStore backed by path.
func NewWatchStore(path string) *WatchStore {
	return &WatchStore{mu: watchStoreLock(path), path: path}
}

// DefaultWatchStore creates a WatchStore using DefaultWatchPath.
func DefaultWatchStore() (*WatchStore, error) {
	p, err := DefaultWatchPath()
	if err != nil {
		return nil, err
	}
	return NewWatchStore(p), nil
}

// Path returns the backing file path.
func (s *WatchStore) Path() string {
	return s.path
}

// HistoryStore returns the sibling WatchHistoryStore alongside watches.json.
func (s *WatchStore) HistoryStore() *WatchHistoryStore {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.history == nil {
		s.history = NewWatchHistoryStore(WatchHistoryDirForWatchPath(s.path))
	}
	return s.history
}

// Load reads watches.json, returning an empty WatchFile when the file does not exist.
func (s *WatchStore) Load() (*domain.WatchFile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadUnlocked()
}

func (s *WatchStore) loadUnlocked() (*domain.WatchFile, error) {
	raw, err := os.ReadFile(s.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &domain.WatchFile{Watches: map[string]*domain.WatchEntry{}}, nil
		}
		return nil, fmt.Errorf("reading %s: %w", s.path, err)
	}
	var f domain.WatchFile
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", s.path, err)
	}
	if f.Watches == nil {
		f.Watches = map[string]*domain.WatchEntry{}
	}
	for name, e := range f.Watches {
		if e == nil {
			delete(f.Watches, name)
			continue
		}
		if e.Name == "" {
			e.Name = name
		}
		if e.Listings == nil {
			e.Listings = map[string]domain.WatchSnapshot{}
		}
	}
	return &f, nil
}

// Save writes f atomically to watches.json.
func (s *WatchStore) Save(f *domain.WatchFile) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saveUnlocked(f)
}

func (s *WatchStore) saveUnlocked(f *domain.WatchFile) error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return fmt.Errorf("creating config dir: %w", err)
	}
	raw, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".watches-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, s.path); err != nil {
		return err
	}
	return nil
}

// WatchAddOptions configures adding or replacing a named watch.
type WatchAddOptions struct {
	Name          string
	Search        string
	Query         *domain.WatchQuery
	MinDiscount   float64
	Webhooks      []string
	WebhookFormat string
	Force         bool
}

// WatchUpdateOptions configures an in-place update to an existing watch while
// preserving its seen listing snapshots, unseen events, and last run timestamp.
type WatchUpdateOptions struct {
	Name          string
	Search        *string
	Query         *domain.WatchQuery
	MinDiscount   *float64
	Webhooks      *[]string
	WebhookFormat *string
}

// Add validates and persists a watch entry.
func (s *WatchStore) Add(opts WatchAddOptions) (*domain.WatchEntry, error) {
	name := strings.TrimSpace(opts.Name)
	if name == "" {
		return nil, fmt.Errorf("watch name is required")
	}
	if opts.MinDiscount < 0 || opts.MinDiscount >= 100 {
		return nil, fmt.Errorf("min_discount must be between 0 and 99")
	}
	webhookFormat, err := ValidateWebhookFormat(opts.WebhookFormat)
	if err != nil {
		return nil, err
	}
	searchStr := strings.TrimSpace(opts.Search)
	if searchStr == "" && opts.Query == nil {
		return nil, fmt.Errorf("either search flags or structured query fields are required")
	}
	if opts.Query != nil && !opts.Query.HasAny() && searchStr == "" {
		return nil, fmt.Errorf("watch query must specify at least a keyword or filter")
	}
	if opts.Query != nil && (opts.Query.MaxPages < 0 || opts.Query.MaxPages > maxWatchPages) {
		return nil, fmt.Errorf("max_pages must be between 0 and %d", maxWatchPages)
	}
	if searchStr == "" && opts.Query != nil {
		searchStr = opts.Query.DisplayString()
	}

	var webhooks []string
	if len(opts.Webhooks) > 0 {
		webhooks = append([]string(nil), opts.Webhooks...)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.loadUnlocked()
	if err != nil {
		return nil, err
	}
	if _, exists := f.Watches[name]; exists && !opts.Force {
		return nil, fmt.Errorf("watch %q already exists (use force/overwrite to replace it)", name)
	}
	entry := &domain.WatchEntry{
		Name:          name,
		Search:        searchStr,
		Query:         opts.Query,
		MinDiscount:   opts.MinDiscount,
		Webhooks:      webhooks,
		WebhookFormat: webhookFormat,
		Listings:      map[string]domain.WatchSnapshot{},
	}
	f.Watches[name] = entry
	if err := s.saveUnlocked(f); err != nil {
		return nil, err
	}
	return cloneWatchEntry(entry), nil
}

// Update modifies an existing watch in place while preserving its seen listing
// snapshots, unseen events, and last run timestamp.
func (s *WatchStore) Update(opts WatchUpdateOptions) (*domain.WatchEntry, error) {
	name := strings.TrimSpace(opts.Name)
	if name == "" {
		return nil, fmt.Errorf("watch name is required")
	}
	if opts.MinDiscount != nil && (*opts.MinDiscount < 0 || *opts.MinDiscount >= 100) {
		return nil, fmt.Errorf("min_discount must be between 0 and 99")
	}
	var webhookFormat *string
	if opts.WebhookFormat != nil {
		nf, err := ValidateWebhookFormat(*opts.WebhookFormat)
		if err != nil {
			return nil, err
		}
		webhookFormat = &nf
	}
	if opts.Query != nil && (opts.Query.MaxPages < 0 || opts.Query.MaxPages > maxWatchPages) {
		return nil, fmt.Errorf("max_pages must be between 0 and %d", maxWatchPages)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.loadUnlocked()
	if err != nil {
		return nil, err
	}
	entry, ok := f.Watches[name]
	if !ok {
		return nil, fmt.Errorf("watch %q not found", name)
	}

	if opts.Query != nil {
		searchStr := ""
		if opts.Search != nil {
			searchStr = strings.TrimSpace(*opts.Search)
		}
		if !opts.Query.HasAny() && searchStr == "" {
			return nil, fmt.Errorf("watch query must specify at least a keyword or filter")
		}
		if searchStr == "" {
			searchStr = opts.Query.DisplayString()
		}
		qCopy := *opts.Query
		entry.Query = &qCopy
		entry.Search = searchStr
	} else if opts.Search != nil {
		searchStr := strings.TrimSpace(*opts.Search)
		if searchStr == "" {
			return nil, fmt.Errorf("search cannot be empty")
		}
		entry.Search = searchStr
	}

	if opts.MinDiscount != nil {
		entry.MinDiscount = *opts.MinDiscount
	}
	if opts.Webhooks != nil {
		if len(*opts.Webhooks) == 0 {
			entry.Webhooks = nil
		} else {
			entry.Webhooks = append([]string(nil), (*opts.Webhooks)...)
		}
	}
	if webhookFormat != nil {
		entry.WebhookFormat = *webhookFormat
	}

	if err := s.saveUnlocked(f); err != nil {
		return nil, err
	}
	return cloneWatchEntry(entry), nil
}

// List returns all saved watches sorted by name.
func (s *WatchStore) List() ([]domain.WatchInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.loadUnlocked()
	if err != nil {
		return nil, err
	}
	names := sortedWatchNames(f)
	out := make([]domain.WatchInfo, 0, len(names))
	for _, name := range names {
		out = append(out, f.Watches[name].ToInfo())
	}
	return out, nil
}

// LoadEntries returns all saved watch entries sorted by name.
func (s *WatchStore) LoadEntries() ([]*domain.WatchEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.loadUnlocked()
	if err != nil {
		return nil, err
	}
	names := sortedWatchNames(f)
	out := make([]*domain.WatchEntry, 0, len(names))
	for _, name := range names {
		out = append(out, cloneWatchEntry(f.Watches[name]))
	}
	return out, nil
}

// Get returns a single saved watch entry by name.
func (s *WatchStore) Get(name string) (*domain.WatchEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.loadUnlocked()
	if err != nil {
		return nil, err
	}
	e, ok := f.Watches[name]
	if !ok {
		return nil, fmt.Errorf("watch %q not found", name)
	}
	return cloneWatchEntry(e), nil
}

// Remove deletes a saved watch by name.
func (s *WatchStore) Remove(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.loadUnlocked()
	if err != nil {
		return err
	}
	if _, ok := f.Watches[name]; !ok {
		return fmt.Errorf("watch %q not found", name)
	}
	delete(f.Watches, name)
	return s.saveUnlocked(f)
}

// MarkSeen clears unseen events for the named watch (or all watches if name is empty).
func (s *WatchStore) MarkSeen(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.loadUnlocked()
	if err != nil {
		return err
	}
	if name == "" {
		for _, e := range f.Watches {
			e.UnseenEvents = nil
		}
		return s.saveUnlocked(f)
	}
	e, ok := f.Watches[name]
	if !ok {
		return fmt.Errorf("watch %q not found", name)
	}
	e.UnseenEvents = nil
	return s.saveUnlocked(f)
}

func sortedWatchNames(f *domain.WatchFile) []string {
	names := make([]string, 0, len(f.Watches))
	for name := range f.Watches {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func cloneWatchEntry(e *domain.WatchEntry) *domain.WatchEntry {
	if e == nil {
		return nil
	}
	cp := *e
	if e.Query != nil {
		q := *e.Query
		q.OrKeywords = append([]string(nil), e.Query.OrKeywords...)
		q.CategoryIDs = append([]int(nil), e.Query.CategoryIDs...)
		q.BrandIDs = append([]int(nil), e.Query.BrandIDs...)
		q.ModelIDs = append([]int(nil), e.Query.ModelIDs...)
		q.CantonIDs = append([]int(nil), e.Query.CantonIDs...)
		q.CityIDs = append([]int(nil), e.Query.CityIDs...)
		q.AttrSpecs = append([]string(nil), e.Query.AttrSpecs...)
		q.DescContains = append([]string(nil), e.Query.DescContains...)
		q.DescExcludes = append([]string(nil), e.Query.DescExcludes...)
		q.TitleContains = append([]string(nil), e.Query.TitleContains...)
		q.ExcludeTitle = append([]string(nil), e.Query.ExcludeTitle...)
		q.Require = append([]string(nil), e.Query.Require...)
		cp.Query = &q
	}
	if len(e.Webhooks) > 0 {
		cp.Webhooks = append([]string(nil), e.Webhooks...)
	}
	cp.Listings = make(map[string]domain.WatchSnapshot, len(e.Listings))
	for k, v := range e.Listings {
		cp.Listings[k] = v
	}
	if len(e.UnseenEvents) > 0 {
		cp.UnseenEvents = append([]domain.WatchEvent(nil), e.UnseenEvents...)
	}
	return &cp
}

// WatchSearchFunc executes a WatchEntry's search and returns matching listings.
// Callers such as the CLI can supply this to support adapter-specific flags
// while falling back to ExecuteWatchQuery for structured WatchQuery watches.
type WatchSearchFunc func(ctx context.Context, gateway port.PikGateway, entry *domain.WatchEntry) ([]domain.Ad, error)

// WatchRunOptions configures Watch execution and optional deal benchmarking.
type WatchRunOptions struct {
	MinDiscount  *float64
	SearchRunner WatchSearchFunc
	Now          func() time.Time
	HistoryStore *WatchHistoryStore
	Verbose      bool
	OnProgress   func(done, total int, watchName string)
}

// RunWatch executes one named watch, computes diffs against its last snapshot,
// optionally benchmarks new/price-dropped ads against market medians, and
// persists the updated snapshot and unseen events.
func RunWatch(ctx context.Context, gateway port.PikGateway, store *WatchStore, name string, opts WatchRunOptions) (domain.WatchRunResult, error) {
	if store == nil {
		var err error
		store, err = DefaultWatchStore()
		if err != nil {
			return domain.WatchRunResult{}, err
		}
	}
	entry, err := store.Get(name)
	if err != nil {
		return domain.WatchRunResult{}, err
	}
	return runWatchEntry(ctx, gateway, store, entry, opts)
}

// RunAllWatches evaluates all saved watches sequentially in one paced pass
// (sharing gateway rate limiter and HTTP cache across watches). Per-watch errors
// are captured in WatchRunAllResult.Errors so one broken watch does not abort
// the remaining watches.
func RunAllWatches(ctx context.Context, gateway port.PikGateway, store *WatchStore, opts WatchRunOptions) (domain.WatchRunAllResult, error) {
	if store == nil {
		var err error
		store, err = DefaultWatchStore()
		if err != nil {
			return domain.WatchRunAllResult{}, err
		}
	}
	entries, err := store.LoadEntries()
	if err != nil {
		return domain.WatchRunAllResult{}, err
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	out := domain.WatchRunAllResult{
		SchemaVersion: domain.SchemaVersion,
		RanAt:         nowFn().UTC().Format(time.RFC3339),
		Watches:       make([]domain.WatchRunResult, 0, len(entries)),
		Events:        make([]domain.WatchEvent, 0),
	}
	total := len(entries)
	for i, entry := range entries {
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		res, err := runWatchEntry(ctx, gateway, store, entry, opts)
		if err != nil {
			out.Errors = append(out.Errors, domain.WatchRunError{
				Watch: entry.Name,
				Error: err.Error(),
			})
			if opts.OnProgress != nil {
				opts.OnProgress(i+1, total, entry.Name)
			}
			continue
		}
		out.Watches = append(out.Watches, res)
		out.Events = append(out.Events, res.Events...)
		if opts.OnProgress != nil {
			opts.OnProgress(i+1, total, entry.Name)
		}
	}
	return out, nil
}

func runWatchEntry(ctx context.Context, gateway port.PikGateway, store *WatchStore, entry *domain.WatchEntry, opts WatchRunOptions) (domain.WatchRunResult, error) {
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn().UTC()

	minDiscount := entry.MinDiscount
	if opts.MinDiscount != nil {
		minDiscount = *opts.MinDiscount
	}
	if minDiscount < 0 || minDiscount >= 100 {
		return domain.WatchRunResult{}, fmt.Errorf("min_discount must be between 0 and 99")
	}

	ads, resolvedQuery, err := executeEntrySearch(ctx, gateway, entry, opts.SearchRunner)
	if err != nil {
		return domain.WatchRunResult{}, err
	}

	nextSnap, events := domain.ComputeWatchDiff(entry.Name, entry.Listings, ads, now)

	dealCount := 0
	if minDiscount > 0 && len(events) > 0 {
		dealCount = annotateWatchDeals(ctx, gateway, resolvedQuery, ads, events, minDiscount)
	}

	var newCount, priceCount, removedCount int
	for _, ev := range events {
		switch ev.Type {
		case domain.WatchEventNew:
			newCount++
		case domain.WatchEventPriceChanged:
			priceCount++
		case domain.WatchEventRemoved:
			removedCount++
		}
	}

	// Persist snapshot and append alertable events to unseen_events atomically.
	store.mu.Lock()
	file, loadErr := store.loadUnlocked()
	if loadErr != nil {
		store.mu.Unlock()
		return domain.WatchRunResult{}, loadErr
	}
	// The watch may have been removed (watch_remove / `pik watch rm`) or
	// replaced with a different search while this run was in flight. Do not
	// resurrect a removed watch or overwrite a replaced watch's snapshot with
	// results computed for the old search.
	var saveErr error
	persistedOK := false
	if persisted, ok := file.Watches[entry.Name]; ok && sameWatchSearch(persisted, entry) {
		persisted.Listings = nextSnap
		persisted.LastRun = now.Format(time.RFC3339)
		persisted.UnseenEvents = mergeUnseenEvents(persisted.UnseenEvents, events)
		saveErr = store.saveUnlocked(file)
		persistedOK = saveErr == nil
	}
	store.mu.Unlock()
	if saveErr != nil {
		return domain.WatchRunResult{}, saveErr
	}

	if persistedOK {
		hist := opts.HistoryStore
		if hist == nil {
			hist = store.HistoryStore()
		}
		if opts.Verbose && hist.Warn == nil {
			hist.Warn = os.Stderr
		}
		if err := hist.RecordWatchRun(entry.Name, events, ads, now); err != nil && hist.Warn != nil {
			fmt.Fprintf(hist.Warn, "watch-history warning (%s): %v\n", entry.Name, err)
		}
	}

	return domain.WatchRunResult{
		SchemaVersion: domain.SchemaVersion,
		Watch:         entry.Name,
		RanAt:         now.Format(time.RFC3339),
		TotalListings: len(nextSnap),
		Events:        events,
		NewCount:      newCount,
		PriceChanged:  priceCount,
		RemovedCount:  removedCount,
		DealCount:     dealCount,
	}, nil
}

// sameWatchSearch reports whether two entries for the same name describe the
// same search, i.e. the stored watch was not replaced during a run.
func sameWatchSearch(a, b *domain.WatchEntry) bool {
	if a.Search != b.Search || (a.Query == nil) != (b.Query == nil) {
		return false
	}
	if a.Query == nil {
		return true
	}
	ja, errA := json.Marshal(a.Query)
	jb, errB := json.Marshal(b.Query)
	return errA == nil && errB == nil && bytes.Equal(ja, jb)
}

func executeEntrySearch(ctx context.Context, gateway port.PikGateway, entry *domain.WatchEntry, customRunner WatchSearchFunc) ([]domain.Ad, domain.WatchQuery, error) {
	if entry.Query != nil {
		ads, err := ExecuteWatchQuery(ctx, gateway, *entry.Query)
		return ads, *entry.Query, err
	}
	if customRunner != nil {
		ads, err := customRunner(ctx, gateway, entry)
		if err != nil {
			return nil, domain.WatchQuery{}, err
		}
		q, _ := ParseWatchSearchString(ctx, gateway, entry.Search)
		return ads, q, nil
	}
	q, err := ParseWatchSearchString(ctx, gateway, entry.Search)
	if err != nil {
		return nil, domain.WatchQuery{}, fmt.Errorf("watch %q has invalid search: %w", entry.Name, err)
	}
	ads, err := ExecuteWatchQuery(ctx, gateway, q)
	return ads, q, err
}

func mergeUnseenEvents(existing, incoming []domain.WatchEvent) []domain.WatchEvent {
	if len(incoming) == 0 {
		return existing
	}
	alertable := make([]domain.WatchEvent, 0, len(incoming))
	for _, ev := range incoming {
		if ev.IsAlertable() {
			alertable = append(alertable, ev)
		}
	}
	if len(alertable) == 0 {
		return existing
	}

	type eventKey struct {
		id  int
		typ string
	}
	byKey := make(map[eventKey]domain.WatchEvent, len(existing)+len(alertable))
	order := make([]eventKey, 0, len(existing)+len(alertable))
	for _, ev := range existing {
		k := eventKey{id: ev.ID, typ: ev.Type}
		if _, seen := byKey[k]; !seen {
			order = append(order, k)
		}
		byKey[k] = ev
	}
	for _, ev := range alertable {
		k := eventKey{id: ev.ID, typ: ev.Type}
		if _, seen := byKey[k]; !seen {
			order = append(order, k)
		}
		byKey[k] = ev
	}
	merged := make([]domain.WatchEvent, 0, len(order))
	for _, k := range order {
		merged = append(merged, byKey[k])
	}
	if len(merged) > maxStoredUnseenEvents {
		merged = merged[len(merged)-maxStoredUnseenEvents:]
	}
	return merged
}

func annotateWatchDeals(
	ctx context.Context,
	gateway port.PikGateway,
	query domain.WatchQuery,
	allAds []domain.Ad,
	events []domain.WatchEvent,
	minDiscount float64,
) int {
	adByID := make(map[int]domain.Ad, len(allAds))
	for _, ad := range allAds {
		adByID[ad.ID] = ad
	}

	var candidates []domain.Ad
	for _, ev := range events {
		if !ev.IsAlertable() {
			continue
		}
		if ad, ok := adByID[ev.ID]; ok && ad.Price > 0 {
			candidates = append(candidates, ad)
		}
	}
	if len(candidates) == 0 {
		return 0
	}

	dealsByID := map[int]domain.DealItem{}
	// Real-estate categories benchmark KM/m2 across peers in the same category/condition.
	allRE := len(query.CategoryIDs) > 0
	for _, cid := range query.CategoryIDs {
		if !domain.IsRealEstateCategory(cid) {
			allRE = false
			break
		}
	}
	if allRE && len(allAds) >= 3 {
		for _, d := range domain.EvaluateUnitDeals(allAds, nil, minDiscount, 0) {
			dealsByID[d.ID] = d
		}
	} else {
		availMode := domain.AvailabilityAvailable
		if query.IncludeSold {
			availMode = domain.AvailabilityAll
		}
		req := DealsRequest{
			Keyword:     query.Keyword,
			CategoryIDs: query.CategoryIDs,
			BrandIDs:    query.BrandIDs,
			ModelIDs:    query.ModelIDs,
			MinDiscount: minDiscount,
		}
		matched, _ := benchmarkPriceCandidates(ctx, gateway, candidates, nil, req, availMode, nil)
		for _, m := range matched {
			if m.deal != nil {
				dealsByID[m.deal.ID] = *m.deal
			}
		}
	}

	dealCount := 0
	for i := range events {
		if !events[i].IsAlertable() {
			continue
		}
		d, ok := dealsByID[events[i].ID]
		if !ok {
			continue
		}
		unit := "KM"
		if d.BenchmarkUnit != "" {
			unit = d.BenchmarkUnit
		}
		events[i].IsDeal = true
		events[i].Deal = &domain.WatchDealMatch{
			BenchmarkPrice: d.MarketMedian,
			DiscountPct:    d.VsMarketPct,
			PeerCount:      d.MarketSamples,
			BenchmarkScope: d.BenchmarkQuery,
			Unit:           unit,
		}
		dealCount++
	}
	return dealCount
}

// ExecuteWatchQuery runs a structured WatchQuery against gateway and returns
// enriched, filtered, and deduplicated ads.
func ExecuteWatchQuery(ctx context.Context, gateway port.PikGateway, q domain.WatchQuery) ([]domain.Ad, error) {
	var singleCat *int
	if len(q.CategoryIDs) == 1 {
		v := q.CategoryIDs[0]
		singleCat = &v
	} else if len(q.CategoryIDs) > 1 && (len(q.AttrSpecs) > 0 || len(q.ModelIDs) > 0) {
		return nil, fmt.Errorf("--attr and --model require a single category")
	}

	catFilters, err := ResolveCategoryFilters(ctx, gateway, singleCat, q.AttrSpecs, DerivedFilterInput{
		Fuel:         q.Fuel,
		Transmission: q.Transmission,
		MinYear:      q.MinYear,
		MaxYear:      q.MaxYear,
		MinKM:        q.MinKM,
		MaxKM:        q.MaxKM,
		MinPower:     q.MinPower,
		MaxPower:     q.MaxPower,
	}, nil)
	if err != nil {
		return nil, err
	}

	availMode := domain.AvailabilityAvailable
	switch {
	case q.OnlySold:
		availMode = domain.AvailabilitySold
	case q.IncludeSold:
		availMode = domain.AvailabilityAll
	}

	citiesByID := LoadAllCities(ctx, gateway)
	catNames := LoadCategoryNames(ctx, gateway)
	var targetCities, otherCities []string
	if q.StrictCity && len(q.CityIDs) > 0 {
		targetCities, otherCities = ResolveStrictCityNames(ctx, gateway, q.CityIDs, citiesByID)
	}

	filters := domain.ListingFilters{
		Availability:   availMode,
		Fuel:           q.Fuel,
		Transmission:   q.Transmission,
		MinYear:        q.MinYear,
		MaxYear:        q.MaxYear,
		MinKM:          q.MinKM,
		MaxKM:          q.MaxKM,
		MinPower:       q.MinPower,
		MaxPower:       q.MaxPower,
		MinRAMGB:       q.MinRAMGB,
		MaxRAMGB:       q.MaxRAMGB,
		MinSSDGB:       q.MinSSDGB,
		CPU:            q.CPU,
		MinCPUGen:      q.MinCPUGen,
		RAMType:        q.RAMType,
		SellerType:     q.SellerType,
		MinPhotos:      q.MinPhotos,
		HasDescription: q.HasDescription,
		OnlyDiscounted: q.OnlyDiscounted,
		MinDiscount:    q.QueryMinDiscount,
		ExcludeNoise:   q.ExcludeNoise,
		ExcludeForeign: q.ExcludeForeign,
		HasPrice:       q.HasPrice,
		StrictCity:     q.StrictCity,
		TargetCities:   targetCities,
		OtherCities:    otherCities,
		DescContains:   q.DescContains,
		DescExcludes:   q.DescExcludes,
		TitleContains:  q.TitleContains,
		ExcludeTitle:   q.ExcludeTitle,
		Require:        q.Require,
		Delivery:       q.Delivery,
		AttrChecks:     catFilters.ClientAttrChecks,
	}

	maxPages := q.MaxPages
	if maxPages <= 0 {
		maxPages = defaultWatchMaxPages
	}
	if maxPages > maxWatchPages {
		maxPages = maxWatchPages
	}

	keywords := make([]string, 0, 1+len(q.OrKeywords))
	if kw := strings.TrimSpace(q.Keyword); kw != "" {
		keywords = append(keywords, kw)
	}
	for _, okw := range q.OrKeywords {
		if okw = strings.TrimSpace(okw); okw != "" {
			keywords = append(keywords, okw)
		}
	}
	if len(keywords) == 0 {
		keywords = []string{""}
	}

	var catPtrs []*int
	if len(q.CategoryIDs) == 0 {
		catPtrs = []*int{nil}
	} else {
		for _, id := range q.CategoryIDs {
			v := id
			catPtrs = append(catPtrs, &v)
		}
	}

	seen := map[int]bool{}
	var ads []domain.Ad
	for _, catPtr := range catPtrs {
		for _, kw := range keywords {
			for page := 1; page <= maxPages; page++ {
				sq := domain.SearchQuery{
					Keyword:          kw,
					CategoryID:       catPtr,
					BrandIDs:         q.BrandIDs,
					ModelIDs:         q.ModelIDs,
					PriceFrom:        q.PriceFrom,
					PriceTo:          q.PriceTo,
					CantonIDs:        q.CantonIDs,
					CityIDs:          q.CityIDs,
					ServerAttributes: catFilters.ServerAttrs,
					State:            q.State,
					ListingType:      q.ListingType,
					SortBy:           q.SortBy,
					SortOrder:        q.SortOrder,
					PerPage:          domain.MaxPerPage,
					Page:             page,
				}
				if len(q.BrandIDs) == 1 {
					v := q.BrandIDs[0]
					sq.BrandID = &v
				}
				if len(q.ModelIDs) == 1 {
					v := q.ModelIDs[0]
					sq.ModelID = &v
				}
				if len(q.CantonIDs) == 1 {
					v := q.CantonIDs[0]
					sq.CantonID = &v
				}
				if len(q.CityIDs) == 1 {
					v := q.CityIDs[0]
					sq.CityID = &v
				}

				sr, err := gateway.SearchAds(ctx, sq)
				if err != nil {
					return nil, err
				}
				for _, ad := range sr.Ads {
					if seen[ad.ID] {
						continue
					}
					seen[ad.ID] = true
					if catPtr != nil && ad.CategoryID == 0 {
						ad.CategoryID = *catPtr
					}
					ads = append(ads, ad)
				}
				if sr.Meta.LastPage <= 0 || page >= sr.Meta.LastPage || len(sr.Ads) == 0 {
					break
				}
			}
		}
	}

	EnrichAds(ads, citiesByID)
	fillCategoryNames(ads, catNames)
	if singleCat != nil {
		bm := loadBrandNames(ctx, gateway, *singleCat)
		for i := range ads {
			if ads[i].BrandName == "" && ads[i].BrandID != 0 {
				ads[i].BrandName = bm[ads[i].BrandID]
			}
		}
	}

	needDetails := catFilters.NeedDetails || q.HasDescription || len(q.DescContains) > 0 ||
		len(q.DescExcludes) > 0 || len(q.Require) > 0 || q.Delivery
	var details map[int]*domain.ListingDetail
	if needDetails {
		pre := domain.ApplyPreDetailFilters(ads, filters)
		ads = pre.Ads
		details = HydrateDetails(ctx, gateway, ads, defaultHydrateConcurrency, nil, nil)
	}

	ads = domain.ApplyFilters(ads, details, filters).Ads

	dedupe := true
	if q.Dedupe != nil {
		dedupe = *q.Dedupe
	}
	if dedupe || q.DedupeCrossSeller {
		ads = domain.DedupeWithOptions(ads, false, domain.DedupeOptions{
			CrossSeller: q.DedupeCrossSeller,
		}).Ads
	}
	return ads, nil
}

type watchFlagSpec struct {
	Keyword           string   `arg:"" optional:""`
	Or                []string `name:"or" sep:"none"`
	Category          []string `name:"category" short:"c"`
	Brand             []string `name:"brand"`
	Model             []string `name:"model"`
	PriceFrom         *int     `name:"price-from"`
	PriceTo           *int     `name:"price-to"`
	BudgetEUR         int      `name:"budget-eur"`
	Canton            []string `name:"canton"`
	Cantons           string   `name:"cantons"`
	City              []string `name:"city"`
	Attr              []string `name:"attr" sep:"none"`
	State             string   `name:"state"`
	ListingType       string   `name:"listing-type"`
	SortBy            string   `name:"sort-by"`
	SortOrder         string   `name:"sort-order"`
	PerPage           int      `name:"per-page"`
	Page              int      `name:"page" short:"p"`
	All               bool     `name:"all"`
	MaxPages          int      `name:"max-pages"`
	Limit             int      `name:"limit"`
	Fuel              string   `name:"fuel"`
	Transmission      string   `name:"transmission"`
	MinYear           *int     `name:"min-year"`
	MaxYear           *int     `name:"max-year"`
	MinKM             *int     `name:"min-km"`
	MaxKM             *int     `name:"max-km"`
	MinPower          *int     `name:"min-power"`
	MaxPower          *int     `name:"max-power"`
	MinHP             *int     `name:"min-hp"`
	MaxHP             *int     `name:"max-hp"`
	SellerType        string   `name:"seller-type"`
	MinPhotos         int      `name:"min-photos"`
	HasDescription    bool     `name:"has-description"`
	DescContains      []string `name:"desc-contains"`
	DescExcludes      []string `name:"desc-excludes"`
	TitleContains     []string `name:"title-contains" aliases:"title-regex"`
	ExcludeTitle      []string `name:"exclude-title"`
	Require           []string `name:"require"`
	Delivery          bool     `name:"delivery"`
	HasPrice          bool     `name:"has-price"`
	StrictCity        bool     `name:"strict-city"`
	ExcludeNoise      bool     `name:"exclude-noise" aliases:"clean,working-only"`
	ExcludeForeign    bool     `name:"exclude-foreign"`
	OnlyDiscounted    bool     `name:"only-discounted"`
	MinDiscount       float64  `name:"min-discount"`
	Dedupe            bool     `name:"dedupe" default:"true" negatable:""`
	DedupeCrossSeller bool     `name:"dedupe-cross-seller"`
	IncludeSold       bool     `name:"include-sold"`
	OnlySold          bool     `name:"only-sold"`
	Available         bool     `name:"available"`
}

// ParseWatchSearchString parses a CLI-style watch --search flag string into a
// structured domain.WatchQuery, resolving category/canton/city/brand/model
// names against gateway when non-numeric.
func ParseWatchSearchString(ctx context.Context, gateway port.PikGateway, raw string) (domain.WatchQuery, error) {
	args, err := SplitShellArgs(raw)
	if err != nil {
		return domain.WatchQuery{}, err
	}
	var spec watchFlagSpec
	parser, err := kong.New(&spec, kong.Name("pik search"))
	if err != nil {
		return domain.WatchQuery{}, err
	}
	if _, err := parser.Parse(args); err != nil {
		return domain.WatchQuery{}, err
	}

	catIDs, err := resolveCSVIntsOrNames(spec.Category, func(name string) (int, error) {
		return resolveCategoryByName(ctx, gateway, name)
	})
	if err != nil {
		return domain.WatchQuery{}, err
	}

	cantonInputs := append([]string{}, spec.Canton...)
	if spec.Cantons != "" {
		cantonInputs = append(cantonInputs, spec.Cantons)
	}
	var cantonIDs []int
	if !hasAllToken(cantonInputs) {
		cantonIDs, err = resolveCSVIntsOrNames(cantonInputs, func(name string) (int, error) {
			return resolveCantonByName(ctx, gateway, name)
		})
		if err != nil {
			return domain.WatchQuery{}, err
		}
	}

	cityIDs, err := resolveCSVIntsOrNames(spec.City, func(name string) (int, error) {
		return resolveCityByName(ctx, gateway, name)
	})
	if err != nil {
		return domain.WatchQuery{}, err
	}

	var singleCat int
	if len(catIDs) == 1 {
		singleCat = catIDs[0]
	}
	brandIDs, err := resolveCSVIntsOrNames(spec.Brand, func(name string) (int, error) {
		if singleCat == 0 {
			return 0, fmt.Errorf("--brand %q requires a single -c category", name)
		}
		return resolveBrandByName(ctx, gateway, singleCat, name)
	})
	if err != nil {
		return domain.WatchQuery{}, err
	}

	modelIDs, err := resolveCSVIntsOrNames(spec.Model, func(name string) (int, error) {
		if singleCat == 0 || len(brandIDs) != 1 {
			return 0, fmt.Errorf("--model %q requires a single -c category and single --brand", name)
		}
		return resolveModelByName(ctx, gateway, singleCat, brandIDs[0], name)
	})
	if err != nil {
		return domain.WatchQuery{}, err
	}

	priceTo := spec.PriceTo
	if spec.BudgetEUR > 0 {
		km := domain.RoundKM(domain.EURToKM(float64(spec.BudgetEUR)))
		if priceTo == nil || *priceTo <= 0 || km < *priceTo {
			priceTo = &km
		}
	}
	minPower, maxPower := domain.ResolvePowerBounds(spec.MinPower, spec.MaxPower, spec.MinHP, spec.MaxHP)
	dedupe := spec.Dedupe
	maxPages := spec.MaxPages
	if spec.All && maxPages == 0 {
		maxPages = maxWatchPages
	}

	return domain.WatchQuery{
		Keyword:           spec.Keyword,
		OrKeywords:        spec.Or,
		CategoryIDs:       catIDs,
		BrandIDs:          brandIDs,
		ModelIDs:          modelIDs,
		PriceFrom:         spec.PriceFrom,
		PriceTo:           priceTo,
		CantonIDs:         cantonIDs,
		CityIDs:           cityIDs,
		AttrSpecs:         spec.Attr,
		State:             strings.ToLower(strings.TrimSpace(spec.State)),
		ListingType:       strings.ToLower(strings.TrimSpace(spec.ListingType)),
		SortBy:            strings.ToLower(strings.TrimSpace(spec.SortBy)),
		SortOrder:         strings.ToLower(strings.TrimSpace(spec.SortOrder)),
		Fuel:              spec.Fuel,
		Transmission:      spec.Transmission,
		MinYear:           spec.MinYear,
		MaxYear:           spec.MaxYear,
		MinKM:             spec.MinKM,
		MaxKM:             spec.MaxKM,
		MinPower:          minPower,
		MaxPower:          maxPower,
		SellerType:        strings.ToLower(strings.TrimSpace(spec.SellerType)),
		MinPhotos:         spec.MinPhotos,
		HasDescription:    spec.HasDescription,
		DescContains:      spec.DescContains,
		DescExcludes:      spec.DescExcludes,
		TitleContains:     spec.TitleContains,
		ExcludeTitle:      spec.ExcludeTitle,
		Require:           spec.Require,
		Delivery:          spec.Delivery,
		HasPrice:          spec.HasPrice,
		StrictCity:        spec.StrictCity,
		ExcludeNoise:      spec.ExcludeNoise,
		ExcludeForeign:    spec.ExcludeForeign,
		OnlyDiscounted:    spec.OnlyDiscounted,
		QueryMinDiscount:  spec.MinDiscount,
		Dedupe:            &dedupe,
		DedupeCrossSeller: spec.DedupeCrossSeller,
		IncludeSold:       spec.IncludeSold,
		OnlySold:          spec.OnlySold,
		MaxPages:          maxPages,
	}, nil
}

// SplitShellArgs splits a command-line string into tokens, honoring single/double quotes.
func SplitShellArgs(s string) ([]string, error) {
	var (
		out   []string
		cur   strings.Builder
		quote rune
		esc   bool
	)
	flush := func() {
		if cur.Len() > 0 {
			out = append(out, cur.String())
			cur.Reset()
		}
	}
	for _, r := range s {
		switch {
		case esc:
			cur.WriteRune(r)
			esc = false
		case r == '\\' && quote != '\'':
			esc = true
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote = r
		case r == ' ' || r == '\t' || r == '\n':
			flush()
		default:
			cur.WriteRune(r)
		}
	}
	if quote != 0 {
		return nil, fmt.Errorf("unterminated quote")
	}
	flush()
	return out, nil
}

func hasAllToken(values []string) bool {
	for _, v := range values {
		for _, p := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(p), "all") {
				return true
			}
		}
	}
	return false
}

func resolveCSVIntsOrNames(values []string, byName func(string) (int, error)) ([]int, error) {
	var out []int
	seen := map[int]bool{}
	for _, raw := range values {
		for _, part := range strings.Split(raw, ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			var id int
			if n, err := strconv.Atoi(part); err == nil {
				id = n
			} else {
				var err error
				id, err = byName(part)
				if err != nil {
					return nil, err
				}
			}
			if !seen[id] {
				seen[id] = true
				out = append(out, id)
			}
		}
	}
	return out, nil
}

func resolveCategoryByName(ctx context.Context, gateway port.PikGateway, name string) (int, error) {
	cats, err := gateway.Categories(ctx)
	if err != nil {
		return 0, fmt.Errorf("loading categories: %w", err)
	}
	want := domain.NormaliseText(name)
	var exact, partial []domain.Category
	var walk func([]domain.Category)
	walk = func(list []domain.Category) {
		for _, c := range list {
			n := domain.NormaliseText(c.Name)
			switch {
			case n == want:
				exact = append(exact, c)
			case strings.Contains(n, want):
				partial = append(partial, c)
			}
			if len(c.SubCategories) > 0 {
				walk(c.SubCategories)
			}
		}
	}
	walk(cats)
	matches := exact
	if len(matches) == 0 {
		matches = partial
	}
	if len(matches) == 0 {
		return 0, fmt.Errorf("unknown category %q", name)
	}
	if len(matches) > 1 {
		return 0, fmt.Errorf("ambiguous category %q", name)
	}
	return matches[0].ID, nil
}

func resolveCantonByName(ctx context.Context, gateway port.PikGateway, name string) (int, error) {
	countries, err := gateway.Locations(ctx)
	if err != nil {
		return 0, fmt.Errorf("loading locations: %w", err)
	}
	want := domain.NormaliseText(name)
	for _, co := range countries {
		for _, ca := range co.Cantons {
			if domain.NormaliseText(ca.Name) == want {
				return ca.ID, nil
			}
		}
	}
	for _, co := range countries {
		for _, ca := range co.Cantons {
			if strings.Contains(domain.NormaliseText(ca.Name), want) {
				return ca.ID, nil
			}
		}
	}
	return 0, fmt.Errorf("unknown canton %q", name)
}

func resolveCityByName(ctx context.Context, gateway port.PikGateway, name string) (int, error) {
	_, byID, err := LoadCityHierarchy(ctx, gateway)
	if err != nil {
		return 0, fmt.Errorf("loading cities: %w", err)
	}
	want := domain.NormaliseText(name)
	for id, info := range byID {
		if domain.NormaliseText(info.City.Name) == want {
			return id, nil
		}
	}
	for id, info := range byID {
		if strings.Contains(domain.NormaliseText(info.City.Name), want) {
			return id, nil
		}
	}
	return 0, fmt.Errorf("unknown city %q", name)
}

func resolveBrandByName(ctx context.Context, gateway port.PikGateway, catID int, name string) (int, error) {
	brands, _, err := gateway.Brands(ctx, catID)
	if err != nil {
		return 0, fmt.Errorf("loading brands: %w", err)
	}
	want := domain.NormaliseText(name)
	for _, b := range brands {
		if domain.NormaliseText(b.Name) == want {
			return b.ID, nil
		}
	}
	for _, b := range brands {
		if strings.Contains(domain.NormaliseText(b.Name), want) {
			return b.ID, nil
		}
	}
	return 0, fmt.Errorf("unknown brand %q in category %d", name, catID)
}

func resolveModelByName(ctx context.Context, gateway port.PikGateway, catID, brandID int, name string) (int, error) {
	models, err := gateway.Models(ctx, catID, brandID)
	if err != nil {
		return 0, fmt.Errorf("loading models: %w", err)
	}
	want := domain.NormaliseText(name)
	for _, m := range models {
		if domain.NormaliseText(m.Name) == want {
			return m.ID, nil
		}
	}
	for _, m := range models {
		if strings.Contains(domain.NormaliseText(m.Name), want) {
			return m.ID, nil
		}
	}
	return 0, fmt.Errorf("unknown model %q", name)
}
