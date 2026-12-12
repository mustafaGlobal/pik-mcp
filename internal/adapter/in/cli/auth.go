package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/charmbracelet/x/term"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
	"github.com/mustafaGlobal/pik-mcp/internal/core/service"
)

// Injectable terminal hooks so CLI auth tests do not require a real PTY.
var (
	authStdin   io.Reader = os.Stdin
	authStderr  io.Writer = os.Stderr
	isTermFn              = func() bool { return term.IsTerminal(os.Stdin.Fd()) }
	readPassFn            = func() ([]byte, error) { return term.ReadPassword(os.Stdin.Fd()) }
)

// LoginCmd authenticates interactively with PIK and saves the bearer token
// to auth.json (0600). Passwords and tokens are never accepted as CLI flag
// values, so they cannot end up in shell history or process listings.
type LoginCmd struct {
	HTTPFlags  `embed:""`
	Username   string `name:"username" short:"u" help:"PIK username or email (prompted if omitted)."`
	DeviceName string `name:"device-name" default:"pik-mcp" help:"Device name recorded with PIK."`
	Token      bool   `name:"token" help:"Sign in with an existing PIK bearer token instead of a password (for accounts created with Google or Facebook). The token is read from a hidden prompt, or from stdin when piped, and checked against GET /me before it is saved."`
	JSON       bool   `name:"json" help:"Emit JSON output."`
}

// tokenLoginHelp explains where to find a PIK token. It is printed before
// the hidden prompt and with token errors, and never contains a token.
const tokenLoginHelp = `To find your PIK token:
  1. Sign in to olx.ba in your browser (Google or Facebook sign-in works).
  2. Open the developer tools (F12), then the Network tab, and reload the page.
  3. Click any request to api.olx.ba and copy the value of its
     "Authorization: Bearer ..." request header.
Paste it with or without the "Bearer " prefix. The token stops working when
you sign out on olx.ba, so sign in again and copy a fresh one if it is rejected.`

// maxTokenInputBytes bounds how much piped stdin is read for --token.
const maxTokenInputBytes = 16 * 1024

func (c *LoginCmd) Run(ctx context.Context, gateway port.PikGateway, out io.Writer) error {
	port.Configure(gateway, c.HTTPFlags.options())
	if c.Token {
		return c.runTokenLogin(ctx, gateway, out)
	}
	ag, ok := port.AsAuthGateway(gateway)
	if !ok {
		return fmt.Errorf("gateway does not support authentication")
	}
	if !isTermFn() {
		return errors.New("pik login requires an interactive terminal (TTY); for non-interactive use, pipe a token into `pik login --token`, or set PIK_TOKEN or PIK_USERNAME + PIK_PASSWORD")
	}

	username := strings.TrimSpace(c.Username)
	if username == "" {
		fmt.Fprint(authStderr, "PIK username or email: ")
		reader := bufio.NewReader(authStdin)
		line, err := reader.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return fmt.Errorf("reading username: %w", err)
		}
		username = strings.TrimSpace(line)
	}
	if username == "" {
		return errors.New("username is required")
	}

	fmt.Fprint(authStderr, "Password: ")
	passBytes, err := readPassFn()
	fmt.Fprintln(authStderr)
	if err != nil {
		return fmt.Errorf("reading password: %w", err)
	}
	password := string(passBytes)
	if password == "" {
		return errors.New("password is required")
	}

	status, err := ag.Login(ctx, username, password, c.DeviceName)
	if err != nil {
		return err
	}

	return writeLoginResult(out, status, c.JSON)
}

// runTokenLogin implements `pik login --token`: it reads the token without
// echoing it, rejects values that cannot be a token before any HTTP call,
// verifies it against GET /me, and saves it to the active profile.
func (c *LoginCmd) runTokenLogin(ctx context.Context, gateway port.PikGateway, out io.Writer) error {
	if strings.TrimSpace(c.Username) != "" {
		return errors.New("--token and --username cannot be used together: a token already identifies the account")
	}
	tg, ok := port.AsTokenLoginGateway(gateway)
	if !ok {
		return fmt.Errorf("gateway does not support token sign-in")
	}

	var raw string
	if isTermFn() {
		fmt.Fprintln(authStderr, tokenLoginHelp)
		fmt.Fprintln(authStderr)
		fmt.Fprint(authStderr, "PIK token (input hidden): ")
		tokBytes, err := readPassFn()
		fmt.Fprintln(authStderr)
		if err != nil {
			return fmt.Errorf("reading token: %w", err)
		}
		raw = string(tokBytes)
	} else {
		data, err := io.ReadAll(io.LimitReader(authStdin, maxTokenInputBytes+1))
		if err != nil {
			return fmt.Errorf("reading token from stdin: %w", err)
		}
		if len(data) > maxTokenInputBytes {
			return fmt.Errorf("token input on stdin is larger than %d bytes; pipe only the token", maxTokenInputBytes)
		}
		raw = strings.TrimSpace(string(data))
		if strings.ContainsAny(raw, "\r\n") {
			return errors.New("token input on stdin has more than one line; pipe only the token")
		}
	}

	tok, err := service.NormalizePikToken(raw)
	if err != nil {
		if te := service.ExplainTokenError(err, ""); te != nil && te.Problem == service.TokenProblemMissing {
			return fmt.Errorf("%s\n\n%s", te.Message, tokenLoginHelp)
		}
		return err
	}

	status, err := tg.LoginWithToken(ctx, tok)
	if err != nil {
		te := service.ExplainTokenError(err, tok)
		if te.Problem == service.TokenProblemRejected {
			return fmt.Errorf("%w\n\n%s", te, tokenLoginHelp)
		}
		return te
	}
	return writeLoginResult(out, status, c.JSON)
}

func writeLoginResult(out io.Writer, status domain.AuthStatus, asJSON bool) error {
	if asJSON {
		return writeJSONLine(out, status)
	}
	who := status.Username
	if who == "" && status.Profile != nil && status.Profile.ID > 0 {
		who = fmt.Sprintf("account ID %d", status.Profile.ID)
	}
	if who == "" {
		who = "(unknown user)"
	}
	if status.ActiveProfile != "" && status.ActiveProfile != "default" {
		fmt.Fprintf(out, "Logged in as %s (profile: %s)\n", who, status.ActiveProfile)
	} else {
		fmt.Fprintf(out, "Logged in as %s\n", who)
	}
	if status.ConfigPath != "" {
		fmt.Fprintf(out, "Token saved to %s (mode 0600)\n", status.ConfigPath)
	}
	return nil
}

// LogoutCmd removes saved credentials from auth.json and memory.
type LogoutCmd struct {
	JSON bool `name:"json" help:"Emit JSON output."`
}

func (c *LogoutCmd) Run(ctx context.Context, gateway port.PikGateway, out io.Writer) error {
	ag, ok := port.AsAuthGateway(gateway)
	if !ok {
		return fmt.Errorf("gateway does not support authentication")
	}
	var activeProfile string
	if st, err := ag.AuthStatus(ctx, false); err == nil {
		activeProfile = st.ActiveProfile
	}
	if err := ag.Logout(ctx); err != nil {
		return err
	}
	if c.JSON {
		payload := map[string]any{
			"logged_out": true,
			"note":       "Local token cleared. Revoke server-side sessions in PIK account settings if needed.",
		}
		if activeProfile != "" {
			payload["profile"] = activeProfile
		}
		return writeJSONLine(out, payload)
	}
	if activeProfile != "" && activeProfile != "default" {
		fmt.Fprintf(out, "Logged out (profile %q cleared).\n", activeProfile)
	} else {
		fmt.Fprintln(out, "Logged out (local auth.json cleared).")
	}
	fmt.Fprintln(out, "Note: PIK server-side token revocation must be done in your PIK account settings.")
	return nil
}

// AuthCmd groups authentication inspection subcommands.
type AuthCmd struct {
	Status   AuthStatusCmd   `cmd:"" help:"Show active credential source and verify live against GET /me."`
	Profiles AuthProfilesCmd `cmd:"" aliases:"list" help:"List configured authentication profiles."`
}

// AuthProfilesCmd lists saved authentication profiles and highlights the active one.
type AuthProfilesCmd struct {
	JSON bool `name:"json" help:"Emit JSON output."`
}

func (c *AuthProfilesCmd) Run(_ context.Context, gateway port.PikGateway, out io.Writer) error {
	pg, ok := port.AsProfileGateway(gateway)
	if !ok {
		return fmt.Errorf("gateway does not support listing profiles")
	}
	profiles, err := pg.ListProfiles()
	if err != nil {
		return err
	}
	if c.JSON {
		if profiles == nil {
			profiles = []domain.AuthProfileInfo{}
		}
		return writeJSONLine(out, map[string]any{
			"profiles": profiles,
		})
	}
	if len(profiles) == 0 {
		fmt.Fprintln(out, "No saved authentication profiles.")
		fmt.Fprintln(out, "Run `pik login` or `pik login --profile <name>` to sign in.")
		return nil
	}
	for _, p := range profiles {
		marker := " "
		if p.Active {
			marker = "*"
		}
		user := p.Username
		if user == "" {
			user = "(unknown)"
		}
		saved := ""
		if p.SavedAt != nil && !p.SavedAt.IsZero() {
			saved = "  saved=" + p.SavedAt.UTC().Format(time.RFC3339)
		}
		fmt.Fprintf(out, "%s %-16s @%-20s%s  %s\n", marker, p.Name, user, saved, p.ConfigPath)
	}
	return nil
}

// AuthStatusCmd prints the active credential source, config path, saved
// timestamp, and live verification against GET /me.
type AuthStatusCmd struct {
	HTTPFlags `embed:""`
	NoVerify  bool `name:"no-verify" help:"Inspect local credentials without calling GET /me."`
	JSON      bool `name:"json" help:"Emit JSON output."`
}

func (c *AuthStatusCmd) Run(ctx context.Context, gateway port.PikGateway, out io.Writer) error {
	port.Configure(gateway, c.HTTPFlags.options())
	ag, ok := port.AsAuthGateway(gateway)
	if !ok {
		return fmt.Errorf("gateway does not support authentication")
	}

	status, verifyErr := ag.AuthStatus(ctx, !c.NoVerify)
	if c.JSON {
		if err := writeJSONLine(out, status); err != nil {
			return err
		}
		return verifyErr
	}

	if status.Source == domain.AuthSourceNone {
		if status.ActiveProfile != "" {
			fmt.Fprintf(out, "Not logged in (profile: %s, source: none)\n", status.ActiveProfile)
		} else {
			fmt.Fprintln(out, "Not logged in (source: none)")
		}
		if status.ConfigPath != "" {
			fmt.Fprintf(out, "Config path: %s\n", status.ConfigPath)
		}
		fmt.Fprintln(out, "Run `pik login` or set PIK_TOKEN / PIK_USERNAME + PIK_PASSWORD.")
		return nil
	}

	stateLabel := "authenticated"
	if !status.Authenticated {
		stateLabel = "unverified / rejected"
	}
	fmt.Fprintf(out, "Status:      %s\n", stateLabel)
	if status.ActiveProfile != "" {
		fmt.Fprintf(out, "Profile:     %s\n", status.ActiveProfile)
	}
	fmt.Fprintf(out, "Source:      %s\n", status.Source)
	if status.Username != "" {
		fmt.Fprintf(out, "Username:    %s\n", status.Username)
	}
	if status.ConfigPath != "" {
		fmt.Fprintf(out, "Config path: %s\n", status.ConfigPath)
	}
	if status.SavedAt != nil {
		fmt.Fprintf(out, "Saved at:    %s\n", status.SavedAt.UTC().Format(time.RFC3339))
	}
	if status.Profile != nil {
		p := status.Profile
		if p.Type != "" {
			fmt.Fprintf(out, "Account:     %s (ID %d)\n", p.Type, p.ID)
		}
		if p.Email != "" {
			fmt.Fprintf(out, "Email:       %s\n", p.Email)
		}
		if p.Credit != nil {
			fmt.Fprintf(out, "PIK Credit:  %.2f KM\n", *p.Credit)
		}
		var flags []string
		if p.Verified != nil && *p.Verified {
			flags = append(flags, "verified")
		}
		if p.PhoneVerified != nil && *p.PhoneVerified {
			flags = append(flags, "phone")
		}
		if p.EmailVerified != nil && *p.EmailVerified {
			flags = append(flags, "email")
		}
		if len(flags) > 0 {
			fmt.Fprintf(out, "Verified:    %s\n", strings.Join(flags, ", "))
		}
	}
	if verifyErr != nil {
		return verifyErr
	}
	return nil
}

func writeJSONLine(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}
