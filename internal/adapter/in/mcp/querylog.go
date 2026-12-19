package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
)

const (
	maxLoggedArgsBytes  = 4096
	maxReturnedIDsLog   = 10
	maxNormalizedKWsLog = 20
)

// QueryLogEntry is one JSONL line recording an MCP tool call (search, lookup,
// analytics, watch, or account action) with user identity, arguments, result
// summary, and timing.
type QueryLogEntry struct {
	Timestamp    string          `json:"timestamp"`
	UserID       string          `json:"user_id,omitempty"`
	Username     string          `json:"username,omitempty"`
	Email        string          `json:"email,omitempty"`
	ClientID     string          `json:"client_id,omitempty"`
	ClientName   string          `json:"client_name,omitempty"`
	Source       string          `json:"source,omitempty"`
	Tool         string          `json:"tool"`
	Keywords     []string        `json:"keywords,omitempty"`
	Arguments    json.RawMessage `json:"arguments,omitempty"`
	ResultCount  *int            `json:"result_count,omitempty"`
	TotalMatches *int            `json:"total_matches,omitempty"`
	ReturnedIDs  []int64         `json:"returned_ids,omitempty"`
	ResultBytes  int             `json:"result_bytes,omitempty"`
	DurationMS   int64           `json:"duration_ms"`
	Outcome      string          `json:"outcome"`
	Error        string          `json:"error,omitempty"`
}

var queryLogMu sync.Mutex

// QueryLogPath returns the central queries.jsonl path, honoring PIK_CONFIG_DIR
// and PIK_MCP_CONFIG_DIR before falling back to <UserConfigDir>/pik/queries.jsonl.
func QueryLogPath() (string, error) {
	dir, err := mcpConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "queries.jsonl"), nil
}

// sanitizeQueryLogFolder normalizes an email (or fallback username/userID) into
// a safe single path segment for <config-dir>/query-logs/<folder>/queries.jsonl.
func sanitizeQueryLogFolder(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		ch := s[i]
		ok := (ch >= 'a' && ch <= 'z') ||
			(ch >= '0' && ch <= '9') ||
			ch == '@' || ch == '.' || ch == '_' || ch == '-' || ch == '+'
		if ok {
			b.WriteByte(ch)
		} else {
			b.WriteByte('_')
		}
	}
	out := strings.Trim(b.String(), ".")
	if out == "" || strings.Contains(out, "..") {
		return ""
	}
	if len(out) > 128 {
		out = out[:128]
	}
	return out
}

// UserQueryLogPath returns the per-user queries.jsonl path organized by email
// folder under <config-dir>/query-logs/<email-or-user>/queries.jsonl.
func UserQueryLogPath(email, username, userID string) (string, error) {
	folder := sanitizeQueryLogFolder(email)
	if folder == "" {
		folder = sanitizeQueryLogFolder(username)
	}
	if folder == "" {
		folder = sanitizeQueryLogFolder(userID)
	}
	if folder == "" {
		return "", fmt.Errorf("empty user identifier for query log")
	}
	dir, err := mcpConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "query-logs", folder, "queries.jsonl"), nil
}

func rotateQueryLogIfNeeded(path string, now time.Time) error {
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("stat query log %s: %w", path, err)
	}
	fileMonth := info.ModTime().UTC().Format("2006-01")
	curMonth := now.UTC().Format("2006-01")
	if fileMonth >= curMonth || info.Size() == 0 {
		return nil
	}
	dir := filepath.Dir(path)
	ext := filepath.Ext(path)
	base := strings.TrimSuffix(filepath.Base(path), ext)
	archive := filepath.Join(dir, fmt.Sprintf("%s-%s%s", base, fileMonth, ext))
	// Avoid clobbering an existing archive for the same month.
	if _, err := os.Stat(archive); err == nil {
		for i := 1; i < 100; i++ {
			cand := filepath.Join(dir, fmt.Sprintf("%s-%s.%d%s", base, fileMonth, i, ext))
			if _, cerr := os.Stat(cand); os.IsNotExist(cerr) {
				archive = cand
				break
			}
		}
	}
	if err := os.Rename(path, archive); err != nil {
		return fmt.Errorf("rotate query log %s -> %s: %w", path, archive, err)
	}
	return nil
}

func appendQueryLogLine(path string, line []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create query log directory: %w", err)
	}
	if err := rotateQueryLogIfNeeded(path, time.Now()); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("open query log %s: %w", path, err)
	}
	_, writeErr := f.Write(line)
	closeErr := f.Close()
	if chmodErr := os.Chmod(path, 0o600); chmodErr != nil && writeErr == nil {
		writeErr = chmodErr
	}
	if writeErr != nil {
		return fmt.Errorf("write query log %s: %w", path, writeErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close query log %s: %w", path, closeErr)
	}
	return nil
}

func recordQueryLog(entry QueryLogEntry) {
	if entry.Timestamp == "" {
		entry.Timestamp = time.Now().UTC().Format(time.RFC3339Nano)
	}
	line, err := json.Marshal(entry)
	if err != nil {
		fmt.Fprintf(os.Stderr, "mcp: query log encode warning: %v\n", err)
		return
	}
	line = append(line, '\n')

	queryLogMu.Lock()
	defer queryLogMu.Unlock()

	if path, err := QueryLogPath(); err != nil {
		fmt.Fprintf(os.Stderr, "mcp: query log warning: %v\n", err)
	} else if err := appendQueryLogLine(path, line); err != nil {
		fmt.Fprintf(os.Stderr, "mcp: query log warning: %v\n", err)
	}

	if entry.Email != "" || entry.Username != "" || (entry.UserID != "" && entry.UserID != ownerUserID) {
		if userPath, err := UserQueryLogPath(entry.Email, entry.Username, entry.UserID); err == nil {
			if err := appendQueryLogLine(userPath, line); err != nil {
				fmt.Fprintf(os.Stderr, "mcp: user query log warning: %v\n", err)
			}
		}
	}
}

func compactArgsJSON(raw json.RawMessage) json.RawMessage {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) || bytes.Equal(trimmed, []byte("{}")) {
		return nil
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, trimmed); err != nil {
		return nil
	}
	b := buf.Bytes()
	if len(b) == 0 || bytes.Equal(b, []byte("{}")) {
		return nil
	}
	if len(b) > maxLoggedArgsBytes {
		wrapped, _ := json.Marshal(map[string]any{
			"_truncated": true,
			"_bytes":     len(b),
		})
		return wrapped
	}
	out := make([]byte, len(b))
	copy(out, b)
	return out
}

func extractToolErrorText(res *mcpsdk.CallToolResult) string {
	if res == nil || !res.IsError {
		return ""
	}
	for _, c := range res.Content {
		if tc, ok := c.(*mcpsdk.TextContent); ok && strings.TrimSpace(tc.Text) != "" {
			txt := strings.TrimSpace(tc.Text)
			if len(txt) > 300 {
				txt = txt[:300] + "…"
			}
			return txt
		}
	}
	return "tool error"
}

func clientNameFromRequest(ctx context.Context, req *mcpsdk.CallToolRequest) string {
	if ti := tokenInfoFromRequest(ctx, req); ti != nil && ti.Extra != nil {
		if name, ok := ti.Extra["client_name"].(string); ok && strings.TrimSpace(name) != "" {
			return strings.TrimSpace(name)
		}
	}
	if req != nil && req.Session != nil {
		if ci := req.ClientInfo(); ci != nil && strings.TrimSpace(ci.Name) != "" {
			return strings.TrimSpace(ci.Name)
		}
	}
	return ""
}

func querySourceForTool(tool string) string {
	switch tool {
	case "watch_run":
		return "watch"
	default:
		return "interactive"
	}
}

func extractNormalizedKeywords(raw json.RawMessage) []string {
	if len(raw) == 0 {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil
	}
	seen := make(map[string]struct{})
	var out []string
	add := func(s string) {
		for _, part := range strings.Split(s, "|") {
			norm := strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(part))), " ")
			if norm == "" {
				continue
			}
			if _, ok := seen[norm]; ok {
				continue
			}
			seen[norm] = struct{}{}
			if len(out) < maxNormalizedKWsLog {
				out = append(out, norm)
			}
		}
	}
	for _, key := range []string{"keyword", "query", "q"} {
		if v, ok := m[key].(string); ok && strings.TrimSpace(v) != "" {
			add(v)
		}
	}
	if arr, ok := m["or_keywords"].([]any); ok {
		for _, el := range arr {
			if s, ok := el.(string); ok {
				add(s)
			}
		}
	}
	return out
}

type queryResultSummary struct {
	resultCount  *int
	totalMatches *int
	returnedIDs  []int64
	resultBytes  int
}

func toIntPtr(v any) *int {
	switch n := v.(type) {
	case float64:
		i := int(n)
		return &i
	case int:
		i := n
		return &i
	case int64:
		i := int(n)
		return &i
	case json.Number:
		if i64, err := n.Int64(); err == nil {
			i := int(i64)
			return &i
		}
	}
	return nil
}

func toInt64(v any) (int64, bool) {
	switch n := v.(type) {
	case float64:
		if n > 0 {
			return int64(n), true
		}
	case int:
		if n > 0 {
			return int64(n), true
		}
	case int64:
		if n > 0 {
			return n, true
		}
	case json.Number:
		if i, err := n.Int64(); err == nil && i > 0 {
			return i, true
		}
	}
	return 0, false
}

func extractResultSummary(res *mcpsdk.CallToolResult) queryResultSummary {
	var sum queryResultSummary
	if res == nil || res.IsError {
		return sum
	}
	var payload string
	for _, c := range res.Content {
		if tc, ok := c.(*mcpsdk.TextContent); ok {
			sum.resultBytes += len(tc.Text)
			if payload == "" && strings.TrimSpace(tc.Text) != "" {
				payload = strings.TrimSpace(tc.Text)
			}
		}
	}
	if payload == "" || (payload[0] != '{' && payload[0] != '[') {
		return sum
	}
	var parsed any
	if err := json.Unmarshal([]byte(payload), &parsed); err != nil {
		return sum
	}
	extractIDs := func(items []any) {
		for _, it := range items {
			if len(sum.returnedIDs) >= maxReturnedIDsLog {
				break
			}
			obj, ok := it.(map[string]any)
			if !ok {
				continue
			}
			if id, ok := toInt64(obj["id"]); ok {
				sum.returnedIDs = append(sum.returnedIDs, id)
			}
		}
	}
	switch v := parsed.(type) {
	case []any:
		n := len(v)
		sum.resultCount = &n
		extractIDs(v)
	case map[string]any:
		for _, key := range []string{"listings", "items", "deals", "results", "shops", "watches", "data"} {
			if arr, ok := v[key].([]any); ok {
				n := len(arr)
				sum.resultCount = &n
				extractIDs(arr)
				break
			}
		}
		if sum.totalMatches == nil {
			for _, key := range []string{"total_matches", "total"} {
				if p := toIntPtr(v[key]); p != nil {
					sum.totalMatches = p
					break
				}
			}
		}
		if sum.totalMatches == nil {
			if meta, ok := v["meta"].(map[string]any); ok {
				if p := toIntPtr(meta["total"]); p != nil {
					sum.totalMatches = p
				}
			}
		}
		if sum.resultCount == nil && sum.totalMatches == nil {
			if id, ok := toInt64(v["id"]); ok {
				sum.returnedIDs = append(sum.returnedIDs, id)
			}
		}
	}
	return sum
}

func queryLogMiddleware() mcpsdk.Middleware {
	return func(next mcpsdk.MethodHandler) mcpsdk.MethodHandler {
		return func(ctx context.Context, method string, req mcpsdk.Request) (mcpsdk.Result, error) {
			if method != "tools/call" {
				return next(ctx, method, req)
			}
			callReq, ok := req.(*mcpsdk.CallToolRequest)
			if !ok || callReq == nil || callReq.Params == nil {
				return next(ctx, method, req)
			}

			start := time.Now()
			res, err := next(ctx, method, req)
			durMS := time.Since(start).Milliseconds()

			userID := userIDFromRequest(ctx, callReq)
			username := ""
			email := ""
			if reqAuth, ok := port.RequestAuthFromContext(ctx); ok {
				if userID == "" {
					userID = strings.TrimSpace(reqAuth.UserID)
				}
				username = strings.TrimSpace(reqAuth.Username)
				email = strings.TrimSpace(reqAuth.Email)
			}
			clientID := clientIDFromRequest(ctx, callReq)
			clientName := clientNameFromRequest(ctx, callReq)

			outcome := "ok"
			errMsg := ""
			var sum queryResultSummary
			if err != nil {
				outcome = "error"
				errMsg = err.Error()
			} else if callRes, ok := res.(*mcpsdk.CallToolResult); ok && callRes != nil {
				if callRes.IsError {
					outcome = "error"
					errMsg = extractToolErrorText(callRes)
				} else {
					sum = extractResultSummary(callRes)
				}
			}

			args := compactArgsJSON(callReq.Params.Arguments)
			entry := QueryLogEntry{
				Timestamp:    start.UTC().Format(time.RFC3339Nano),
				UserID:       userID,
				Username:     username,
				Email:        email,
				ClientID:     clientID,
				ClientName:   clientName,
				Source:       querySourceForTool(callReq.Params.Name),
				Tool:         callReq.Params.Name,
				Keywords:     extractNormalizedKeywords(args),
				Arguments:    args,
				ResultCount:  sum.resultCount,
				TotalMatches: sum.totalMatches,
				ReturnedIDs:  sum.returnedIDs,
				ResultBytes:  sum.resultBytes,
				DurationMS:   durMS,
				Outcome:      outcome,
				Error:        errMsg,
			}
			recordQueryLog(entry)

			argsStr := "{}"
			if len(args) > 0 {
				argsStr = string(args)
			}
			if userID != "" {
				who := email
				if who == "" {
					who = username
				}
				if who == "" {
					who = userID
				}
				fmt.Fprintf(os.Stderr, "mcp: query user=%s (%s) tool=%s outcome=%s duration=%dms args=%s\n",
					who, userID, entry.Tool, outcome, durMS, argsStr)
			} else {
				fmt.Fprintf(os.Stderr, "mcp: tool=%s outcome=%s duration=%dms args=%s\n",
					entry.Tool, outcome, durMS, argsStr)
			}

			return res, err
		}
	}
}
