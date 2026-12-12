package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	scopeRead  = "read"
	scopeWrite = "write"
)

// AuditEntry is one JSONL line written to audit.jsonl for every write,
// destructive, or paid MCP tool invocation.
type AuditEntry struct {
	Timestamp   string   `json:"timestamp"`
	Tool        string   `json:"tool"`
	ListingID   int      `json:"listing_id,omitempty"`
	UserID      string   `json:"user_id,omitempty"`
	ClientID    string   `json:"client_id,omitempty"`
	Outcome     string   `json:"outcome"`
	DryRunTotal *float64 `json:"dry_run_total,omitempty"`
	Target      string   `json:"target,omitempty"` // non-listing target, e.g. a notification UUID
	Count       *int     `json:"count,omitempty"`  // items affected, when the API reports it
	Error       string   `json:"error,omitempty"`
}

var auditMu sync.Mutex

// AuditLogPath returns the path to audit.jsonl, honoring PIK_CONFIG_DIR and
// PIK_MCP_CONFIG_DIR before falling back to <UserConfigDir>/pik/audit.jsonl.
func AuditLogPath() (string, error) {
	if dir := strings.TrimSpace(os.Getenv("PIK_CONFIG_DIR")); dir != "" {
		return filepath.Join(dir, "audit.jsonl"), nil
	}
	if dir := strings.TrimSpace(os.Getenv("PIK_MCP_CONFIG_DIR")); dir != "" {
		return filepath.Join(dir, "audit.jsonl"), nil
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("resolve audit config directory: %w", err)
	}
	return filepath.Join(base, "pik", "audit.jsonl"), nil
}

func appendAuditEntry(entry AuditEntry) error {
	path, err := AuditLogPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create audit directory: %w", err)
	}
	line, err := json.Marshal(entry)
	if err != nil {
		return fmt.Errorf("encode audit entry: %w", err)
	}
	line = append(line, '\n')

	auditMu.Lock()
	defer auditMu.Unlock()

	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("open audit log %s: %w", path, err)
	}
	_, writeErr := f.Write(line)
	closeErr := f.Close()
	if chmodErr := os.Chmod(path, 0o600); chmodErr != nil && writeErr == nil {
		writeErr = chmodErr
	}
	if writeErr != nil {
		return fmt.Errorf("write audit log %s: %w", path, writeErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close audit log %s: %w", path, closeErr)
	}
	return nil
}

func recordAudit(entry AuditEntry) {
	if entry.Timestamp == "" {
		entry.Timestamp = time.Now().UTC().Format(time.RFC3339Nano)
	}
	if err := appendAuditEntry(entry); err != nil {
		// Never write diagnostics to stdout (stdio MCP owns stdout).
		fmt.Fprintf(os.Stderr, "mcp: audit log warning: %v\n", err)
	}
}

func tokenInfoFromExtra(ctx context.Context, extra *mcpsdk.RequestExtra) *auth.TokenInfo {
	if extra != nil && extra.TokenInfo != nil {
		return extra.TokenInfo
	}
	if ctx != nil {
		return auth.TokenInfoFromContext(ctx)
	}
	return nil
}

func tokenInfoFromRequest(ctx context.Context, req *mcpsdk.CallToolRequest) *auth.TokenInfo {
	var extra *mcpsdk.RequestExtra
	if req != nil {
		extra = req.Extra
	}
	return tokenInfoFromExtra(ctx, extra)
}

func hasOAuthScope(ti *auth.TokenInfo, want string) bool {
	if ti == nil {
		return false
	}
	for _, s := range ti.Scopes {
		if strings.EqualFold(strings.TrimSpace(s), want) {
			return true
		}
	}
	return false
}

func checkWriteScope(ctx context.Context, req *mcpsdk.CallToolRequest, toolName string) error {
	ti := tokenInfoFromRequest(ctx, req)
	if ti == nil {
		// Stdio or static --token transport (no OAuth TokenInfo attached).
		return nil
	}
	if hasOAuthScope(ti, scopeWrite) {
		return nil
	}
	granted := strings.Join(ti.Scopes, " ")
	if granted == "" {
		granted = "none"
	}
	return fmt.Errorf("insufficient OAuth scope: tool %q requires %q scope (token granted: %s)", toolName, scopeWrite, granted)
}

func userIDFromRequest(ctx context.Context, req *mcpsdk.CallToolRequest) string {
	if ti := tokenInfoFromRequest(ctx, req); ti != nil && strings.TrimSpace(ti.UserID) != "" {
		return strings.TrimSpace(ti.UserID)
	}
	return ""
}

func clientIDFromRequest(ctx context.Context, req *mcpsdk.CallToolRequest) string {
	if ti := tokenInfoFromRequest(ctx, req); ti != nil && ti.Extra != nil {
		if id, ok := ti.Extra["client_id"].(string); ok && strings.TrimSpace(id) != "" {
			return strings.TrimSpace(id)
		}
	}
	if req != nil && req.Session != nil {
		if ci := req.ClientInfo(); ci != nil && strings.TrimSpace(ci.Name) != "" {
			return strings.TrimSpace(ci.Name)
		}
	}
	return ""
}
