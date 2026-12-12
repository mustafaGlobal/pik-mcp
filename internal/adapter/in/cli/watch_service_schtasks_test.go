package cli

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
)

func fixedInstallTime() time.Time {
	return time.Date(2026, 12, 12, 9, 30, 0, 0, time.UTC)
}

func newSchtasksTestEnv(t *testing.T, runner *fakeWatchServiceRunner, lookPath func(string) (string, error)) (string, *bytes.Buffer) {
	t.Helper()
	tmp := t.TempDir()
	var errBuf bytes.Buffer
	if lookPath == nil {
		lookPath = func(name string) (string, error) { return `C:\Windows\System32\` + name + ".exe", nil }
	}
	withWatchServiceEnv(t, &watchServiceEnv{
		homeDir:      tmp,
		pikConfigDir: filepath.Join(tmp, "pik"),
		executable:   func() (string, error) { return `C:\Program Files\pik\pik.exe`, nil },
		lookPath:     lookPath,
		runner:       runner,
		driver:       &schtasksWatchServiceDriver{now: fixedInstallTime},
		errOut:       &errBuf,
	})
	return filepath.Join(tmp, "pik"), &errBuf
}

func decodeUTF16LEWithBOM(t *testing.T, raw []byte) string {
	t.Helper()
	if len(raw) < 2 || raw[0] != 0xFF || raw[1] != 0xFE {
		t.Fatalf("missing UTF-16LE BOM: % x", raw[:min(len(raw), 4)])
	}
	if len(raw)%2 != 0 {
		t.Fatalf("odd UTF-16 byte length %d", len(raw))
	}
	units := make([]uint16, 0, len(raw)/2-1)
	for i := 2; i < len(raw); i += 2 {
		units = append(units, uint16(raw[i])|uint16(raw[i+1])<<8)
	}
	return string(utf16.Decode(units))
}

func TestFormatISO8601Minutes(t *testing.T) {
	for _, tc := range []struct {
		in   time.Duration
		want string
	}{
		{time.Minute, "PT1M"},
		{15 * time.Minute, "PT15M"},
		{time.Hour, "PT1H"},
		{90 * time.Minute, "PT1H30M"},
		{25 * time.Hour, "PT25H"},
		{90 * time.Second, "PT2M"},
		{10 * time.Second, "PT1M"},
	} {
		if got := formatISO8601Minutes(tc.in); got != tc.want {
			t.Errorf("formatISO8601Minutes(%s) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestQuotePowerShellArg(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"", "''"},
		{"plain", "'plain'"},
		{"it's", "'it''s'"},
		{"$env:HOME `whoami` $(calc)", "'$env:HOME `whoami` $(calc)'"},
		{"smart \u2019quote\u2018", "'smart \u2019\u2019quote\u2018\u2018'"},
		{`C:\Users\Ana Š\pik`, `'C:\Users\Ana Š\pik'`},
	} {
		if got := quotePowerShellArg(tc.in); got != tc.want {
			t.Errorf("quotePowerShellArg(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestEncodeUTF16LEWithBOMRoundTrip(t *testing.T) {
	in := "<a>Ćevapčići 🚗</a>\n"
	if got := decodeUTF16LEWithBOM(t, encodeUTF16LEWithBOM(in)); got != in {
		t.Fatalf("round trip = %q, want %q", got, in)
	}
}

func TestRenderWindowsTaskXMLValidAndScheduled(t *testing.T) {
	cfg := watchServiceConfig{
		BinaryPath: `C:\Program Files\pik\pik.exe`,
		ConfigDir:  `C:\Users\a&b\AppData\Roaming\pik`,
		Interval:   90 * time.Minute,
	}
	doc := renderWindowsTaskXML(cfg, `C:\Users\a&b\AppData\Roaming\pik\service\pik-watch.ps1`, fixedInstallTime())

	var parsed struct {
		XMLName xml.Name `xml:"Task"`
		Version string   `xml:"version,attr"`
		URI     string   `xml:"RegistrationInfo>URI"`
		Trigger struct {
			Interval      string `xml:"Repetition>Interval"`
			StartBoundary string `xml:"StartBoundary"`
		} `xml:"Triggers>TimeTrigger"`
		LogonType string `xml:"Principals>Principal>LogonType"`
		RunLevel  string `xml:"Principals>Principal>RunLevel"`
		Settings  struct {
			Multiple string `xml:"MultipleInstancesPolicy"`
			Limit    string `xml:"ExecutionTimeLimit"`
		} `xml:"Settings"`
		Command    string `xml:"Actions>Exec>Command"`
		Arguments  string `xml:"Actions>Exec>Arguments"`
		WorkingDir string `xml:"Actions>Exec>WorkingDirectory"`
	}
	// encoding/xml refuses a UTF-16 declaration on a UTF-8 string, so parse
	// the body with the declaration swapped; the bytes on disk are UTF-16.
	body := strings.Replace(doc, `encoding="UTF-16"`, `encoding="UTF-8"`, 1)
	if err := xml.Unmarshal([]byte(body), &parsed); err != nil {
		t.Fatalf("task XML does not parse: %v\n%s", err, doc)
	}
	if !strings.HasPrefix(doc, `<?xml version="1.0" encoding="UTF-16"?>`) {
		t.Fatalf("task XML must declare UTF-16:\n%s", doc)
	}
	checks := map[string][2]string{
		"version":       {parsed.Version, "1.2"},
		"uri":           {parsed.URI, `\PikWatch`},
		"interval":      {parsed.Trigger.Interval, "PT1H30M"},
		"startBoundary": {parsed.Trigger.StartBoundary, "2026-12-12T09:30:00"},
		"logonType":     {parsed.LogonType, "InteractiveToken"},
		"runLevel":      {parsed.RunLevel, "LeastPrivilege"},
		"multiple":      {parsed.Settings.Multiple, "IgnoreNew"},
		"limit":         {parsed.Settings.Limit, "PT1H"},
		"command":       {parsed.Command, "powershell.exe"},
		"arguments":     {parsed.Arguments, `-NoProfile -NonInteractive -ExecutionPolicy Bypass -WindowStyle Hidden -File "C:\Users\a&b\AppData\Roaming\pik\service\pik-watch.ps1"`},
		"workingDir":    {parsed.WorkingDir, `C:\Users\a&b\AppData\Roaming\pik`},
	}
	for name, c := range checks {
		if c[0] != c[1] {
			t.Errorf("%s = %q, want %q", name, c[0], c[1])
		}
	}
	if strings.Contains(doc, "<UserId>") || strings.Contains(doc, "Password") {
		t.Errorf("task XML must not pin a user or store a password:\n%s", doc)
	}
}

func TestRenderWindowsWatchScriptQuoting(t *testing.T) {
	cfg := watchServiceConfig{
		BinaryPath:    `C:\Program Files\pik\pik.exe`,
		ConfigDir:     `C:\Users\O'Brien\AppData\Roaming\pik`,
		Interval:      15 * time.Minute,
		Webhooks:      []string{"https://ntfy.sh/a?x=$(calc)&y='1'"},
		WebhookFormat: "ntfy",
		Exec:          `echo "$PIK_TITLE"`,
		Profile:       "work",
		LogPath:       `C:\Users\O'Brien\AppData\Roaming\pik\logs\pik-watch.log`,
	}
	script := renderWindowsWatchScript(cfg)
	for _, want := range []string{
		`$env:PIK_CONFIG_DIR = 'C:\Users\O''Brien\AppData\Roaming\pik'`,
		`$log = 'C:\Users\O''Brien\AppData\Roaming\pik\logs\pik-watch.log'`,
		`& 'C:\Program Files\pik\pik.exe' '--profile' 'work' 'watch' 'run' '--all' '--webhook' 'https://ntfy.sh/a?x=$(calc)&y=''1''' '--webhook-format' 'ntfy' '--exec' 'echo "$PIK_TITLE"' 2>&1`,
		"Out-File -FilePath $log -Append -Encoding utf8",
		"exit $LASTEXITCODE",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("script missing %q:\n%s", want, script)
		}
	}
}

func TestWatchServiceSchtasksDryRunMakesNoWrites(t *testing.T) {
	runner := &fakeWatchServiceRunner{}
	cfgDir, _ := newSchtasksTestEnv(t, runner, nil)

	var out bytes.Buffer
	code := Run(context.Background(), []string{
		"pik", "watch", "service", "install", "--interval", "20m", "--dry-run",
	}, &fakeGateway{}, &out)
	if code != 0 {
		t.Fatalf("dry run exited %d: %s", code, out.String())
	}
	if len(runner.calls) != 0 {
		t.Fatalf("dry run must not run commands, got %+v", runner.calls)
	}
	if _, err := os.Stat(cfgDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dry run must not create %s (err=%v)", cfgDir, err)
	}
	for _, want := range []string{
		"# " + filepath.Join(cfgDir, "service", "pik-watch.ps1") + " (mode 0600)",
		"# " + filepath.Join(cfgDir, "service", "pik-watch.xml") + " (mode 0600)",
		"<Interval>PT20M</Interval>",
		"& 'C:\\Program Files\\pik\\pik.exe' 'watch' 'run' '--all'",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("dry run output missing %q:\n%s", want, out.String())
		}
	}
}

func TestWatchServiceSchtasksJSONDryRun(t *testing.T) {
	runner := &fakeWatchServiceRunner{}
	cfgDir, _ := newSchtasksTestEnv(t, runner, nil)

	var out bytes.Buffer
	if code := Run(context.Background(), []string{"pik", "watch", "service", "install", "--dry-run", "--json"}, &fakeGateway{}, &out); code != 0 {
		t.Fatalf("json dry run exited %d: %s", code, out.String())
	}
	want := `schtasks /Create /TN \"PikWatch\" /XML \"` + strings.ReplaceAll(filepath.Join(cfgDir, "service", "pik-watch.xml"), `\`, `\\`) + `\" /F`
	if !strings.Contains(out.String(), want) || !strings.Contains(out.String(), `"platform": "windows (Task Scheduler)"`) {
		t.Fatalf("json dry run missing command %s:\n%s", want, out.String())
	}
}

func TestWatchServiceSchtasksWarnsAboutUnixOnlySinks(t *testing.T) {
	runner := &fakeWatchServiceRunner{}
	_, errBuf := newSchtasksTestEnv(t, runner, func(name string) (string, error) {
		return "", errors.New("not found")
	})

	var out bytes.Buffer
	if code := Run(context.Background(), []string{
		"pik", "watch", "service", "install", "--dry-run", "--desktop", "--exec", "echo hi",
	}, &fakeGateway{}, &out); code != 0 {
		t.Fatalf("dry run exited %d: %s", code, out.String())
	}
	for _, want := range []string{"`notify-send`", "`sh -c`"} {
		if !strings.Contains(errBuf.String(), want) {
			t.Errorf("warnings missing %s:\n%s", want, errBuf.String())
		}
	}

	// Without --dry-run a missing schtasks is an error, before anything is written.
	errBuf.Reset()
	out.Reset()
	if code := Run(context.Background(), []string{"pik", "watch", "service", "install"}, &fakeGateway{}, &out); code == 0 {
		t.Fatalf("install without schtasks should fail:\n%s", out.String())
	}
	if len(runner.calls) != 0 {
		t.Fatalf("no commands should run without schtasks, got %+v", runner.calls)
	}
}

func TestWatchServiceSchtasksLifecycle(t *testing.T) {
	query := strings.Join([]string{
		"",
		"Folder: \\",
		"HostName:                             DESKTOP",
		"TaskName:                             \\PikWatch",
		"Next Run Time:                        12/12/2026 10:00:00 AM",
		"Status:                               Ready",
		"Logon Mode:                           Interactive only",
		"Last Run Time:                        11/30/1999 12:00:00 AM",
		"Last Result:                          267011",
		"Scheduled Task State:                 Enabled",
		"Repeat: Every:                        0 Hour(s), 15 Minute(s)",
		"Status:                               Something else",
		"",
	}, "\r\n")
	runner := &fakeWatchServiceRunner{
		outputs: map[string][]byte{
			"schtasks /Query /TN PikWatch /V /FO LIST": []byte(query),
		},
	}
	cfgDir, _ := newSchtasksTestEnv(t, runner, nil)
	xmlPath := filepath.Join(cfgDir, "service", "pik-watch.xml")
	scriptPath := filepath.Join(cfgDir, "service", "pik-watch.ps1")
	logPath := filepath.Join(cfgDir, "logs", "pik-watch.log")

	// 1. Install writes both files and registers the task.
	var out bytes.Buffer
	if code := Run(context.Background(), []string{"pik", "watch", "service", "install", "--interval", "15m"}, &fakeGateway{}, &out); code != 0 {
		t.Fatalf("install exited %d: %s", code, out.String())
	}
	if len(runner.calls) != 1 || runner.key(runner.calls[0].Name, runner.calls[0].Args) != "schtasks /Create /TN PikWatch /XML "+xmlPath+" /F" {
		t.Fatalf("unexpected install calls: %+v", runner.calls)
	}
	for _, p := range []string{xmlPath, scriptPath} {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatalf("expected %s: %v", p, err)
		}
		if got := info.Mode().Perm(); got != 0o600 {
			t.Fatalf("%s mode = %#o, want 0600", p, got)
		}
	}
	if info, err := os.Stat(filepath.Dir(logPath)); err != nil || !info.IsDir() {
		t.Fatalf("expected log directory: %v", err)
	}
	rawXML, _ := os.ReadFile(xmlPath)
	if xmlText := decodeUTF16LEWithBOM(t, rawXML); !strings.Contains(xmlText, "<Interval>PT15M</Interval>") {
		t.Fatalf("decoded XML missing interval:\n%s", xmlText)
	}
	rawScript, _ := os.ReadFile(scriptPath)
	if !bytes.HasPrefix(rawScript, []byte{0xEF, 0xBB, 0xBF}) {
		t.Fatalf("script must start with a UTF-8 BOM: % x", rawScript[:3])
	}
	if !strings.Contains(out.String(), "Installed background watch service (windows (Task Scheduler), interval 15m)") {
		t.Fatalf("unexpected install output:\n%s", out.String())
	}

	// 2. Status parses the English verbose listing; first label wins.
	runner.calls = nil
	out.Reset()
	if code := Run(context.Background(), []string{"pik", "watch", "service", "status"}, &fakeGateway{}, &out); code != 0 {
		t.Fatalf("status exited %d: %s", code, out.String())
	}
	for _, want := range []string{
		"Platform:  windows (Task Scheduler)",
		"Installed: yes",
		"Enabled:   yes",
		"State:     ready",
		"Next run:  12/12/2026 10:00:00 AM",
		"Last exit: not run yet",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("status missing %q:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "Last run:") {
		t.Errorf("the 1999 placeholder must not show as a last run:\n%s", out.String())
	}

	// 3. Logs: tail without follow strips the PowerShell BOM.
	if err := os.WriteFile(logPath, []byte("\ufeffone\r\ntwo\r\nthree\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if code := Run(context.Background(), []string{"pik", "watch", "service", "logs", "-n", "3"}, &fakeGateway{}, &out); code != 0 {
		t.Fatalf("logs exited %d: %s", code, out.String())
	}
	if out.String() != "one\ntwo\nthree\n" {
		t.Fatalf("logs = %q", out.String())
	}

	// 4. Logs --follow streams through PowerShell Get-Content -Wait.
	runner.calls = nil
	out.Reset()
	if code := Run(context.Background(), []string{"pik", "watch", "service", "logs", "--follow", "-n", "5"}, &fakeGateway{}, &out); code != 0 {
		t.Fatalf("logs --follow exited %d: %s", code, out.String())
	}
	if len(runner.calls) != 1 || !runner.calls[0].Stream || runner.calls[0].Name != "powershell" {
		t.Fatalf("unexpected follow calls: %+v", runner.calls)
	}
	wantScript := "Get-Content -LiteralPath " + quotePowerShellArg(logPath) + " -Tail 5 -Wait -Encoding UTF8"
	if args := runner.calls[0].Args; args[len(args)-1] != wantScript {
		t.Fatalf("follow script = %q, want %q", args[len(args)-1], wantScript)
	}

	// 5. Remove deletes the task and both files.
	runner.calls = nil
	out.Reset()
	if code := Run(context.Background(), []string{"pik", "watch", "service", "remove"}, &fakeGateway{}, &out); code != 0 {
		t.Fatalf("remove exited %d: %s", code, out.String())
	}
	if len(runner.calls) != 1 || runner.key(runner.calls[0].Name, runner.calls[0].Args) != "schtasks /Delete /TN PikWatch /F" {
		t.Fatalf("unexpected remove calls: %+v", runner.calls)
	}
	for _, p := range []string{xmlPath, scriptPath} {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected %s removed", p)
		}
	}
}

func TestWatchServiceSchtasksStatusAndRemoveWhenAbsent(t *testing.T) {
	runner := &fakeWatchServiceRunner{
		errs: map[string]error{
			"schtasks /Query /TN PikWatch /V /FO LIST": errors.New("exit status 1"),
			"schtasks /Delete /TN PikWatch /F":         errors.New("exit status 1"),
		},
	}
	cfgDir, errBuf := newSchtasksTestEnv(t, runner, nil)

	var out bytes.Buffer
	if code := Run(context.Background(), []string{"pik", "watch", "service", "status", "--json"}, &fakeGateway{}, &out); code != 0 {
		t.Fatalf("status exited %d: %s", code, out.String())
	}
	if !strings.Contains(out.String(), `"installed": false`) || !strings.Contains(out.String(), `"state": "not installed"`) {
		t.Fatalf("unexpected absent status:\n%s", out.String())
	}

	out.Reset()
	if code := Run(context.Background(), []string{"pik", "watch", "service", "remove"}, &fakeGateway{}, &out); code != 0 {
		t.Fatalf("remove exited %d: %s", code, out.String())
	}
	if !strings.Contains(out.String(), "is not installed") {
		t.Fatalf("unexpected absent remove output:\n%s", out.String())
	}

	// Leftover files with no registered task: status says so, remove cleans
	// the files and warns that the task could not be deleted.
	xmlPath := filepath.Join(cfgDir, "service", "pik-watch.xml")
	if err := writePrivateBytes(xmlPath, encodeUTF16LEWithBOM("<Task/>")); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if code := Run(context.Background(), []string{"pik", "watch", "service", "status"}, &fakeGateway{}, &out); code != 0 {
		t.Fatalf("status exited %d: %s", code, out.String())
	}
	if !strings.Contains(out.String(), "files present, task not registered") {
		t.Fatalf("expected leftover-files state:\n%s", out.String())
	}
	out.Reset()
	if code := Run(context.Background(), []string{"pik", "watch", "service", "remove"}, &fakeGateway{}, &out); code != 0 {
		t.Fatalf("remove exited %d: %s", code, out.String())
	}
	if !strings.Contains(out.String(), "removed "+xmlPath) || !strings.Contains(errBuf.String(), "schtasks /Delete failed") {
		t.Fatalf("expected file removal and warning:\nout=%s\nerr=%s", out.String(), errBuf.String())
	}
}

func TestApplySchtasksQueryDisabledAndLocalized(t *testing.T) {
	var st watchServiceStatus
	applySchtasksQuery(&st, "Status: Disabled\nScheduled Task State: Disabled\nLast Result: 1\n")
	if st.Enabled || st.Active || st.State != "disabled" || st.LastExit != "1" {
		t.Fatalf("disabled task parsed as %+v", st)
	}

	// German labels: nothing matches, so the state degrades to unknown.
	st = watchServiceStatus{}
	applySchtasksQuery(&st, "Status:\nZustand der geplanten Aufgabe: Aktiviert\n")
	if !st.Installed || st.State != "unknown" {
		t.Fatalf("localized output parsed as %+v", st)
	}
}
