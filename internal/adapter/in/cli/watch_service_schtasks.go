package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
)

// --- Windows Task Scheduler driver ---
//
// The driver has no build tag so its rendering and command logic is unit
// tested on every platform; watch_service_windows.go selects it at runtime.
//
// Layout under the PIK config directory (%AppData%\pik by default):
//
//	service\pik-watch.xml  Task Scheduler definition (UTF-16LE with BOM)
//	service\pik-watch.ps1  wrapper that runs `pik watch run --all` and
//	                       appends stdout/stderr to the log file
//	logs\pik-watch.log     run log read by `pik watch service logs`
//
// The task runs as the installing user with an interactive token and the
// least privilege run level, so installation needs no administrator rights
// and no stored password. It only runs while that user is signed in.
//
// UNVERIFIED: written without access to a Windows machine. The XML follows
// the documented Task Scheduler 1.2 schema and the status parser reads the
// English `schtasks /Query /V /FO LIST` labels; localized Windows prints
// translated labels, which degrade to a "unknown" state rather than failing.

const (
	schtasksPlatform        = "windows (Task Scheduler)"
	schtasksExecutionLimit  = "PT1H"
	schtasksNeverRunResult  = "267011" // SCHED_S_TASK_HAS_NOT_RUN (0x41303)
	schtasksRunningResult   = "267009" // SCHED_S_TASK_RUNNING (0x41301)
	schtasksStartBoundaryTZ = "2006-01-02T15:04:05"
)

type schtasksWatchServiceDriver struct {
	// now is injectable for deterministic StartBoundary values in tests.
	now func() time.Time
}

func (d *schtasksWatchServiceDriver) clock() time.Time {
	if d.now != nil {
		return d.now()
	}
	return time.Now()
}

func (d *schtasksWatchServiceDriver) paths(env *watchServiceEnv) (xmlPath, scriptPath, logPath string) {
	serviceDir := filepath.Join(env.pikConfigDir, "service")
	xmlPath = filepath.Join(serviceDir, watchServiceName+".xml")
	scriptPath = filepath.Join(serviceDir, watchServiceName+".ps1")
	logPath = filepath.Join(env.pikConfigDir, "logs", watchServiceName+".log")
	return xmlPath, scriptPath, logPath
}

func (d *schtasksWatchServiceDriver) Install(ctx context.Context, env *watchServiceEnv, cfg watchServiceConfig, dryRun bool) (watchServiceInstallResult, error) {
	xmlPath, scriptPath, logPath := d.paths(env)
	cfg.LogPath = logPath

	scriptContent := renderWindowsWatchScript(cfg)
	xmlContent := renderWindowsTaskXML(cfg, scriptPath, d.clock())

	res := watchServiceInstallResult{
		Platform: schtasksPlatform,
		DryRun:   dryRun,
		Interval: formatSystemdDuration(cfg.Interval),
		Files: []watchServiceFile{
			{Path: scriptPath, Mode: "0600", Content: scriptContent},
			{Path: xmlPath, Mode: "0600", Content: xmlContent},
		},
		Commands: []string{
			fmt.Sprintf(`schtasks /Create /TN "%s" /XML "%s" /F`, watchWindowsTaskName, xmlPath),
		},
		Notes: []string{
			"the task runs only while you are signed in to Windows",
			"the task definition is written as UTF-16 and the script as UTF-8, each with a byte order mark",
		},
	}
	if cfg.Desktop {
		if _, err := env.lookPath("notify-send"); err != nil {
			res.Warnings = append(res.Warnings, "--desktop uses `notify-send`, which was not found in PATH; desktop notifications will not appear on Windows")
		}
	}
	if cfg.Exec != "" {
		if _, err := env.lookPath("sh"); err != nil {
			res.Warnings = append(res.Warnings, "--exec runs its command with `sh -c`, which was not found in PATH; install Git for Windows or another shell that provides sh")
		}
	}

	if dryRun {
		return res, nil
	}

	if _, err := env.lookPath("schtasks"); err != nil {
		return res, fmt.Errorf("schtasks not found in PATH: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		return res, fmt.Errorf("create log directory: %w", err)
	}
	// Windows PowerShell 5.1 reads a script without a BOM in the ANSI code
	// page, which garbles non-ASCII paths such as a user name with "š".
	if err := writePrivateBytes(scriptPath, append([]byte{0xEF, 0xBB, 0xBF}, scriptContent...)); err != nil {
		return res, err
	}
	if err := writePrivateBytes(xmlPath, encodeUTF16LEWithBOM(xmlContent)); err != nil {
		return res, err
	}
	if out, err := env.runner.Run(ctx, "schtasks", "/Create", "/TN", watchWindowsTaskName, "/XML", xmlPath, "/F"); err != nil {
		return res, fmt.Errorf("schtasks /Create failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	res.Active = true
	return res, nil
}

func (d *schtasksWatchServiceDriver) Status(ctx context.Context, env *watchServiceEnv) (watchServiceStatus, error) {
	xmlPath, scriptPath, logPath := d.paths(env)
	st := watchServiceStatus{
		Platform:  schtasksPlatform,
		State:     "not installed",
		UnitPaths: []string{xmlPath, scriptPath},
		LogPath:   logPath,
	}
	out, err := env.runner.Run(ctx, "schtasks", "/Query", "/TN", watchWindowsTaskName, "/V", "/FO", "LIST")
	if err != nil {
		if _, statErr := os.Stat(xmlPath); statErr == nil {
			st.State = "files present, task not registered"
			st.Note = "re-run `pik watch service install` to register the scheduled task"
		}
		return st, nil
	}
	applySchtasksQuery(&st, string(out))
	return st, nil
}

// applySchtasksQuery fills status fields from `schtasks /Query /V /FO LIST`.
// UNVERIFIED: labels are the English ones; unknown labels are ignored.
func applySchtasksQuery(st *watchServiceStatus, raw string) {
	st.Installed = true
	fields := parseSchtasksList(raw)

	status := fields["status"]
	taskState := strings.ToLower(fields["scheduled task state"])

	switch {
	case taskState == "disabled" || strings.EqualFold(status, "Disabled"):
		st.Enabled = false
	case taskState == "enabled" || status != "":
		st.Enabled = true
	}
	st.Active = st.Enabled
	switch {
	case status != "":
		st.State = strings.ToLower(status)
	case st.Enabled:
		st.State = "enabled"
	default:
		st.State = "unknown"
	}

	if v := schtasksTime(fields["next run time"]); v != "" {
		st.NextRun = v
	}
	if v := schtasksTime(fields["last run time"]); v != "" {
		st.LastRun = v
	}
	switch r := fields["last result"]; r {
	case "":
	case schtasksNeverRunResult:
		st.LastExit = "not run yet"
	case schtasksRunningResult:
		st.LastExit = "running"
	default:
		st.LastExit = r
	}
}

// parseSchtasksList reads "Label: value" lines into a map keyed by the
// lower-cased label. The first occurrence of a label wins, because the
// verbose listing repeats some labels for every trigger.
func parseSchtasksList(raw string) map[string]string {
	m := make(map[string]string)
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		label, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(label))
		if key == "" {
			continue
		}
		if _, seen := m[key]; seen {
			continue
		}
		m[key] = strings.TrimSpace(value)
	}
	return m
}

// schtasksTime passes a Task Scheduler time through as printed (it is in the
// local clock and locale format), dropping the placeholders Task Scheduler
// prints when there is no time.
func schtasksTime(v string) string {
	v = strings.TrimSpace(v)
	switch strings.ToLower(v) {
	case "", "n/a", "never", "11/30/1999 12:00:00 am":
		return ""
	}
	return v
}

func (d *schtasksWatchServiceDriver) Logs(ctx context.Context, env *watchServiceEnv, out io.Writer, follow bool, lines int) error {
	_, _, logPath := d.paths(env)
	if !follow {
		return writeTailLines(out, logPath, lines)
	}
	if _, err := os.Stat(logPath); errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(out, "no log file found at %s (service may not have run yet)\n", logPath)
		return nil
	}
	script := fmt.Sprintf("Get-Content -LiteralPath %s -Tail %d -Wait -Encoding UTF8", quotePowerShellArg(logPath), lines)
	if err := env.runner.Stream(ctx, out, env.errOut, "powershell", "-NoProfile", "-NonInteractive", "-Command", script); err != nil {
		return fmt.Errorf("follow %s failed: %w", logPath, err)
	}
	return nil
}

func (d *schtasksWatchServiceDriver) Remove(ctx context.Context, env *watchServiceEnv) (watchServiceRemoveResult, error) {
	xmlPath, scriptPath, _ := d.paths(env)
	res := watchServiceRemoveResult{Platform: schtasksPlatform}

	out, delErr := env.runner.Run(ctx, "schtasks", "/Delete", "/TN", watchWindowsTaskName, "/F")
	if delErr == nil {
		res.Removed = true
	}
	for _, p := range []string{xmlPath, scriptPath} {
		if err := os.Remove(p); err == nil {
			res.Removed = true
			res.RemovedFiles = append(res.RemovedFiles, p)
		} else if !errors.Is(err, os.ErrNotExist) {
			return res, fmt.Errorf("remove %s: %w", p, err)
		}
	}
	if delErr != nil && len(res.RemovedFiles) > 0 {
		res.Warnings = append(res.Warnings, fmt.Sprintf("schtasks /Delete failed: %v (%s); check Task Scheduler for a leftover %q task", delErr, strings.TrimSpace(string(out)), watchWindowsTaskName))
	}
	return res, nil
}

// renderWindowsWatchScript renders the PowerShell wrapper that Task
// Scheduler runs. Task Scheduler cannot redirect output itself, so the
// wrapper appends pik's stdout and stderr to the log file.
func renderWindowsWatchScript(cfg watchServiceConfig) string {
	quotedArgs := make([]string, 0, 8)
	for _, a := range buildWatchRunArgs(cfg) {
		quotedArgs = append(quotedArgs, quotePowerShellArg(a))
	}
	logPath := quotePowerShellArg(cfg.LogPath)

	var b strings.Builder
	b.WriteString("# Generated by `pik watch service install`. Re-run that command to change it.\n")
	b.WriteString("$ErrorActionPreference = 'Continue'\n")
	if strings.TrimSpace(cfg.ConfigDir) != "" {
		b.WriteString("$env:PIK_CONFIG_DIR = " + quotePowerShellArg(cfg.ConfigDir) + "\n")
	}
	b.WriteString("$log = " + logPath + "\n")
	b.WriteString("$null = New-Item -ItemType Directory -Force -Path (Split-Path -Parent $log)\n")
	b.WriteString("\"--- $((Get-Date).ToUniversalTime().ToString('s'))Z pik watch run\" | Out-File -FilePath $log -Append -Encoding utf8\n")
	b.WriteString("& " + quotePowerShellArg(cfg.BinaryPath))
	for _, a := range quotedArgs {
		b.WriteString(" " + a)
	}
	b.WriteString(" 2>&1 | ForEach-Object { \"$_\" } | Out-File -FilePath $log -Append -Encoding utf8\n")
	b.WriteString("exit $LASTEXITCODE\n")
	return b.String()
}

// renderWindowsTaskXML renders a Task Scheduler 1.2 task definition that
// starts at install time and repeats every interval, indefinitely.
func renderWindowsTaskXML(cfg watchServiceConfig, scriptPath string, now time.Time) string {
	args := "-NoProfile -NonInteractive -ExecutionPolicy Bypass -WindowStyle Hidden -File " + `"` + scriptPath + `"`

	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-16"?>` + "\n")
	b.WriteString(`<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">` + "\n")
	b.WriteString("  <RegistrationInfo>\n")
	b.WriteString("    <Description>Runs all saved PIK watches (pik watch run --all) periodically.</Description>\n")
	b.WriteString(`    <URI>\` + xmlEscapeString(watchWindowsTaskName) + "</URI>\n")
	b.WriteString("  </RegistrationInfo>\n")
	b.WriteString("  <Triggers>\n")
	b.WriteString("    <TimeTrigger>\n")
	b.WriteString("      <Repetition>\n")
	b.WriteString("        <Interval>" + formatISO8601Minutes(cfg.Interval) + "</Interval>\n")
	b.WriteString("        <StopAtDurationEnd>false</StopAtDurationEnd>\n")
	b.WriteString("      </Repetition>\n")
	b.WriteString("      <StartBoundary>" + now.Format(schtasksStartBoundaryTZ) + "</StartBoundary>\n")
	b.WriteString("      <Enabled>true</Enabled>\n")
	b.WriteString("    </TimeTrigger>\n")
	b.WriteString("  </Triggers>\n")
	b.WriteString("  <Principals>\n")
	b.WriteString(`    <Principal id="Author">` + "\n")
	b.WriteString("      <LogonType>InteractiveToken</LogonType>\n")
	b.WriteString("      <RunLevel>LeastPrivilege</RunLevel>\n")
	b.WriteString("    </Principal>\n")
	b.WriteString("  </Principals>\n")
	b.WriteString("  <Settings>\n")
	b.WriteString("    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>\n")
	b.WriteString("    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>\n")
	b.WriteString("    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>\n")
	b.WriteString("    <StartWhenAvailable>true</StartWhenAvailable>\n")
	b.WriteString("    <RunOnlyIfNetworkAvailable>true</RunOnlyIfNetworkAvailable>\n")
	b.WriteString("    <Enabled>true</Enabled>\n")
	b.WriteString("    <Hidden>false</Hidden>\n")
	b.WriteString("    <ExecutionTimeLimit>" + schtasksExecutionLimit + "</ExecutionTimeLimit>\n")
	b.WriteString("  </Settings>\n")
	b.WriteString(`  <Actions Context="Author">` + "\n")
	b.WriteString("    <Exec>\n")
	b.WriteString("      <Command>powershell.exe</Command>\n")
	b.WriteString("      <Arguments>" + xmlEscapeString(args) + "</Arguments>\n")
	if strings.TrimSpace(cfg.ConfigDir) != "" {
		b.WriteString("      <WorkingDirectory>" + xmlEscapeString(cfg.ConfigDir) + "</WorkingDirectory>\n")
	}
	b.WriteString("    </Exec>\n")
	b.WriteString("  </Actions>\n")
	b.WriteString("</Task>\n")
	return b.String()
}

// formatISO8601Minutes renders an interval as an ISO 8601 duration in whole
// minutes (Task Scheduler's repetition granularity), at least PT1M.
func formatISO8601Minutes(d time.Duration) string {
	minutes := int(d.Round(time.Minute) / time.Minute)
	if minutes < 1 {
		minutes = 1
	}
	h, m := minutes/60, minutes%60
	switch {
	case h > 0 && m > 0:
		return "PT" + strconv.Itoa(h) + "H" + strconv.Itoa(m) + "M"
	case h > 0:
		return "PT" + strconv.Itoa(h) + "H"
	default:
		return "PT" + strconv.Itoa(m) + "M"
	}
}

// quotePowerShellArg quotes a value as a PowerShell single-quoted string.
// PowerShell also treats the typographic single quotes U+2018..U+201B as
// quote characters, so each of those is doubled too.
func quotePowerShellArg(s string) string {
	var b strings.Builder
	b.WriteByte('\'')
	for _, r := range s {
		switch r {
		case '\'', '‘', '’', '‚', '‛':
			b.WriteRune(r)
		}
		b.WriteRune(r)
	}
	b.WriteByte('\'')
	return b.String()
}

// encodeUTF16LEWithBOM encodes s as UTF-16 little endian with a byte order
// mark, the encoding `schtasks /Create /XML` reads reliably.
func encodeUTF16LEWithBOM(s string) []byte {
	units := utf16.Encode([]rune(s))
	var buf bytes.Buffer
	buf.Grow(2 + 2*len(units))
	buf.Write([]byte{0xFF, 0xFE})
	for _, u := range units {
		buf.WriteByte(byte(u))
		buf.WriteByte(byte(u >> 8))
	}
	return buf.Bytes()
}

func writePrivateBytes(path string, content []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create directory for %s: %w", path, err)
	}
	if err := os.WriteFile(path, content, watchServiceFileMode); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := os.Chmod(path, watchServiceFileMode); err != nil {
		return fmt.Errorf("chmod %s: %w", path, err)
	}
	return nil
}
