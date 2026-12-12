package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type recordedCall struct {
	Name   string
	Args   []string
	Stream bool
}

type fakeWatchServiceRunner struct {
	calls     []recordedCall
	outputs   map[string][]byte
	errs      map[string]error
	streamOut string
}

func (f *fakeWatchServiceRunner) key(name string, args []string) string {
	return name + " " + strings.Join(args, " ")
}

func (f *fakeWatchServiceRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	f.calls = append(f.calls, recordedCall{Name: name, Args: append([]string(nil), args...)})
	k := f.key(name, args)
	if err, ok := f.errs[k]; ok {
		return f.outputs[k], err
	}
	if out, ok := f.outputs[k]; ok {
		return out, nil
	}
	return nil, nil
}

func (f *fakeWatchServiceRunner) Stream(_ context.Context, out, _ io.Writer, name string, args ...string) error {
	f.calls = append(f.calls, recordedCall{Name: name, Args: append([]string(nil), args...), Stream: true})
	if f.streamOut != "" {
		_, _ = io.WriteString(out, f.streamOut)
	}
	if err, ok := f.errs[f.key(name, args)]; ok {
		return err
	}
	return nil
}

func withWatchServiceEnv(t *testing.T, env *watchServiceEnv) {
	t.Helper()
	prev := watchServiceEnvOverride
	watchServiceEnvOverride = env
	t.Cleanup(func() {
		watchServiceEnvOverride = prev
	})
}

func TestRenderSystemdTemplatesQuotingAndEscaping(t *testing.T) {
	cfg := watchServiceConfig{
		BinaryPath:    "/usr/local/bin/pik",
		ConfigDir:     "/home/user/.config/pik",
		Interval:      15 * time.Minute,
		Webhooks:      []string{"https://ntfy.sh/my-secret-topic?token=abc%20def"},
		WebhookFormat: "ntfy",
		Desktop:       true,
		Exec:          `echo "New deal: $PIK_TITLE" >> "/tmp/pik alerts.log"`,
		Profile:       "shop",
	}

	svc := renderSystemdService(cfg)
	if !strings.Contains(svc, "Type=oneshot\n") {
		t.Fatalf("missing Type=oneshot:\n%s", svc)
	}
	if !strings.Contains(svc, "Environment=PIK_CONFIG_DIR=/home/user/.config/pik\n") {
		t.Fatalf("missing PIK_CONFIG_DIR:\n%s", svc)
	}
	if !strings.Contains(svc, "--profile shop watch run --all") {
		t.Fatalf("missing --profile shop watch run --all:\n%s", svc)
	}
	if !strings.Contains(svc, `"https://ntfy.sh/my-secret-topic?token=abc%%20def"`) {
		t.Fatalf("webhook percent specifier should be doubled for systemd:\n%s", svc)
	}
	if !strings.Contains(svc, `--webhook-format ntfy --desktop --exec "echo \"New deal: $$PIK_TITLE\" >> \"/tmp/pik alerts.log\""`) {
		t.Fatalf("--exec quoting/escaping mismatch:\n%s", svc)
	}

	tmr := renderSystemdTimer(cfg)
	for _, want := range []string{
		"OnBootSec=2m",
		"OnUnitActiveSec=15m",
		"RandomizedDelaySec=60s",
		"Persistent=true",
		"WantedBy=timers.target",
	} {
		if !strings.Contains(tmr, want) {
			t.Fatalf("timer missing %q:\n%s", want, tmr)
		}
	}
}

func TestRenderLaunchdPlistValidXMLAndQuoting(t *testing.T) {
	cfg := watchServiceConfig{
		BinaryPath: "/opt/homebrew/bin/pik",
		ConfigDir:  "/Users/alice/Library/Application Support/pik",
		Interval:   15 * time.Minute,
		Webhooks:   []string{"https://example.com/hook?a=1&b=2"},
		Desktop:    true,
		Exec:       `say "Deal < 500 KM: $PIK_TITLE" &`,
		LogPath:    "/Users/alice/Library/Logs/pik-watch.log",
	}

	plist := renderLaunchdPlist(cfg)
	// Verify rendered plist is well-formed XML.
	dec := xml.NewDecoder(strings.NewReader(plist))
	for {
		_, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("rendered plist is not valid XML: %v\n%s", err, plist)
		}
	}
	for _, want := range []string{
		"<string>ba.pik.cli.watch</string>",
		"<string>/opt/homebrew/bin/pik</string>",
		"<string>https://example.com/hook?a=1&amp;b=2</string>",
		`<string>say &#34;Deal &lt; 500 KM: $PIK_TITLE&#34; &amp;</string>`,
		"<integer>900</integer>",
		"<true/>",
		"<string>/Users/alice/Library/Logs/pik-watch.log</string>",
	} {
		if !strings.Contains(plist, want) {
			t.Fatalf("plist missing %q:\n%s", want, plist)
		}
	}
}

func TestWatchServiceIntervalValidation(t *testing.T) {
	gw := &fakeGateway{}
	for _, bad := range []string{"30s", "0s", "-5m", "59s"} {
		t.Run(bad, func(t *testing.T) {
			cmd := WatchServiceInstallCmd{Interval: mustParseDuration(t, bad)}
			var out bytes.Buffer
			err := cmd.Run(context.Background(), &CLI{}, &out)
			if err == nil {
				t.Fatalf("expected error for --interval %s, got nil", bad)
			}
			if !strings.Contains(err.Error(), "at least 1m") {
				t.Fatalf("unexpected error for --interval %s: %v", bad, err)
			}
		})
	}
	_ = gw
}

func mustParseDuration(t *testing.T, s string) time.Duration {
	t.Helper()
	d, err := time.ParseDuration(s)
	if err != nil {
		t.Fatalf("parse duration %q: %v", s, err)
	}
	return d
}

func TestWatchServiceSystemdPrintDryRunMakesNoWrites(t *testing.T) {
	tmp := t.TempDir()
	runner := &fakeWatchServiceRunner{}
	var errBuf bytes.Buffer

	withWatchServiceEnv(t, &watchServiceEnv{
		homeDir:      tmp,
		pikConfigDir: filepath.Join(tmp, "pik-cfg"),
		username:     "alice",
		executable:   func() (string, error) { return "/usr/local/bin/pik", nil },
		lookPath:     func(string) (string, error) { return "/usr/bin/notify-send", nil },
		runner:       runner,
		driver:       &systemdWatchServiceDriver{},
		errOut:       &errBuf,
		lingerPath:   func(u string) string { return filepath.Join(tmp, "linger", u) },
	})

	var out bytes.Buffer
	code := Run(context.Background(), []string{
		"pik", "watch", "service", "install",
		"--interval", "15m",
		"--webhook", "https://ntfy.sh/pik-alerts",
		"--print",
	}, &fakeGateway{}, &out)
	if code != 0 {
		t.Fatalf("expected exit 0, got %d (out=%s err=%s)", code, out.String(), errBuf.String())
	}
	if len(runner.calls) != 0 {
		t.Fatalf("--print must not run any commands, got %+v", runner.calls)
	}
	if _, err := os.Stat(filepath.Join(tmp, ".config", "systemd", "user", "pik-watch.service")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("--print must not create unit files on disk")
	}
	if !strings.Contains(out.String(), "ExecStart=/usr/local/bin/pik watch run --all --webhook https://ntfy.sh/pik-alerts") {
		t.Fatalf("unexpected --print output:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "OnUnitActiveSec=15m") {
		t.Fatalf("missing timer output:\n%s", out.String())
	}
	if !strings.Contains(errBuf.String(), "loginctl enable-linger alice") {
		t.Fatalf("expected linger note on stderr, got: %q", errBuf.String())
	}
}

func TestWatchServiceSystemdLifecycleAndPermissions(t *testing.T) {
	tmp := t.TempDir()
	xdg := filepath.Join(tmp, "xdg")
	runner := &fakeWatchServiceRunner{
		outputs: map[string][]byte{
			"systemctl --user show pik-watch.timer --property=LoadState,UnitFileState,ActiveState,SubState,NextElapseUSecRealtime,LastTriggerUSec --no-pager": []byte(
				"LoadState=loaded\nUnitFileState=enabled\nActiveState=active\nSubState=waiting\nNextElapseUSecRealtime=Sat 2026-11-21 15:00:00 CET\nLastTriggerUSec=Sat 2026-11-21 14:45:00 CET\n",
			),
			"systemctl --user show pik-watch.service --property=MainPID,ExecMainStatus,ExecMainExitTimestamp --no-pager": []byte(
				"MainPID=0\nExecMainStatus=0\nExecMainExitTimestamp=Sat 2026-11-21 14:45:02 CET\n",
			),
		},
		streamOut: "Nov 21 14:45:01 host pik[1234]: cars: no changes\n",
	}
	var errBuf bytes.Buffer

	withWatchServiceEnv(t, &watchServiceEnv{
		homeDir:       tmp,
		xdgConfigHome: xdg,
		pikConfigDir:  filepath.Join(tmp, "pik-cfg"),
		username:      "alice",
		executable:    func() (string, error) { return "/tmp/pik-dev", nil },
		lookPath:      func(string) (string, error) { return "", errors.New("not found") },
		runner:        runner,
		driver:        &systemdWatchServiceDriver{},
		errOut:        &errBuf,
		lingerPath:    func(u string) string { return filepath.Join(tmp, "linger", u) },
	})

	// 1. Install
	var out bytes.Buffer
	code := Run(context.Background(), []string{
		"pik", "--profile", "work", "watch", "service", "install",
		"--interval", "10m",
		"--webhook", "https://ntfy.sh/secret-token",
		"--desktop",
	}, &fakeGateway{}, &out)
	if code != 0 {
		t.Fatalf("install failed (%d): out=%s err=%s", code, out.String(), errBuf.String())
	}

	svcPath := filepath.Join(xdg, "systemd", "user", "pik-watch.service")
	tmrPath := filepath.Join(xdg, "systemd", "user", "pik-watch.timer")
	for _, p := range []string{svcPath, tmrPath} {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatalf("expected file %s to exist: %v", p, err)
		}
		if got := info.Mode().Perm(); got != 0o600 {
			t.Fatalf("expected file %s mode 0600, got %#o", p, got)
		}
	}
	// Warnings for temp binary and missing notify-send.
	if !strings.Contains(errBuf.String(), "looks temporary") {
		t.Fatalf("expected temporary binary warning, got %q", errBuf.String())
	}
	if !strings.Contains(errBuf.String(), "notify-send") {
		t.Fatalf("expected missing notify-send warning, got %q", errBuf.String())
	}
	if len(runner.calls) != 2 ||
		runner.key(runner.calls[0].Name, runner.calls[0].Args) != "systemctl --user daemon-reload" ||
		runner.key(runner.calls[1].Name, runner.calls[1].Args) != "systemctl --user enable --now pik-watch.timer" {
		t.Fatalf("unexpected systemctl install calls: %+v", runner.calls)
	}

	// 2. Status (--json)
	runner.calls = nil
	out.Reset()
	code = Run(context.Background(), []string{"pik", "watch", "service", "status", "--json"}, &fakeGateway{}, &out)
	if code != 0 {
		t.Fatalf("status failed (%d): %s", code, out.String())
	}
	var st watchServiceStatus
	if err := json.Unmarshal(out.Bytes(), &st); err != nil {
		t.Fatalf("unmarshal status: %v\n%s", err, out.String())
	}
	if !st.Installed || !st.Enabled || !st.Active || st.State != "active (waiting)" || st.NextRun == "" {
		t.Fatalf("unexpected status: %+v", st)
	}

	// 3. Logs (--follow --lines 25)
	runner.calls = nil
	out.Reset()
	code = Run(context.Background(), []string{"pik", "watch", "service", "logs", "--follow", "--lines", "25"}, &fakeGateway{}, &out)
	if code != 0 {
		t.Fatalf("logs failed (%d): %s", code, out.String())
	}
	if len(runner.calls) != 1 || !runner.calls[0].Stream ||
		runner.key(runner.calls[0].Name, runner.calls[0].Args) != "journalctl --user -u pik-watch.service -n 25 --no-pager -f" {
		t.Fatalf("unexpected journalctl call: %+v", runner.calls)
	}
	if !strings.Contains(out.String(), "cars: no changes") {
		t.Fatalf("expected streamed log line, got: %q", out.String())
	}

	// 4. Remove (using `uninstall` alias)
	runner.calls = nil
	out.Reset()
	code = Run(context.Background(), []string{"pik", "watch", "service", "uninstall"}, &fakeGateway{}, &out)
	if code != 0 {
		t.Fatalf("uninstall failed (%d): %s", code, out.String())
	}
	if _, err := os.Stat(svcPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected %s to be deleted", svcPath)
	}
	if _, err := os.Stat(tmrPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected %s to be deleted", tmrPath)
	}
	if len(runner.calls) != 3 ||
		runner.key(runner.calls[0].Name, runner.calls[0].Args) != "systemctl --user disable --now pik-watch.timer" ||
		runner.key(runner.calls[1].Name, runner.calls[1].Args) != "systemctl --user stop pik-watch.service" ||
		runner.key(runner.calls[2].Name, runner.calls[2].Args) != "systemctl --user daemon-reload" {
		t.Fatalf("unexpected systemctl remove calls: %+v", runner.calls)
	}
}

func TestWatchServiceLaunchdLifecycleAndPermissions(t *testing.T) {
	tmp := t.TempDir()
	runner := &fakeWatchServiceRunner{
		outputs: map[string][]byte{
			"launchctl print gui/501/ba.pik.cli.watch": []byte("gui/501/ba.pik.cli.watch = {\n\tstate = waiting\n\tpid = 4242\n\tlast exit code = 0\n}\n"),
		},
	}
	var errBuf bytes.Buffer

	withWatchServiceEnv(t, &watchServiceEnv{
		homeDir:      tmp,
		pikConfigDir: filepath.Join(tmp, "pik-cfg"),
		uid:          501,
		executable:   func() (string, error) { return "/opt/homebrew/bin/pik", nil },
		runner:       runner,
		driver:       &launchdWatchServiceDriver{},
		errOut:       &errBuf,
	})

	// 1. Install
	var out bytes.Buffer
	code := Run(context.Background(), []string{
		"pik", "watch", "service", "install",
		"--interval", "15m",
		"--webhook", "https://ntfy.sh/mac-alerts",
	}, &fakeGateway{}, &out)
	if code != 0 {
		t.Fatalf("launchd install failed (%d): %s", code, out.String())
	}

	plistPath := filepath.Join(tmp, "Library", "LaunchAgents", "ba.pik.cli.watch.plist")
	info, err := os.Stat(plistPath)
	if err != nil {
		t.Fatalf("expected plist to exist: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("expected plist mode 0600, got %#o", got)
	}
	if len(runner.calls) != 2 ||
		runner.key(runner.calls[0].Name, runner.calls[0].Args) != "launchctl bootout gui/501/ba.pik.cli.watch" ||
		runner.key(runner.calls[1].Name, runner.calls[1].Args) != "launchctl bootstrap gui/501 "+plistPath {
		t.Fatalf("unexpected launchctl install calls: %+v", runner.calls)
	}

	// 2. Status
	runner.calls = nil
	out.Reset()
	code = Run(context.Background(), []string{"pik", "watch", "service", "status"}, &fakeGateway{}, &out)
	if code != 0 {
		t.Fatalf("launchd status failed (%d): %s", code, out.String())
	}
	for _, want := range []string{"Platform:  darwin (launchd)", "Installed: yes", "Active:    yes", "State:     waiting", "PID:       4242"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("launchd status missing %q:\n%s", want, out.String())
		}
	}

	// 3. Logs (non-follow reads last N lines directly)
	logPath := filepath.Join(tmp, "Library", "Logs", "pik-watch.log")
	if err := os.WriteFile(logPath, []byte("line1\nline2\nline3\nline4\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runner.calls = nil
	out.Reset()
	code = Run(context.Background(), []string{"pik", "watch", "service", "logs", "--lines", "2"}, &fakeGateway{}, &out)
	if code != 0 {
		t.Fatalf("launchd logs failed (%d): %s", code, out.String())
	}
	if out.String() != "line3\nline4\n" {
		t.Fatalf("expected last 2 lines, got %q", out.String())
	}

	// 4. Remove
	runner.calls = nil
	out.Reset()
	code = Run(context.Background(), []string{"pik", "watch", "service", "remove"}, &fakeGateway{}, &out)
	if code != 0 {
		t.Fatalf("launchd remove failed (%d): %s", code, out.String())
	}
	if _, err := os.Stat(plistPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected plist to be deleted")
	}
	if len(runner.calls) != 1 || runner.key(runner.calls[0].Name, runner.calls[0].Args) != "launchctl bootout gui/501/ba.pik.cli.watch" {
		t.Fatalf("unexpected launchctl remove calls: %+v", runner.calls)
	}
}

func TestWatchServiceOtherOSFallback(t *testing.T) {
	tmp := t.TempDir()
	withWatchServiceEnv(t, &watchServiceEnv{
		homeDir:      tmp,
		pikConfigDir: filepath.Join(tmp, "pik-cfg"),
		executable:   func() (string, error) { return "/usr/local/bin/pik", nil },
		driver:       &fallbackWatchServiceDriver{goos: "freebsd"},
		errOut:       io.Discard,
	})

	var out bytes.Buffer
	code := Run(context.Background(), []string{
		"pik", "watch", "service", "install", "--interval", "20m",
	}, &fakeGateway{}, &out)
	if code != 0 {
		t.Fatalf("fallback install exited %d: %s", code, out.String())
	}
	if !strings.Contains(out.String(), "does not support automatic service installation") {
		t.Fatalf("expected manual fallback output, got:\n%s", out.String())
	}
}
