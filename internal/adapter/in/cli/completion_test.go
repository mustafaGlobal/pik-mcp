package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mustafaGlobal/pik-mcp/internal/adapter/out/pik"
	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
	"github.com/mustafaGlobal/pik-mcp/internal/core/service"
)

func TestCompletionScripts(t *testing.T) {
	gw := &fakeGateway{}
	for _, tc := range []struct {
		shell string
		want  string
	}{
		{"bash", "_pik_completions"},
		{"zsh", "#compdef pik"},
		{"fish", "__pik_complete"},
		{"powershell", "Register-ArgumentCompleter -Native -CommandName 'pik', 'pik.exe'"},
		{"pwsh", "pik __complete powershell @prior ('cur:' + $wordToComplete)"},
	} {
		t.Run(tc.shell, func(t *testing.T) {
			var out bytes.Buffer
			if code := Run(context.Background(), []string{"pik", "completion", tc.shell}, gw, &out); code != 0 {
				t.Fatalf("completion %s exited %d: %s", tc.shell, code, out.String())
			}
			if !strings.Contains(out.String(), tc.want) {
				t.Fatalf("completion %s output missing %q:\n%s", tc.shell, tc.want, out.String())
			}
		})
	}
}

func TestDynamicCompletions(t *testing.T) {
	cfgDir := t.TempDir()
	t.Setenv("PIK_CONFIG_DIR", cfgDir)

	// Seed saved watches and a named profile for dynamic completion checks.
	store, err := service.DefaultWatchStore()
	if err != nil {
		t.Fatalf("DefaultWatchStore: %v", err)
	}
	if _, err := store.Add(service.WatchAddOptions{
		Name:   "tuzla-cars",
		Search: "-c 18 --canton 3",
	}); err != nil {
		t.Fatalf("store.Add: %v", err)
	}
	if _, err := store.Add(service.WatchAddOptions{
		Name:   "sarajevo-flats",
		Search: "-c 23 --city 120",
	}); err != nil {
		t.Fatalf("store.Add: %v", err)
	}

	profDir := filepath.Join(cfgDir, "profiles")
	if err := os.MkdirAll(profDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profDir, "shop.json"), []byte(`{"token":"t1","username":"myshop","saved_at":"2026-11-18T00:00:00Z"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	gw := pik.NewClient()

	runComplete := func(args ...string) string {
		t.Helper()
		var out bytes.Buffer
		cmdArgs := append([]string{"pik", "__complete"}, args...)
		if code := Run(context.Background(), cmdArgs, gw, &out); code != 0 {
			t.Fatalf("__complete %v exited %d: %s", args, code, out.String())
		}
		return out.String()
	}

	// 1. Top-level subcommands include completion & search, never hidden __complete.
	top := runComplete("bash", "")
	for _, want := range []string{"search", "watch", "completion", "listings", "auth"} {
		if !strings.Contains(top, want) {
			t.Errorf("top-level completions missing %q:\n%s", want, top)
		}
	}
	if strings.Contains(top, "__complete") {
		t.Errorf("hidden __complete should not be suggested:\n%s", top)
	}

	// 2. --state values depend on command (`my-listings` vs `search`).
	myStates := runComplete("bash", "my-listings", "--state", "")
	for _, want := range []string{"active", "finished", "inactive", "expired", "hidden"} {
		if !strings.Contains(myStates, want) {
			t.Errorf("my-listings --state missing %q:\n%s", want, myStates)
		}
	}
	searchStates := runComplete("bash", "search", "--state", "")
	if !strings.Contains(searchStates, "new") || !strings.Contains(searchStates, "used") {
		t.Errorf("search --state unexpected:\n%s", searchStates)
	}

	// 3. --sort-by and --sort-by=pr prefix completion.
	sortBy := runComplete("bash", "search", "--sort-by=pr")
	if !strings.Contains(sortBy, "--sort-by=price") || !strings.Contains(sortBy, "--sort-by=price_per_m2") {
		t.Errorf("--sort-by=pr unexpected:\n%s", sortBy)
	}

	// 4. --format values.
	formats := runComplete("bash", "search", "--format", "")
	for _, want := range []string{"txt", "json", "jsonl", "csv", "tsv"} {
		if !strings.Contains(formats, want) {
			t.Errorf("--format missing %q:\n%s", want, formats)
		}
	}

	// 5. Dynamic watch names under `watch run`, `watch rm`, and `watch history`.
	watches := runComplete("zsh", "watch", "run", "tuz")
	if !strings.Contains(watches, "tuzla-cars\t") || strings.Contains(watches, "sarajevo-flats") {
		t.Errorf("watch run tuz unexpected:\n%s", watches)
	}
	watchesRm := runComplete("fish", "watch", "remove", "")
	if !strings.Contains(watchesRm, "tuzla-cars") || !strings.Contains(watchesRm, "sarajevo-flats") {
		t.Errorf("watch remove unexpected:\n%s", watchesRm)
	}
	watchesHistory := runComplete("bash", "watch", "history", "sar")
	if !strings.Contains(watchesHistory, "sarajevo-flats") || strings.Contains(watchesHistory, "tuzla-cars") {
		t.Errorf("watch history sar unexpected:\n%s", watchesHistory)
	}

	// 6. Dynamic --profile completions.
	profiles := runComplete("bash", "login", "--profile", "")
	if !strings.Contains(profiles, "shop") || !strings.Contains(profiles, "default") {
		t.Errorf("--profile completions unexpected:\n%s", profiles)
	}

	// 7. Nested subcommand flag completion (`listings discount set --days` & `--percent`, `listings sync`, `listings refresh --min-age`).
	days := runComplete("bash", "listings", "discount", "set", "--days", "")
	for _, want := range []string{"3", "7", "30"} {
		if !strings.Contains(days, want) {
			t.Errorf("discount --days missing %q:\n%s", want, days)
		}
	}
	pcts := runComplete("bash", "listings", "discount", "set", "--percent", "")
	if !strings.Contains(pcts, "10") || !strings.Contains(pcts, "20") {
		t.Errorf("discount --percent unexpected:\n%s", pcts)
	}
	listingsSubs := runComplete("bash", "listings", "")
	if !strings.Contains(listingsSubs, "sync") || !strings.Contains(listingsSubs, "auto-refresh") {
		t.Errorf("listings subcommands missing sync or auto-refresh:\n%s", listingsSubs)
	}
	autoRefreshFlags := runComplete("bash", "listings", "auto-refresh", "--")
	for _, want := range []string{"--once", "--interval", "--min-age", "--max-per-run", "--reserve-free", "--window", "--dry-run", "--webhook"} {
		if !strings.Contains(autoRefreshFlags, want) {
			t.Errorf("listings auto-refresh flags missing %q:\n%s", want, autoRefreshFlags)
		}
	}
	windows := runComplete("bash", "listings", "auto-refresh", "--window", "")
	if !strings.Contains(windows, "08:00-21:00") {
		t.Errorf("listings auto-refresh --window unexpected:\n%s", windows)
	}
	intervals := runComplete("bash", "listings", "auto-refresh", "--interval", "")
	if !strings.Contains(intervals, "6h") {
		t.Errorf("listings auto-refresh --interval unexpected:\n%s", intervals)
	}
	refreshFlags := runComplete("bash", "listings", "refresh", "--")
	for _, want := range []string{"--all", "--free-only", "--no-free-only", "--dry-run", "--report", "--min-age"} {
		if !strings.Contains(refreshFlags, want) {
			t.Errorf("listings refresh flags missing %q:\n%s", want, refreshFlags)
		}
	}
	minAges := runComplete("bash", "listings", "refresh", "--min-age", "")
	if !strings.Contains(minAges, "24h") || !strings.Contains(minAges, "7d") {
		t.Errorf("listings refresh --min-age unexpected:\n%s", minAges)
	}

	// 8. Watch service subcommands and flags.
	watchSubs := runComplete("bash", "watch", "")
	if !strings.Contains(watchSubs, "service") {
		t.Errorf("watch subcommands missing service:\n%s", watchSubs)
	}
	watchSvcSubs := runComplete("bash", "watch", "service", "")
	for _, want := range []string{"install", "status", "logs", "remove"} {
		if !strings.Contains(watchSvcSubs, want) {
			t.Errorf("watch service subcommands missing %q:\n%s", want, watchSvcSubs)
		}
	}
	watchSvcIntervals := runComplete("bash", "watch", "service", "install", "--interval", "")
	if !strings.Contains(watchSvcIntervals, "15m") {
		t.Errorf("watch service install --interval unexpected:\n%s", watchSvcIntervals)
	}
	_ = domain.SchemaVersion
}

func TestPowerShellCompletionScriptShape(t *testing.T) {
	for _, want := range []string{
		"param($wordToComplete, $commandAst, $cursorPosition)",
		"[System.Management.Automation.CompletionResult]::new(",
		"$line -split \"`t\", 2",
		"Invoke-Expression",
	} {
		if !strings.Contains(powershellCompletionScript, want) {
			t.Errorf("powershell script missing %q", want)
		}
	}
	if !strings.Contains(powershellCompletionScript, "'"+powershellCurMarker+"'") {
		t.Errorf("powershell script does not prefix the current word with %q", powershellCurMarker)
	}
	if strings.Contains(powershellCompletionScript, "\r") {
		t.Error("powershell script contains carriage returns")
	}
}

func TestDynamicCompletionsPowerShell(t *testing.T) {
	t.Setenv("PIK_CONFIG_DIR", t.TempDir())
	gw := &fakeGateway{}
	for _, tc := range []struct {
		name string
		args []string
		want string
		deny string
	}{
		{"empty word lists commands with descriptions", []string{"cur:"}, "watch\t", ""},
		{"marker stripped before prefix match", []string{"cur:wa"}, "watch\t", "auth\t"},
		{"subcommand of watch", []string{"watch", "cur:se"}, "service\t", ""},
		{"word without marker still works", []string{"wa"}, "watch\t", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			args := append([]string{"pik", "__complete", "powershell"}, tc.args...)
			if code := Run(context.Background(), args, gw, &out); code != 0 {
				t.Fatalf("__complete exited %d: %s", code, out.String())
			}
			if !strings.Contains(out.String(), tc.want) {
				t.Fatalf("output missing %q:\n%s", tc.want, out.String())
			}
			if tc.deny != "" && strings.Contains(out.String(), tc.deny) {
				t.Fatalf("output unexpectedly contains %q:\n%s", tc.deny, out.String())
			}
		})
	}
}
