package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	watchServiceMinInterval = time.Minute
	watchServiceName        = "pik-watch"
	watchLaunchdLabel       = "ba.pik.cli.watch"
	watchWindowsTaskName    = "PikWatch"
	watchServiceFileMode    = 0o600
)

// WatchServiceCmd manages a user-level background service (systemd on Linux,
// launchd on macOS) that runs `pik watch run --all` periodically.
type WatchServiceCmd struct {
	Install WatchServiceInstallCmd `cmd:"" help:"Install and enable a user-level background watch service."`
	Status  WatchServiceStatusCmd  `cmd:"" help:"Show background watch service installation and runtime status."`
	Logs    WatchServiceLogsCmd    `cmd:"" help:"Show or follow background watch service logs."`
	Remove  WatchServiceRemoveCmd  `cmd:"" aliases:"uninstall" help:"Stop, disable, and delete the background watch service."`
}

// WatchServiceInstallCmd installs (or prints with --dry-run/--print) the OS
// user service definition for periodic watch execution.
type WatchServiceInstallCmd struct {
	Interval      time.Duration `name:"interval" default:"15m" help:"How often to run all saved watches (minimum 1m, e.g. 15m, 1h)."`
	Webhook       []string      `name:"webhook" help:"POST new and price_drop events to webhook URL (repeatable)."`
	WebhookFormat string        `name:"webhook-format" default:"auto" enum:"auto,json,ntfy,discord,telegram" help:"Webhook payload template: auto, json, ntfy, discord, or telegram."`
	Desktop       bool          `name:"desktop" aliases:"notify-desktop" help:"Send desktop notification via notify-send on new/price_drop events."`
	Exec          string        `name:"exec" help:"Execute shell command per new/price_drop event (receives PIK_* env vars and JSON on stdin)."`
	DryRun        bool          `name:"dry-run" aliases:"print" help:"Print the generated service files to stdout without modifying the system."`
	JSON          bool          `name:"json" help:"Emit JSON output."`
}

// WatchServiceStatusCmd inspects the installed watch service state.
type WatchServiceStatusCmd struct {
	JSON bool `name:"json" help:"Emit JSON output."`
}

// WatchServiceLogsCmd tails or prints logs from the watch service.
type WatchServiceLogsCmd struct {
	Follow bool `name:"follow" short:"f" help:"Follow log output in real time."`
	Lines  int  `name:"lines" short:"n" default:"50" help:"Number of recent log lines to display."`
}

// WatchServiceRemoveCmd stops, disables, and removes the watch service.
type WatchServiceRemoveCmd struct {
	JSON bool `name:"json" help:"Emit JSON output."`
}

type watchServiceConfig struct {
	BinaryPath    string
	ConfigDir     string
	Interval      time.Duration
	Webhooks      []string
	WebhookFormat string
	Desktop       bool
	Exec          string
	Profile       string
	LogPath       string
}

type watchServiceFile struct {
	Path    string `json:"path"`
	Mode    string `json:"mode"`
	Content string `json:"content"`
}

type watchServiceInstallResult struct {
	Platform string             `json:"platform"`
	DryRun   bool               `json:"dry_run"`
	Active   bool               `json:"active"`
	Interval string             `json:"interval"`
	Files    []watchServiceFile `json:"files,omitempty"`
	Commands []string           `json:"commands,omitempty"`
	Warnings []string           `json:"warnings,omitempty"`
	Notes    []string           `json:"notes,omitempty"`
}

type watchServiceStatus struct {
	Platform  string   `json:"platform"`
	Installed bool     `json:"installed"`
	Enabled   bool     `json:"enabled"`
	Active    bool     `json:"active"`
	State     string   `json:"state"`
	PID       int      `json:"pid,omitempty"`
	LastRun   string   `json:"last_run,omitempty"`
	NextRun   string   `json:"next_run,omitempty"`
	LastExit  string   `json:"last_exit,omitempty"`
	UnitPaths []string `json:"unit_paths,omitempty"`
	LogPath   string   `json:"log_path,omitempty"`
	Note      string   `json:"note,omitempty"`
}

type watchServiceRemoveResult struct {
	Platform     string   `json:"platform"`
	Removed      bool     `json:"removed"`
	RemovedFiles []string `json:"removed_files,omitempty"`
	Warnings     []string `json:"warnings,omitempty"`
	Note         string   `json:"note,omitempty"`
}

type watchServiceRunner interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
	Stream(ctx context.Context, out, errOut io.Writer, name string, args ...string) error
}

type execWatchServiceRunner struct{}

func (execWatchServiceRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, name, args...).CombinedOutput()
}

func (execWatchServiceRunner) Stream(ctx context.Context, out, errOut io.Writer, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdout = out
	cmd.Stderr = errOut
	return cmd.Run()
}

type watchServiceDriver interface {
	Install(ctx context.Context, env *watchServiceEnv, cfg watchServiceConfig, dryRun bool) (watchServiceInstallResult, error)
	Status(ctx context.Context, env *watchServiceEnv) (watchServiceStatus, error)
	Logs(ctx context.Context, env *watchServiceEnv, out io.Writer, follow bool, lines int) error
	Remove(ctx context.Context, env *watchServiceEnv) (watchServiceRemoveResult, error)
}

type watchServiceEnv struct {
	homeDir       string
	xdgConfigHome string
	pikConfigDir  string
	uid           int
	username      string
	executable    func() (string, error)
	lookPath      func(string) (string, error)
	runner        watchServiceRunner
	driver        watchServiceDriver
	errOut        io.Writer
	lingerPath    func(username string) string
}

// watchServiceEnvOverride allows tests to inject deterministic paths, runners,
// and drivers without modifying the host OS.
var watchServiceEnvOverride *watchServiceEnv

func resolveWatchServiceEnv() (*watchServiceEnv, error) {
	if watchServiceEnvOverride != nil {
		env := *watchServiceEnvOverride
		if env.runner == nil {
			env.runner = execWatchServiceRunner{}
		}
		if env.executable == nil {
			env.executable = resolveExecutablePath
		}
		if env.lookPath == nil {
			env.lookPath = exec.LookPath
		}
		if env.errOut == nil {
			env.errOut = os.Stderr
		}
		if env.driver == nil {
			env.driver = newPlatformWatchServiceDriver()
		}
		if env.lingerPath == nil {
			env.lingerPath = defaultLingerPath
		}
		return &env, nil
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("resolve home directory: %w", err)
	}
	cfgDir, err := resolvePikConfigDir()
	if err != nil {
		return nil, err
	}
	username := strings.TrimSpace(os.Getenv("USER"))
	if username == "" {
		if u, err := user.Current(); err == nil {
			username = u.Username
		}
	}
	return &watchServiceEnv{
		homeDir:       home,
		xdgConfigHome: strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")),
		pikConfigDir:  cfgDir,
		uid:           os.Getuid(),
		username:      username,
		executable:    resolveExecutablePath,
		lookPath:      exec.LookPath,
		runner:        execWatchServiceRunner{},
		driver:        newPlatformWatchServiceDriver(),
		errOut:        os.Stderr,
		lingerPath:    defaultLingerPath,
	}, nil
}

func defaultLingerPath(username string) string {
	return filepath.Join("/var/lib/systemd/linger", username)
}

func resolvePikConfigDir() (string, error) {
	if dir := strings.TrimSpace(os.Getenv("PIK_CONFIG_DIR")); dir != "" {
		return dir, nil
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("resolve config directory: %w", err)
	}
	return filepath.Join(base, "pik"), nil
}

func resolveExecutablePath() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("resolve pik binary path: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil && resolved != "" {
		return resolved, nil
	}
	return exe, nil
}

func (c *WatchServiceInstallCmd) Run(ctx context.Context, root *CLI, out io.Writer) error {
	if c.Interval < watchServiceMinInterval {
		return fmt.Errorf("--interval must be at least %s (got %s) to respect PIK rate limits", watchServiceMinInterval, c.Interval)
	}

	env, err := resolveWatchServiceEnv()
	if err != nil {
		return err
	}

	binPath, err := env.executable()
	if err != nil {
		return err
	}

	profile := ""
	if root != nil {
		profile = strings.TrimSpace(root.Profile)
	}

	cfg := watchServiceConfig{
		BinaryPath:    binPath,
		ConfigDir:     env.pikConfigDir,
		Interval:      c.Interval,
		Webhooks:      c.Webhook,
		WebhookFormat: c.WebhookFormat,
		Desktop:       c.Desktop,
		Exec:          c.Exec,
		Profile:       profile,
	}

	res, err := env.driver.Install(ctx, env, cfg, c.DryRun)
	if err != nil {
		return err
	}

	if warn := checkBinaryPathWarning(binPath); warn != "" {
		res.Warnings = append([]string{warn}, res.Warnings...)
	}

	if c.JSON {
		return writeJSONDoc(out, res, true)
	}

	if c.DryRun {
		for i, f := range res.Files {
			if i > 0 {
				fmt.Fprintln(out)
			}
			fmt.Fprintf(out, "# %s (mode %s)\n", f.Path, f.Mode)
			fmt.Fprint(out, f.Content)
			if !strings.HasSuffix(f.Content, "\n") {
				fmt.Fprintln(out)
			}
		}
		if len(res.Files) == 0 && len(res.Commands) > 0 {
			for _, cmd := range res.Commands {
				fmt.Fprintln(out, cmd)
			}
		}
		for _, w := range res.Warnings {
			fmt.Fprintf(env.errOut, "warning: %s\n", w)
		}
		for _, n := range res.Notes {
			fmt.Fprintf(env.errOut, "note: %s\n", n)
		}
		return nil
	}

	if len(res.Files) > 0 {
		fmt.Fprintf(out, "Installed background watch service (%s, interval %s):\n", res.Platform, res.Interval)
		for _, f := range res.Files {
			fmt.Fprintf(out, "  %s (mode %s)\n", f.Path, f.Mode)
		}
		if res.Active {
			fmt.Fprintln(out, "Service is enabled and active.")
		}
		fmt.Fprintln(out, "Check status with `pik watch service status` or view logs with `pik watch service logs --follow`.")
	} else {
		fmt.Fprintf(out, "Platform %s does not support automatic service installation.\n", res.Platform)
		if len(res.Commands) > 0 {
			fmt.Fprintln(out, "Run the following command to schedule periodic watch runs:")
			for _, cmd := range res.Commands {
				fmt.Fprintf(out, "  %s\n", cmd)
			}
		}
	}
	for _, w := range res.Warnings {
		fmt.Fprintf(env.errOut, "warning: %s\n", w)
	}
	for _, n := range res.Notes {
		fmt.Fprintf(out, "note: %s\n", n)
	}
	return nil
}

func (c *WatchServiceStatusCmd) Run(ctx context.Context, out io.Writer) error {
	env, err := resolveWatchServiceEnv()
	if err != nil {
		return err
	}
	st, err := env.driver.Status(ctx, env)
	if err != nil {
		return err
	}
	if c.JSON {
		return writeJSONDoc(out, st, true)
	}

	yesNo := func(b bool) string {
		if b {
			return "yes"
		}
		return "no"
	}
	fmt.Fprintf(out, "Platform:  %s\n", st.Platform)
	fmt.Fprintf(out, "Installed: %s\n", yesNo(st.Installed))
	fmt.Fprintf(out, "Enabled:   %s\n", yesNo(st.Enabled))
	fmt.Fprintf(out, "Active:    %s\n", yesNo(st.Active))
	if st.State != "" {
		fmt.Fprintf(out, "State:     %s\n", st.State)
	}
	if st.PID > 0 {
		fmt.Fprintf(out, "PID:       %d\n", st.PID)
	}
	if st.NextRun != "" {
		fmt.Fprintf(out, "Next run:  %s\n", st.NextRun)
	}
	if st.LastRun != "" {
		fmt.Fprintf(out, "Last run:  %s\n", st.LastRun)
	}
	if st.LastExit != "" {
		fmt.Fprintf(out, "Last exit: %s\n", st.LastExit)
	}
	for _, p := range st.UnitPaths {
		fmt.Fprintf(out, "Unit file: %s\n", p)
	}
	if st.LogPath != "" {
		fmt.Fprintf(out, "Log file:  %s\n", st.LogPath)
	}
	if st.Note != "" {
		fmt.Fprintf(out, "Note:      %s\n", st.Note)
	}
	return nil
}

func (c *WatchServiceLogsCmd) Run(ctx context.Context, out io.Writer) error {
	if c.Lines <= 0 {
		return fmt.Errorf("--lines must be positive")
	}
	env, err := resolveWatchServiceEnv()
	if err != nil {
		return err
	}
	return env.driver.Logs(ctx, env, out, c.Follow, c.Lines)
}

func (c *WatchServiceRemoveCmd) Run(ctx context.Context, out io.Writer) error {
	env, err := resolveWatchServiceEnv()
	if err != nil {
		return err
	}
	res, err := env.driver.Remove(ctx, env)
	if err != nil {
		return err
	}
	if c.JSON {
		return writeJSONDoc(out, res, true)
	}
	if res.Removed {
		fmt.Fprintf(out, "Removed background watch service (%s):\n", res.Platform)
		for _, f := range res.RemovedFiles {
			fmt.Fprintf(out, "  removed %s\n", f)
		}
	} else if res.Note != "" {
		fmt.Fprintln(out, res.Note)
	} else {
		fmt.Fprintf(out, "Background watch service (%s) is not installed.\n", res.Platform)
	}
	for _, w := range res.Warnings {
		fmt.Fprintf(env.errOut, "warning: %s\n", w)
	}
	return nil
}

// buildWatchRunArgs builds the CLI argument list (excluding the binary itself)
// invoked by the scheduled background service.
func buildWatchRunArgs(cfg watchServiceConfig) []string {
	var args []string
	if p := strings.TrimSpace(cfg.Profile); p != "" {
		args = append(args, "--profile", p)
	}
	args = append(args, "watch", "run", "--all")
	for _, wh := range cfg.Webhooks {
		if wh = strings.TrimSpace(wh); wh != "" {
			args = append(args, "--webhook", wh)
		}
	}
	if f := strings.TrimSpace(cfg.WebhookFormat); f != "" && f != "auto" {
		args = append(args, "--webhook-format", f)
	}
	if cfg.Desktop {
		args = append(args, "--desktop")
	}
	if cfg.Exec != "" {
		args = append(args, "--exec", cfg.Exec)
	}
	return args
}

// quoteSystemdArg quotes a single argument for systemd ExecStart= lines
// according to systemd.syntax(7) and escapes specifier (%) and env ($) sigils
// so shell snippets passed via --exec reach `sh -c` intact.
func quoteSystemdArg(arg string) string {
	escaped := strings.ReplaceAll(arg, `\`, `\\`)
	escaped = strings.ReplaceAll(escaped, `"`, `\"`)
	escaped = strings.ReplaceAll(escaped, `%`, `%%`)
	escaped = strings.ReplaceAll(escaped, `$`, `$$`)
	escaped = strings.ReplaceAll(escaped, "\n", `\n`)
	escaped = strings.ReplaceAll(escaped, "\r", `\r`)
	escaped = strings.ReplaceAll(escaped, "\t", `\t`)

	needsQuote := arg == "" ||
		strings.ContainsAny(arg, " \t\n\r\"'\\;$%`!&|<>()[]{}")
	if needsQuote {
		return `"` + escaped + `"`
	}
	return escaped
}

func quoteSystemdEnv(key, val string) string {
	escaped := strings.ReplaceAll(val, `\`, `\\`)
	escaped = strings.ReplaceAll(escaped, `"`, `\"`)
	escaped = strings.ReplaceAll(escaped, `%`, `%%`)
	if strings.ContainsAny(val, " \t\n\"'\\") {
		return fmt.Sprintf(`"%s=%s"`, key, escaped)
	}
	return fmt.Sprintf("%s=%s", key, escaped)
}

func formatSystemdDuration(d time.Duration) string {
	d = d.Round(time.Second)
	if d <= 0 {
		return "0s"
	}
	if d%time.Hour == 0 {
		return fmt.Sprintf("%dh", int(d/time.Hour))
	}
	if d%time.Minute == 0 {
		return fmt.Sprintf("%dm", int(d/time.Minute))
	}
	return fmt.Sprintf("%ds", int(d/time.Second))
}

func renderSystemdService(cfg watchServiceConfig) string {
	execParts := make([]string, 0, 1+len(cfg.Webhooks)*2+6)
	execParts = append(execParts, quoteSystemdArg(cfg.BinaryPath))
	for _, a := range buildWatchRunArgs(cfg) {
		execParts = append(execParts, quoteSystemdArg(a))
	}

	var b strings.Builder
	b.WriteString("[Unit]\n")
	b.WriteString("Description=PIK CLI Watch Runner\n")
	b.WriteString("After=network-online.target\n")
	b.WriteString("Wants=network-online.target\n\n")
	b.WriteString("[Service]\n")
	b.WriteString("Type=oneshot\n")
	b.WriteString("ExecStart=" + strings.Join(execParts, " ") + "\n")
	if strings.TrimSpace(cfg.ConfigDir) != "" {
		b.WriteString("Environment=" + quoteSystemdEnv("PIK_CONFIG_DIR", cfg.ConfigDir) + "\n")
	}
	b.WriteString("StandardOutput=journal\n")
	b.WriteString("StandardError=journal\n")
	return b.String()
}

func renderSystemdTimer(cfg watchServiceConfig) string {
	jitter := 60 * time.Second
	if cfg.Interval < 5*time.Minute {
		jitter = cfg.Interval / 5
		if jitter < 5*time.Second {
			jitter = 5 * time.Second
		}
	}

	var b strings.Builder
	b.WriteString("[Unit]\n")
	b.WriteString("Description=Run PIK CLI watches periodically\n\n")
	b.WriteString("[Timer]\n")
	b.WriteString("OnBootSec=2m\n")
	b.WriteString("OnUnitActiveSec=" + formatSystemdDuration(cfg.Interval) + "\n")
	b.WriteString(fmt.Sprintf("RandomizedDelaySec=%ds\n", int(jitter.Round(time.Second)/time.Second)))
	b.WriteString("Persistent=true\n\n")
	b.WriteString("[Install]\n")
	b.WriteString("WantedBy=timers.target\n")
	return b.String()
}

func xmlEscapeString(s string) string {
	var buf bytes.Buffer
	_ = xml.EscapeText(&buf, []byte(s))
	return buf.String()
}

func renderLaunchdPlist(cfg watchServiceConfig) string {
	intervalSec := int(cfg.Interval.Round(time.Second) / time.Second)
	if intervalSec < 60 {
		intervalSec = 60
	}

	progArgs := append([]string{cfg.BinaryPath}, buildWatchRunArgs(cfg)...)

	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	b.WriteString(`<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">` + "\n")
	b.WriteString(`<plist version="1.0">` + "\n")
	b.WriteString("<dict>\n")
	b.WriteString("  <key>Label</key>\n")
	b.WriteString("  <string>" + xmlEscapeString(watchLaunchdLabel) + "</string>\n")
	b.WriteString("  <key>ProgramArguments</key>\n")
	b.WriteString("  <array>\n")
	for _, a := range progArgs {
		b.WriteString("    <string>" + xmlEscapeString(a) + "</string>\n")
	}
	b.WriteString("  </array>\n")
	if strings.TrimSpace(cfg.ConfigDir) != "" {
		b.WriteString("  <key>EnvironmentVariables</key>\n")
		b.WriteString("  <dict>\n")
		b.WriteString("    <key>PIK_CONFIG_DIR</key>\n")
		b.WriteString("    <string>" + xmlEscapeString(cfg.ConfigDir) + "</string>\n")
		b.WriteString("  </dict>\n")
	}
	b.WriteString("  <key>StartInterval</key>\n")
	b.WriteString(fmt.Sprintf("  <integer>%d</integer>\n", intervalSec))
	b.WriteString("  <key>RunAtLoad</key>\n")
	b.WriteString("  <true/>\n")
	if strings.TrimSpace(cfg.LogPath) != "" {
		escapedLog := xmlEscapeString(cfg.LogPath)
		b.WriteString("  <key>StandardOutPath</key>\n")
		b.WriteString("  <string>" + escapedLog + "</string>\n")
		b.WriteString("  <key>StandardErrorPath</key>\n")
		b.WriteString("  <string>" + escapedLog + "</string>\n")
	}
	b.WriteString("</dict>\n")
	b.WriteString("</plist>\n")
	return b.String()
}

func quoteWindowsArg(arg string) string {
	if arg == "" {
		return `""`
	}
	if !strings.ContainsAny(arg, " \t\"&|<>^%") {
		return arg
	}
	return `"` + strings.ReplaceAll(arg, `"`, `\"`) + `"`
}

func renderWindowsSchtasks(cfg watchServiceConfig) string {
	minutes := int(cfg.Interval.Round(time.Minute) / time.Minute)
	if minutes < 1 {
		minutes = 1
	}
	parts := append([]string{cfg.BinaryPath}, buildWatchRunArgs(cfg)...)
	quoted := make([]string, len(parts))
	for i, p := range parts {
		quoted[i] = quoteWindowsArg(p)
	}
	taskCmd := strings.Join(quoted, " ")
	escapedTaskCmd := strings.ReplaceAll(taskCmd, `"`, `\"`)
	return fmt.Sprintf(`schtasks /Create /SC MINUTE /MO %d /TN "%s" /TR "%s" /F`, minutes, watchWindowsTaskName, escapedTaskCmd)
}

func checkBinaryPathWarning(binPath string) string {
	cleaned := filepath.Clean(binPath)
	tmpDir := filepath.Clean(os.TempDir())
	if strings.HasPrefix(cleaned, "/tmp/") ||
		(tmpDir != "" && tmpDir != "/" && strings.HasPrefix(cleaned, tmpDir+string(filepath.Separator))) ||
		strings.Contains(cleaned, "go-build") {
		return fmt.Sprintf("binary path %q looks temporary; install `pik` to a stable path (e.g. /usr/local/bin/pik) and re-run `pik watch service install`", cleaned)
	}
	parent := filepath.Dir(cleaned)
	if filepath.Base(parent) == "bin" {
		repoRoot := filepath.Dir(parent)
		if info, err := os.Stat(filepath.Join(repoRoot, ".git")); err == nil && info.IsDir() {
			return fmt.Sprintf("binary path %q is inside a git repository; consider installing `pik` to a stable PATH location (e.g. /usr/local/bin/pik)", cleaned)
		}
	}
	return ""
}

func writePrivateFile(path, content string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create directory for %s: %w", path, err)
	}
	if err := os.WriteFile(path, []byte(content), watchServiceFileMode); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := os.Chmod(path, watchServiceFileMode); err != nil {
		return fmt.Errorf("chmod %s: %w", path, err)
	}
	return nil
}

// --- Linux systemd user service driver ---

type systemdWatchServiceDriver struct{}

func (d *systemdWatchServiceDriver) unitPaths(env *watchServiceEnv) (servicePath, timerPath string) {
	base := env.xdgConfigHome
	if base == "" {
		base = filepath.Join(env.homeDir, ".config")
	}
	dir := filepath.Join(base, "systemd", "user")
	return filepath.Join(dir, watchServiceName+".service"), filepath.Join(dir, watchServiceName+".timer")
}

func (d *systemdWatchServiceDriver) Install(ctx context.Context, env *watchServiceEnv, cfg watchServiceConfig, dryRun bool) (watchServiceInstallResult, error) {
	servicePath, timerPath := d.unitPaths(env)
	serviceContent := renderSystemdService(cfg)
	timerContent := renderSystemdTimer(cfg)

	res := watchServiceInstallResult{
		Platform: "linux (systemd)",
		DryRun:   dryRun,
		Interval: formatSystemdDuration(cfg.Interval),
		Files: []watchServiceFile{
			{Path: servicePath, Mode: "0600", Content: serviceContent},
			{Path: timerPath, Mode: "0600", Content: timerContent},
		},
		Commands: []string{
			"systemctl --user daemon-reload",
			"systemctl --user enable --now " + watchServiceName + ".timer",
		},
	}

	if cfg.Desktop {
		if _, err := env.lookPath("notify-send"); err != nil {
			res.Warnings = append(res.Warnings, "`notify-send` not found in PATH; install libnotify-bin/libnotify for --desktop notifications")
		}
	}

	if env.username != "" && env.lingerPath != nil {
		if _, err := os.Stat(env.lingerPath(env.username)); err != nil {
			res.Notes = append(res.Notes, fmt.Sprintf("for headless/SSH servers, run `loginctl enable-linger %s` so watches keep running after logout", env.username))
		}
	}

	if dryRun {
		return res, nil
	}

	if err := writePrivateFile(servicePath, serviceContent); err != nil {
		return res, err
	}
	if err := writePrivateFile(timerPath, timerContent); err != nil {
		return res, err
	}

	if out, err := env.runner.Run(ctx, "systemctl", "--user", "daemon-reload"); err != nil {
		return res, fmt.Errorf("systemctl --user daemon-reload failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	if out, err := env.runner.Run(ctx, "systemctl", "--user", "enable", "--now", watchServiceName+".timer"); err != nil {
		return res, fmt.Errorf("systemctl --user enable --now %s.timer failed: %w (%s)", watchServiceName, err, strings.TrimSpace(string(out)))
	}
	res.Active = true
	return res, nil
}

func (d *systemdWatchServiceDriver) Status(ctx context.Context, env *watchServiceEnv) (watchServiceStatus, error) {
	servicePath, timerPath := d.unitPaths(env)
	_, errSvc := os.Stat(servicePath)
	_, errTmr := os.Stat(timerPath)
	installed := errSvc == nil || errTmr == nil

	st := watchServiceStatus{
		Platform:  "linux (systemd)",
		Installed: installed,
		State:     "not installed",
		UnitPaths: []string{servicePath, timerPath},
	}
	if !installed {
		return st, nil
	}

	timerOut, timerErr := env.runner.Run(ctx, "systemctl", "--user", "show", watchServiceName+".timer",
		"--property=LoadState,UnitFileState,ActiveState,SubState,NextElapseUSecRealtime,LastTriggerUSec", "--no-pager")
	if timerErr != nil {
		st.State = "unknown"
		st.Note = fmt.Sprintf("systemctl --user show failed: %v (%s)", timerErr, strings.TrimSpace(string(timerOut)))
		return st, nil
	}
	tProps := parseKeyValueLines(string(timerOut))
	st.Enabled = tProps["UnitFileState"] == "enabled"
	st.Active = tProps["ActiveState"] == "active"
	st.State = formatSystemdState(tProps["ActiveState"], tProps["SubState"])
	if v := tProps["NextElapseUSecRealtime"]; v != "" && v != "n/a" {
		st.NextRun = v
	}
	if v := tProps["LastTriggerUSec"]; v != "" && v != "n/a" {
		st.LastRun = v
	}

	svcOut, svcErr := env.runner.Run(ctx, "systemctl", "--user", "show", watchServiceName+".service",
		"--property=MainPID,ExecMainStatus,ExecMainExitTimestamp", "--no-pager")
	if svcErr == nil {
		sProps := parseKeyValueLines(string(svcOut))
		if pid, err := strconv.Atoi(sProps["MainPID"]); err == nil && pid > 0 {
			st.PID = pid
		}
		if code := sProps["ExecMainStatus"]; code != "" {
			st.LastExit = code
		}
		if st.LastRun == "" {
			if ts := sProps["ExecMainExitTimestamp"]; ts != "" && ts != "n/a" {
				st.LastRun = ts
			}
		}
	}
	return st, nil
}

func (d *systemdWatchServiceDriver) Logs(ctx context.Context, env *watchServiceEnv, out io.Writer, follow bool, lines int) error {
	args := []string{"--user", "-u", watchServiceName + ".service", "-n", strconv.Itoa(lines), "--no-pager"}
	if follow {
		args = append(args, "-f")
	}
	if err := env.runner.Stream(ctx, out, env.errOut, "journalctl", args...); err != nil {
		return fmt.Errorf("journalctl failed: %w", err)
	}
	return nil
}

func (d *systemdWatchServiceDriver) Remove(ctx context.Context, env *watchServiceEnv) (watchServiceRemoveResult, error) {
	servicePath, timerPath := d.unitPaths(env)
	res := watchServiceRemoveResult{
		Platform: "linux (systemd)",
	}

	if out, err := env.runner.Run(ctx, "systemctl", "--user", "disable", "--now", watchServiceName+".timer"); err != nil {
		msg := strings.TrimSpace(string(out))
		if msg != "" && !strings.Contains(strings.ToLower(msg), "not loaded") && !strings.Contains(strings.ToLower(msg), "does not exist") {
			res.Warnings = append(res.Warnings, fmt.Sprintf("systemctl disable timer: %s", msg))
		}
	}
	_, _ = env.runner.Run(ctx, "systemctl", "--user", "stop", watchServiceName+".service")

	for _, p := range []string{timerPath, servicePath} {
		if err := os.Remove(p); err == nil {
			res.Removed = true
			res.RemovedFiles = append(res.RemovedFiles, p)
		} else if !errors.Is(err, os.ErrNotExist) {
			return res, fmt.Errorf("remove %s: %w", p, err)
		}
	}

	if res.Removed {
		if out, err := env.runner.Run(ctx, "systemctl", "--user", "daemon-reload"); err != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("systemctl daemon-reload: %v (%s)", err, strings.TrimSpace(string(out))))
		}
	}
	return res, nil
}

// --- macOS launchd LaunchAgent driver ---

type launchdWatchServiceDriver struct{}

func (d *launchdWatchServiceDriver) paths(env *watchServiceEnv) (plistPath, logPath string) {
	plistPath = filepath.Join(env.homeDir, "Library", "LaunchAgents", watchLaunchdLabel+".plist")
	logPath = filepath.Join(env.homeDir, "Library", "Logs", watchServiceName+".log")
	return plistPath, logPath
}

func (d *launchdWatchServiceDriver) domainTarget(env *watchServiceEnv) string {
	return fmt.Sprintf("gui/%d", env.uid)
}

func (d *launchdWatchServiceDriver) serviceTarget(env *watchServiceEnv) string {
	return fmt.Sprintf("gui/%d/%s", env.uid, watchLaunchdLabel)
}

func (d *launchdWatchServiceDriver) Install(ctx context.Context, env *watchServiceEnv, cfg watchServiceConfig, dryRun bool) (watchServiceInstallResult, error) {
	plistPath, logPath := d.paths(env)
	cfg.LogPath = logPath
	plistContent := renderLaunchdPlist(cfg)

	domain := d.domainTarget(env)
	res := watchServiceInstallResult{
		Platform: "darwin (launchd)",
		DryRun:   dryRun,
		Interval: formatSystemdDuration(cfg.Interval),
		Files: []watchServiceFile{
			{Path: plistPath, Mode: "0600", Content: plistContent},
		},
		Commands: []string{
			fmt.Sprintf("launchctl bootstrap %s %s", domain, plistPath),
		},
	}

	if dryRun {
		return res, nil
	}

	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		return res, fmt.Errorf("create log directory: %w", err)
	}
	if err := writePrivateFile(plistPath, plistContent); err != nil {
		return res, err
	}

	// Unload any previously bootstrapped agent before re-bootstrapping.
	_, _ = env.runner.Run(ctx, "launchctl", "bootout", d.serviceTarget(env))
	if out, err := env.runner.Run(ctx, "launchctl", "bootstrap", domain, plistPath); err != nil {
		return res, fmt.Errorf("launchctl bootstrap failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	res.Active = true
	return res, nil
}

func (d *launchdWatchServiceDriver) Status(ctx context.Context, env *watchServiceEnv) (watchServiceStatus, error) {
	plistPath, logPath := d.paths(env)
	_, err := os.Stat(plistPath)
	installed := err == nil

	st := watchServiceStatus{
		Platform:  "darwin (launchd)",
		Installed: installed,
		State:     "not installed",
		UnitPaths: []string{plistPath},
		LogPath:   logPath,
	}
	if !installed {
		return st, nil
	}

	out, runErr := env.runner.Run(ctx, "launchctl", "print", d.serviceTarget(env))
	if runErr != nil {
		st.State = "unloaded"
		return st, nil
	}
	st.Enabled = true
	st.Active = true
	st.State = "loaded"
	for _, line := range strings.Split(string(out), "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, "state ="):
			st.State = strings.TrimSpace(strings.TrimPrefix(trimmed, "state ="))
		case strings.HasPrefix(trimmed, "pid ="):
			if pid, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(trimmed, "pid ="))); err == nil && pid > 0 {
				st.PID = pid
			}
		case strings.HasPrefix(trimmed, "last exit code ="):
			st.LastExit = strings.TrimSpace(strings.TrimPrefix(trimmed, "last exit code ="))
		}
	}
	return st, nil
}

func (d *launchdWatchServiceDriver) Logs(ctx context.Context, env *watchServiceEnv, out io.Writer, follow bool, lines int) error {
	_, logPath := d.paths(env)
	if follow {
		if err := env.runner.Stream(ctx, out, env.errOut, "tail", "-n", strconv.Itoa(lines), "-f", logPath); err != nil {
			return fmt.Errorf("tail %s failed: %w", logPath, err)
		}
		return nil
	}
	return writeTailLines(out, logPath, lines)
}

func (d *launchdWatchServiceDriver) Remove(ctx context.Context, env *watchServiceEnv) (watchServiceRemoveResult, error) {
	plistPath, _ := d.paths(env)
	res := watchServiceRemoveResult{
		Platform: "darwin (launchd)",
	}
	_, _ = env.runner.Run(ctx, "launchctl", "bootout", d.serviceTarget(env))
	if err := os.Remove(plistPath); err == nil {
		res.Removed = true
		res.RemovedFiles = append(res.RemovedFiles, plistPath)
	} else if !errors.Is(err, os.ErrNotExist) {
		return res, fmt.Errorf("remove %s: %w", plistPath, err)
	}
	return res, nil
}

// --- unsupported OS fallback driver ---

type fallbackWatchServiceDriver struct {
	goos string
}

func (d *fallbackWatchServiceDriver) platformLabel() string {
	if d.goos == "windows" {
		return "windows (schtasks)"
	}
	if d.goos != "" {
		return d.goos + " (manual)"
	}
	return "unsupported (manual)"
}

func (d *fallbackWatchServiceDriver) Install(_ context.Context, _ *watchServiceEnv, cfg watchServiceConfig, dryRun bool) (watchServiceInstallResult, error) {
	cmd := renderWindowsSchtasks(cfg)
	return watchServiceInstallResult{
		Platform: d.platformLabel(),
		DryRun:   dryRun,
		Active:   false,
		Interval: formatSystemdDuration(cfg.Interval),
		Commands: []string{cmd},
		Notes: []string{
			"automatic user service installation is supported on Linux (systemd), macOS (launchd) and Windows (Task Scheduler)",
			"on other systems, schedule `pik watch run --all` with cron; the Task Scheduler command above is for reference",
		},
	}, nil
}

func (d *fallbackWatchServiceDriver) Status(_ context.Context, _ *watchServiceEnv) (watchServiceStatus, error) {
	return watchServiceStatus{
		Platform:  d.platformLabel(),
		Installed: false,
		State:     "manual",
		Note:      fmt.Sprintf(`check Task Scheduler with: schtasks /Query /TN "%s" /V /FO LIST`, watchWindowsTaskName),
	}, nil
}

func (d *fallbackWatchServiceDriver) Logs(_ context.Context, _ *watchServiceEnv, out io.Writer, _ bool, _ int) error {
	fmt.Fprintln(out, "Background service log tailing is supported on Linux (systemd), macOS (launchd) and Windows (Task Scheduler).")
	return nil
}

func (d *fallbackWatchServiceDriver) Remove(_ context.Context, _ *watchServiceEnv) (watchServiceRemoveResult, error) {
	return watchServiceRemoveResult{
		Platform: d.platformLabel(),
		Removed:  false,
		Note:     fmt.Sprintf(`remove the Windows scheduled task with: schtasks /Delete /TN "%s" /F`, watchWindowsTaskName),
	}, nil
}

// --- helpers ---

func parseKeyValueLines(raw string) map[string]string {
	m := make(map[string]string)
	for _, line := range strings.Split(raw, "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			m[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	return m
}

func formatSystemdState(active, sub string) string {
	active = strings.TrimSpace(active)
	sub = strings.TrimSpace(sub)
	switch {
	case active != "" && sub != "":
		return fmt.Sprintf("%s (%s)", active, sub)
	case active != "":
		return active
	default:
		return "unknown"
	}
}

func writeTailLines(out io.Writer, path string, n int) error {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			fmt.Fprintf(out, "no log file found at %s (service may not have run yet)\n", path)
			return nil
		}
		return fmt.Errorf("open log file %s: %w", path, err)
	}
	defer f.Close()

	ring := make([]string, 0, n)
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	first := true
	for scanner.Scan() {
		line := scanner.Text()
		if first {
			// Logs written by Windows PowerShell start with a UTF-8 BOM.
			line = strings.TrimPrefix(line, "\ufeff")
			first = false
		}
		if len(ring) < n {
			ring = append(ring, line)
		} else {
			copy(ring, ring[1:])
			ring[n-1] = line
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("read log file %s: %w", path, err)
	}
	for _, line := range ring {
		fmt.Fprintln(out, line)
	}
	return nil
}
