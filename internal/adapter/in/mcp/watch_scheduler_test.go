package mcp

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
	"github.com/mustafaGlobal/pik-mcp/internal/core/service"
)

func addSchedulerWatch(t *testing.T, usersDir, uid, name, keyword string, webhooks ...string) {
	t.Helper()
	store := service.NewWatchStore(filepath.Join(usersDir, uid, "watches.json"))
	if _, err := store.Add(service.WatchAddOptions{
		Name:     name,
		Query:    &domain.WatchQuery{Keyword: keyword},
		Webhooks: webhooks,
	}); err != nil {
		t.Fatalf("add watch %s/%s: %v", uid, name, err)
	}
}

type dispatchCall struct {
	Watch    string
	Webhooks []string
	Events   int
}

type schedulerRecorder struct {
	mu        sync.Mutex
	dispatch  []dispatchCall
	notified  map[string][]string
	failHooks map[string]bool
}

func (r *schedulerRecorder) dispatchFn(_ context.Context, watchName string, events []domain.WatchEvent, cfg service.AlertSinkConfig) []error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.dispatch = append(r.dispatch, dispatchCall{Watch: watchName, Webhooks: append([]string(nil), cfg.Webhooks...), Events: len(events)})
	var errs []error
	for _, u := range cfg.Webhooks {
		if r.failHooks[u] {
			errs = append(errs, errors.New("webhook "+u+": boom"))
		}
	}
	return errs
}

func (r *schedulerRecorder) notifyFn(_ context.Context, uid string, names ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.notified == nil {
		r.notified = map[string][]string{}
	}
	r.notified[uid] = append(r.notified[uid], names...)
}

func TestNewWatchSchedulerValidatesInterval(t *testing.T) {
	for _, d := range []time.Duration{0, time.Minute, 4*time.Minute + 59*time.Second} {
		if _, err := newWatchScheduler(nil, watchSchedulerOptions{Interval: d, UsersDir: t.TempDir()}); err == nil {
			t.Errorf("interval %s should be rejected", d)
		}
	}
	if _, err := newWatchScheduler(nil, watchSchedulerOptions{Interval: 5 * time.Minute}); err == nil {
		t.Error("empty users directory should be rejected")
	}
	if _, err := newWatchScheduler(nil, watchSchedulerOptions{Interval: 5 * time.Minute, UsersDir: t.TempDir()}); err != nil {
		t.Errorf("5m should be accepted: %v", err)
	}
}

func TestListWatchSchedulerUsersSkipsUnsafeEntries(t *testing.T) {
	usersDir := filepath.Join(t.TempDir(), "users")
	if got, err := listWatchSchedulerUsers(usersDir); err != nil || len(got) != 0 {
		t.Fatalf("missing dir: got %v, %v", got, err)
	}

	mk := func(rel, content string) {
		t.Helper()
		p := filepath.Join(usersDir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	mk("bob/watches.json", "{}")
	mk("alice/watches.json", "{}")
	mk("no-watches/auth.json", "{}")
	mk(".hidden/watches.json", "{}")
	mk("bad name/watches.json", "{}")
	mk("plainfile", "x")
	if err := os.MkdirAll(filepath.Join(usersDir, "dirwatch", "watches.json"), 0o700); err != nil {
		t.Fatal(err)
	}

	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "watches.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(usersDir, "linked")); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(usersDir, "linkedfile"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "watches.json"), filepath.Join(usersDir, "linkedfile", "watches.json")); err != nil {
		t.Fatal(err)
	}

	got, err := listWatchSchedulerUsers(usersDir)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"alice", "bob"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("users = %v, want %v", got, want)
	}
}

func TestWatchSchedulerRunsUsersInIsolation(t *testing.T) {
	usersDir := filepath.Join(t.TempDir(), "users")
	addSchedulerWatch(t, usersDir, "alice", "golf", "golf 7", "https://hooks.example.com/alice")
	addSchedulerWatch(t, usersDir, "bob", "passat", "passat")
	addSchedulerWatch(t, usersDir, "carol", "octavia", "octavia")
	addSchedulerWatch(t, usersDir, "dave", "polo", "polo", "https://hooks.example.com/dave")

	rec := &schedulerRecorder{}
	var mu sync.Mutex
	var seenPaths []string
	var log bytes.Buffer
	s, err := newWatchScheduler(nil, watchSchedulerOptions{
		Interval: 5 * time.Minute,
		UsersDir: usersDir,
		Log:      &log,
		dispatch: rec.dispatchFn,
		notify:   rec.notifyFn,
		runAll: func(ctx context.Context, _ port.PikGateway, store *service.WatchStore, _ service.WatchRunOptions) (domain.WatchRunAllResult, error) {
			mu.Lock()
			seenPaths = append(seenPaths, store.Path())
			mu.Unlock()
			uid := filepath.Base(filepath.Dir(store.Path()))
			switch uid {
			case "bob":
				return domain.WatchRunAllResult{}, errors.New("pik unavailable")
			case "carol":
				panic("corrupt state")
			}
			entries, err := store.LoadEntries()
			if err != nil {
				return domain.WatchRunAllResult{}, err
			}
			out := domain.WatchRunAllResult{}
			for _, e := range entries {
				out.Watches = append(out.Watches, domain.WatchRunResult{
					Watch:    e.Name,
					NewCount: 1,
					Events:   []domain.WatchEvent{{Type: domain.WatchEventNew, ID: 1}},
				})
			}
			return out, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	cycle := s.RunOnce(context.Background())
	if cycle.Skipped || len(cycle.Users) != 4 {
		t.Fatalf("cycle = %+v", cycle)
	}
	byUser := map[string]watchSchedulerUserResult{}
	for _, u := range cycle.Users {
		byUser[u.UserID] = u
	}
	if byUser["bob"].Err == nil || !strings.Contains(byUser["bob"].Err.Error(), "pik unavailable") {
		t.Errorf("bob error = %v", byUser["bob"].Err)
	}
	if byUser["carol"].Err == nil || !strings.Contains(byUser["carol"].Err.Error(), "panic") {
		t.Errorf("carol panic not recovered: %v", byUser["carol"].Err)
	}
	for _, uid := range []string{"alice", "dave"} {
		if r := byUser[uid]; r.Err != nil || r.Watches != 1 || r.Events != 1 || r.WebhooksSent != 1 {
			t.Errorf("%s result = %+v", uid, r)
		}
	}

	wantPaths := []string{
		filepath.Join(usersDir, "alice", "watches.json"),
		filepath.Join(usersDir, "bob", "watches.json"),
		filepath.Join(usersDir, "carol", "watches.json"),
		filepath.Join(usersDir, "dave", "watches.json"),
	}
	if !reflect.DeepEqual(seenPaths, wantPaths) {
		t.Errorf("stores = %v, want %v", seenPaths, wantPaths)
	}
	wantDispatch := []dispatchCall{
		{Watch: "golf", Webhooks: []string{"https://hooks.example.com/alice"}, Events: 1},
		{Watch: "polo", Webhooks: []string{"https://hooks.example.com/dave"}, Events: 1},
	}
	if !reflect.DeepEqual(rec.dispatch, wantDispatch) {
		t.Errorf("dispatch = %+v, want %+v", rec.dispatch, wantDispatch)
	}
	if want := map[string][]string{"alice": {"golf"}, "dave": {"polo"}}; !reflect.DeepEqual(rec.notified, want) {
		t.Errorf("notified = %v, want %v", rec.notified, want)
	}
	for _, want := range []string{"user bob: pik unavailable", "user carol: panic: corrupt state", "user alice: watches=1 events=1 watch_errors=0 webhooks_sent=1"} {
		if !strings.Contains(log.String(), want) {
			t.Errorf("log missing %q:\n%s", want, log.String())
		}
	}
	if strings.Contains(log.String(), "hooks.example.com") {
		t.Errorf("log must not contain webhook URLs, which can carry secrets:\n%s", log.String())
	}
}

func TestWatchSchedulerEndToEndWithRealRunner(t *testing.T) {
	usersDir := filepath.Join(t.TempDir(), "users")
	addSchedulerWatch(t, usersDir, "alice", "golf", "golf 7", "https://hooks.example.com/a")
	addSchedulerWatch(t, usersDir, "bob", "golf", "golf 7")
	if err := os.MkdirAll(filepath.Join(usersDir, "eve"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(usersDir, "eve", "watches.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}

	gw := &watchSubStubGateway{}
	gw.setAds("golf 7", []domain.Ad{{ID: 1001, Title: "VW Golf 7", Price: 18500, Status: "active", Available: true}})
	rec := &schedulerRecorder{}
	s, err := newWatchScheduler(gw, watchSchedulerOptions{
		Interval: 5 * time.Minute,
		UsersDir: usersDir,
		dispatch: rec.dispatchFn,
		notify:   rec.notifyFn,
	})
	if err != nil {
		t.Fatal(err)
	}
	cycle := s.RunOnce(context.Background())
	if len(cycle.Users) != 3 {
		t.Fatalf("cycle users = %+v", cycle.Users)
	}
	if cycle.Users[2].UserID != "eve" || cycle.Users[2].Err == nil {
		t.Fatalf("eve's corrupt file should be her error only: %+v", cycle.Users[2])
	}

	// Each user's own file gained the snapshot; nothing leaked across users.
	for _, uid := range []string{"alice", "bob"} {
		store := service.NewWatchStore(filepath.Join(usersDir, uid, "watches.json"))
		entry, err := store.Get("golf")
		if err != nil {
			t.Fatal(err)
		}
		if entry.LastRun == "" || len(entry.Listings) != 1 || len(entry.UnseenEvents) != 1 {
			t.Fatalf("%s state not updated: %+v", uid, entry)
		}
	}
	if len(rec.dispatch) != 1 || rec.dispatch[0].Webhooks[0] != "https://hooks.example.com/a" {
		t.Fatalf("only alice has a webhook: %+v", rec.dispatch)
	}

	// Second cycle: nothing new, so no webhooks and no notifications.
	rec.dispatch, rec.notified = nil, nil
	s.RunOnce(context.Background())
	if len(rec.dispatch) != 0 || len(rec.notified) != 0 {
		t.Fatalf("unchanged results should not alert: dispatch=%+v notified=%v", rec.dispatch, rec.notified)
	}
}

func TestWatchSchedulerWebhookSSRFPolicy(t *testing.T) {
	hooks := []string{
		"https://127.0.0.1/hook",
		"https://10.0.0.5/hook",
		"https://[::1]/hook",
		"https://169.254.169.254/latest/meta-data",
		"https://printer.local/hook",
		"http://hooks.example.com/plain",
		"https://hooks.example.com/ok",
		"https://hooks.example.com/ok",
		"https://hooks.example.com/fails",
	}
	for _, tc := range []struct {
		name         string
		allowPrivate bool
		wantHooks    []string
		wantRejected int
		wantSent     int
		wantFailed   int
	}{
		{
			name:         "default blocks private, local and plain http",
			wantHooks:    []string{"https://hooks.example.com/ok", "https://hooks.example.com/fails"},
			wantRejected: 6,
			wantSent:     1,
			wantFailed:   1,
		},
		{
			name:         "explicit opt-in allows them",
			allowPrivate: true,
			wantHooks:    []string{"https://127.0.0.1/hook", "https://10.0.0.5/hook", "https://[::1]/hook", "https://169.254.169.254/latest/meta-data", "https://printer.local/hook", "http://hooks.example.com/plain", "https://hooks.example.com/ok", "https://hooks.example.com/fails"},
			wantSent:     7,
			wantFailed:   1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			usersDir := filepath.Join(t.TempDir(), "users")
			addSchedulerWatch(t, usersDir, "alice", "golf", "golf 7", hooks...)
			rec := &schedulerRecorder{failHooks: map[string]bool{"https://hooks.example.com/fails": true}}
			s, err := newWatchScheduler(nil, watchSchedulerOptions{
				Interval:             5 * time.Minute,
				UsersDir:             usersDir,
				AllowPrivateWebhooks: tc.allowPrivate,
				dispatch:             rec.dispatchFn,
				runAll: func(context.Context, port.PikGateway, *service.WatchStore, service.WatchRunOptions) (domain.WatchRunAllResult, error) {
					return domain.WatchRunAllResult{Watches: []domain.WatchRunResult{{
						Watch:  "golf",
						Events: []domain.WatchEvent{{Type: domain.WatchEventNew, ID: 1}},
					}}}, nil
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			cycle := s.RunOnce(context.Background())
			r := cycle.Users[0]
			if len(rec.dispatch) != 1 || !reflect.DeepEqual(rec.dispatch[0].Webhooks, tc.wantHooks) {
				t.Fatalf("dispatched %+v, want %v", rec.dispatch, tc.wantHooks)
			}
			if r.WebhookRejected != tc.wantRejected || r.WebhooksSent != tc.wantSent || r.WebhookFailed != tc.wantFailed {
				t.Fatalf("counts = sent %d rejected %d failed %d", r.WebhooksSent, r.WebhookRejected, r.WebhookFailed)
			}
		})
	}
}

func TestWatchSchedulerSkipsRemovedEventsAndOverlap(t *testing.T) {
	usersDir := filepath.Join(t.TempDir(), "users")
	addSchedulerWatch(t, usersDir, "alice", "golf", "golf 7", "https://hooks.example.com/a")
	rec := &schedulerRecorder{}
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	s, err := newWatchScheduler(nil, watchSchedulerOptions{
		Interval: 5 * time.Minute,
		UsersDir: usersDir,
		dispatch: rec.dispatchFn,
		runAll: func(context.Context, port.PikGateway, *service.WatchStore, service.WatchRunOptions) (domain.WatchRunAllResult, error) {
			started <- struct{}{}
			<-release
			return domain.WatchRunAllResult{Watches: []domain.WatchRunResult{{
				Watch:  "golf",
				Events: []domain.WatchEvent{{Type: domain.WatchEventRemoved, ID: 1}},
			}}}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan watchSchedulerCycle, 1)
	go func() { done <- s.RunOnce(context.Background()) }()
	<-started
	if second := s.RunOnce(context.Background()); !second.Skipped {
		t.Fatalf("overlapping cycle should be skipped: %+v", second)
	}
	close(release)
	first := <-done
	if first.Skipped || len(first.Users) != 1 {
		t.Fatalf("first cycle = %+v", first)
	}
	if len(rec.dispatch) != 0 {
		t.Fatalf("removed-only events are not alertable: %+v", rec.dispatch)
	}
}

func TestWatchSchedulerRunLoopStopsOnCancel(t *testing.T) {
	usersDir := filepath.Join(t.TempDir(), "users")
	addSchedulerWatch(t, usersDir, "alice", "golf", "golf 7")
	ran := make(chan struct{}, 4)
	s, err := newWatchScheduler(nil, watchSchedulerOptions{
		Interval:   5 * time.Minute,
		UsersDir:   usersDir,
		startDelay: time.Millisecond,
		runAll: func(context.Context, port.PikGateway, *service.WatchStore, service.WatchRunOptions) (domain.WatchRunAllResult, error) {
			ran <- struct{}{}
			return domain.WatchRunAllResult{}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() { s.Run(ctx); close(stopped) }()
	select {
	case <-ran:
	case <-time.After(5 * time.Second):
		t.Fatal("first cycle did not run")
	}
	cancel()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not stop after cancel")
	}
}

func TestMcpCmdWatchIntervalFlagValidation(t *testing.T) {
	t.Setenv("PIK_CONFIG_DIR", t.TempDir())
	for _, tc := range []struct {
		name string
		cmd  McpCmd
		want string
	}{
		{"stdio", McpCmd{WatchInterval: 15 * time.Minute}, "requires --http and --oauth"},
		{"http without oauth", McpCmd{HTTP: "127.0.0.1:0", WatchInterval: 15 * time.Minute}, "requires --http and --oauth"},
		{"negative", McpCmd{HTTP: "127.0.0.1:0", OAuth: true, WatchInterval: -time.Minute}, "cannot be negative"},
		{"private without interval", McpCmd{HTTP: "127.0.0.1:0", OAuth: true, WatchAllowPrivateWebhooks: true}, "requires --watch-interval"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.cmd.Run(context.Background(), &watchSubStubGateway{})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}
