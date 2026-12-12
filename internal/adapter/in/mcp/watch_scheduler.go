package mcp

import (
	"context"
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

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
	"github.com/mustafaGlobal/pik-mcp/internal/core/service"
)

const (
	// minWatchSchedulerInterval keeps a multi-user server well inside PIK's
	// rate limits: every cycle runs every user's saved watches.
	minWatchSchedulerInterval = 5 * time.Minute
	// watchSchedulerStartDelay is the wait before the first cycle, so a
	// restart loop can't hammer PIK and the server finishes starting first.
	watchSchedulerStartDelay = time.Minute
)

// watchSchedulerOptions configures the server-side watch scheduler for
// multi-user `pik mcp --http --oauth`.
type watchSchedulerOptions struct {
	Interval time.Duration
	// UsersDir holds one <user-id>/watches.json per OAuth user.
	UsersDir string
	// AllowPrivateWebhooks lets webhooks reach loopback and private
	// addresses (and plain http). Off by default to prevent SSRF.
	AllowPrivateWebhooks bool
	Log                  io.Writer

	// Test hooks; zero values mean the real implementation.
	startDelay time.Duration
	runAll     func(ctx context.Context, gateway port.PikGateway, store *service.WatchStore, opts service.WatchRunOptions) (domain.WatchRunAllResult, error)
	dispatch   func(ctx context.Context, watchName string, events []domain.WatchEvent, cfg service.AlertSinkConfig) []error
	notify     func(ctx context.Context, userID string, watchNames ...string)
}

// watchScheduler periodically runs every OAuth user's saved watches with the
// server's shared gateway (and so its rate limiter and search cache),
// delivers webhook alerts, and notifies subscribed MCP sessions. Users run
// one after another; one user's failure never stops the others.
type watchScheduler struct {
	opts    watchSchedulerOptions
	gateway port.PikGateway
	client  *http.Client
	running sync.Mutex
}

// watchSchedulerUserResult is the outcome of one user's run in a cycle.
type watchSchedulerUserResult struct {
	UserID          string
	Watches         int
	Events          int
	WatchErrors     int
	Updated         []string
	WebhooksSent    int
	WebhookRejected int
	WebhookFailed   int
	Err             error
}

// watchSchedulerCycle summarizes one pass over all users.
type watchSchedulerCycle struct {
	Skipped bool
	Users   []watchSchedulerUserResult
}

func newWatchScheduler(gateway port.PikGateway, opts watchSchedulerOptions) (*watchScheduler, error) {
	if opts.Interval < minWatchSchedulerInterval {
		return nil, fmt.Errorf("--watch-interval must be at least %s (got %s)", minWatchSchedulerInterval, opts.Interval)
	}
	if strings.TrimSpace(opts.UsersDir) == "" {
		return nil, errors.New("watch scheduler: users directory is required")
	}
	if opts.Log == nil {
		opts.Log = io.Discard
	}
	if opts.runAll == nil {
		opts.runAll = service.RunAllWatches
	}
	if opts.dispatch == nil {
		opts.dispatch = service.DispatchWatchAlerts
	}
	return &watchScheduler{
		opts:    opts,
		gateway: gateway,
		client:  service.NewWebhookHTTPClient(opts.AllowPrivateWebhooks),
	}, nil
}

// Run waits for the start delay, then runs a cycle every interval until ctx
// is cancelled. A cycle that is still running when the next one is due makes
// that next one skip rather than overlap.
func (s *watchScheduler) Run(ctx context.Context) {
	delay := watchSchedulerStartDelay
	if s.opts.startDelay > 0 {
		delay = s.opts.startDelay
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		s.RunOnce(ctx)
		timer.Reset(s.opts.Interval)
	}
}

// RunOnce runs every user's watches once and logs one line per user.
func (s *watchScheduler) RunOnce(ctx context.Context) watchSchedulerCycle {
	if !s.running.TryLock() {
		fmt.Fprintln(s.opts.Log, "mcp: watch scheduler: previous cycle still running, skipping")
		return watchSchedulerCycle{Skipped: true}
	}
	defer s.running.Unlock()

	users, err := listWatchSchedulerUsers(s.opts.UsersDir)
	if err != nil {
		fmt.Fprintf(s.opts.Log, "mcp: watch scheduler: %v\n", err)
		return watchSchedulerCycle{}
	}
	cycle := watchSchedulerCycle{Users: make([]watchSchedulerUserResult, 0, len(users))}
	for _, uid := range users {
		if ctx.Err() != nil {
			break
		}
		res := s.runUser(ctx, uid)
		cycle.Users = append(cycle.Users, res)
		s.logUser(res)
	}
	return cycle
}

func (s *watchScheduler) logUser(r watchSchedulerUserResult) {
	if r.Err != nil {
		fmt.Fprintf(s.opts.Log, "mcp: watch scheduler: user %s: %v\n", r.UserID, r.Err)
		return
	}
	fmt.Fprintf(s.opts.Log, "mcp: watch scheduler: user %s: watches=%d events=%d watch_errors=%d webhooks_sent=%d webhooks_rejected=%d webhooks_failed=%d\n",
		r.UserID, r.Watches, r.Events, r.WatchErrors, r.WebhooksSent, r.WebhookRejected, r.WebhookFailed)
}

// runUser runs one user's watches. Panics are recovered so they stay that
// user's error. Each user gets at most one interval of run time.
func (s *watchScheduler) runUser(ctx context.Context, uid string) (r watchSchedulerUserResult) {
	r.UserID = uid
	defer func() {
		if p := recover(); p != nil {
			r.Err = fmt.Errorf("panic: %v", p)
		}
	}()

	userCtx, cancel := context.WithTimeout(ctx, s.opts.Interval)
	defer cancel()

	store := service.NewWatchStore(filepath.Join(s.opts.UsersDir, uid, "watches.json"))
	res, err := s.opts.runAll(userCtx, s.gateway, store, service.WatchRunOptions{})
	r.Watches = len(res.Watches)
	r.WatchErrors = len(res.Errors)
	if err != nil {
		r.Err = err
	}

	for _, w := range res.Watches {
		r.Events += len(w.Events)
		if w.NewCount > 0 || w.PriceChanged > 0 {
			r.Updated = append(r.Updated, w.Watch)
		}
		if len(w.Events) == 0 {
			continue
		}
		// Deliver with the cycle's context: a user whose watches used up their
		// run time still gets the alerts those watches produced.
		sent, rejected, failed := s.deliverWebhooks(ctx, store, w.Watch, w.Events)
		r.WebhooksSent += sent
		r.WebhookRejected += rejected
		r.WebhookFailed += failed
	}
	if len(r.Updated) > 0 && s.opts.notify != nil {
		s.opts.notify(ctx, uid, r.Updated...)
	}
	return r
}

// deliverWebhooks sends a watch's alertable events to each of its webhooks
// that passes the scheduler's SSRF policy. A rejected URL is counted and
// skipped; it never stops the other webhooks.
func (s *watchScheduler) deliverWebhooks(ctx context.Context, store *service.WatchStore, watchName string, events []domain.WatchEvent) (sent, rejected, failed int) {
	if len(service.FilterAlertEvents(events)) == 0 {
		return 0, 0, 0
	}
	entry, err := store.Get(watchName)
	if err != nil || len(entry.Webhooks) == 0 {
		return 0, 0, 0
	}
	valid := make([]string, 0, len(entry.Webhooks))
	seen := make(map[string]struct{}, len(entry.Webhooks))
	for _, raw := range entry.Webhooks {
		u, err := service.ValidateWebhookURLWithPolicy(raw, s.opts.AllowPrivateWebhooks)
		if err != nil {
			rejected++
			continue
		}
		if _, dup := seen[u]; dup {
			continue
		}
		seen[u] = struct{}{}
		valid = append(valid, u)
	}
	if len(valid) == 0 {
		return 0, rejected, 0
	}
	errs := s.opts.dispatch(ctx, watchName, events, service.AlertSinkConfig{
		Webhooks:      valid,
		WebhookFormat: entry.WebhookFormat,
		HTTPClient:    s.client,
	})
	failed = len(errs)
	if failed > len(valid) {
		failed = len(valid)
	}
	return len(valid) - failed, rejected, failed
}

// listWatchSchedulerUsers returns the sorted user IDs under usersDir that
// have a regular watches.json. Entries that are not valid user IDs, are not
// plain directories (symlinks included), or hold a symlinked watches.json
// are skipped so the scheduler never follows a path out of usersDir.
func listWatchSchedulerUsers(usersDir string) ([]string, error) {
	entries, err := os.ReadDir(usersDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []string{}, nil
		}
		return nil, fmt.Errorf("read users directory: %w", err)
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() || e.Type()&os.ModeSymlink != 0 {
			continue
		}
		uid, err := validateMultiUserID(e.Name())
		if err != nil || uid != e.Name() {
			continue
		}
		info, err := os.Lstat(filepath.Join(usersDir, uid, "watches.json"))
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		out = append(out, uid)
	}
	sort.Strings(out)
	return out, nil
}
