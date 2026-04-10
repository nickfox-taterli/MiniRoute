package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// ── 数据结构 ──────────────────────────────────────────

// AuditEntry is one line in the daily summary JSONL.
type AuditEntry struct {
	ID               int64       `json:"id"`
	Timestamp        string      `json:"timestamp"`
	Action           string      `json:"action"`
	Actor            string      `json:"actor"`
	KeyUsed          string      `json:"key_used,omitempty"`
	KeyIndex         int         `json:"key_index,omitempty"`
	Model            string      `json:"model,omitempty"`
	Status           string      `json:"status,omitempty"`
	Duration         string      `json:"duration,omitempty"`
	Error            string      `json:"error,omitempty"`
	SessionID        string      `json:"session_id,omitempty"`
	ClientIP         string      `json:"client_ip,omitempty"`
	PromptTokens     int         `json:"prompt_tokens,omitempty"`
	CompletionTokens int         `json:"completion_tokens,omitempty"`
	TotalTokens      int         `json:"total_tokens,omitempty"`
	TokensEstimated  bool        `json:"tokens_estimated,omitempty"`
	RequestSummary   string      `json:"request_summary,omitempty"`
	ResponseSummary  string      `json:"response_summary,omitempty"`
	Details          interface{} `json:"details,omitempty"`
}

// Session represents a continuous conversation across multiple turns.
// One file per session in sessions/ directory.
type Session struct {
	SessionID        string        `json:"session_id"`
	ClientIP         string        `json:"client_ip"`
	Model            string        `json:"model"`
	Format           string        `json:"format"` // "openai" or "anthropic"
	CreatedAt        string        `json:"created_at"`
	UpdatedAt        string        `json:"updated_at"`
	TotalTurns       int           `json:"total_turns"`
	PromptTokens     int           `json:"prompt_tokens"`
	CompletionTokens int           `json:"completion_tokens"`
	TotalTokens      int           `json:"total_tokens"`
	Turns            []Turn        `json:"turns"`
}

// Turn is a single request-response pair within a session.
type Turn struct {
	ID               int64       `json:"id"`
	Timestamp        string      `json:"timestamp"`
	KeyUsed          string      `json:"key_used"`
	KeyIndex         int         `json:"key_index"`
	Status           string      `json:"status"`
	Duration         string      `json:"duration"`
	PromptTokens     int         `json:"prompt_tokens"`
	CompletionTokens int         `json:"completion_tokens"`
	TotalTokens      int         `json:"total_tokens"`
	Request          interface{} `json:"request"`
	Response         interface{} `json:"response"`
	Error            string      `json:"error,omitempty"`
}

// AuditFilter is used to query audit entries.
type AuditFilter struct {
	Action    string
	KeyUsed   string
	Status    string
	SessionID string
	Limit     int
	Offset    int
	Since     time.Time
}

// ── AuditLogger ────────────────────────────────────────

// AuditLogger manages audit logging with session-based storage.
//
// Directory layout:
//
//	audit_logs/
//	├── 2026-04-09.jsonl          ← summary index (one line per request)
//	├── 2026-04-10.jsonl
//	└── sessions/
//	    ├── sess_a1b2c3d4.json    ← full session with all turns
//	    └── ...
type AuditLogger struct {
	mu      sync.Mutex
	dir     string
	file    *os.File
	writer  *bufio.Writer
	date    string
	counter int64
}

func NewAuditLogger(dir string) (*AuditLogger, error) {
	if dir == "" {
		dir = "audit_logs"
	}
	if err := os.MkdirAll(filepath.Join(dir, "sessions"), 0755); err != nil {
		return nil, fmt.Errorf("create audit dir: %w", err)
	}

	al := &AuditLogger{dir: dir}
	al.counter = al.countExisting()
	if err := al.openToday(); err != nil {
		return nil, err
	}
	return al, nil
}

// ── 写入方法 ──────────────────────────────────────────

// Log writes a system event (non-request) to the summary log.
func (al *AuditLogger) Log(entry AuditEntry) error {
	al.mu.Lock()
	defer al.mu.Unlock()

	al.counter++
	if entry.ID == 0 {
		entry.ID = al.counter
	}
	if entry.Timestamp == "" {
		entry.Timestamp = time.Now().UTC().Format(time.RFC3339Nano)
	}
	if entry.Actor == "" {
		entry.Actor = "system"
	}

	al.rotateIfNeeded()
	return al.writeSummaryLine(entry)
}

// LogRequest logs a proxy request: writes summary line + appends turn to session file.
func (al *AuditLogger) LogRequest(key string, keyIndex int, model, action, status string,
	duration time.Duration,
	promptTokens, completionTokens, totalTokens int,
	tokensEstimated bool,
	sessionID, clientIP string,
	requestBody, responseBody interface{}, err error) {

	al.mu.Lock()
	defer al.mu.Unlock()

	al.counter++
	id := al.counter
	ts := time.Now().UTC().Format(time.RFC3339Nano)

	// Determine format from action
	format := "openai"
	if strings.Contains(action, "anthropic") {
		format = "anthropic"
	}

	// Build turn
	turn := Turn{
		ID:               id,
		Timestamp:        ts,
		KeyUsed:          maskKey(key),
		KeyIndex:         keyIndex,
		Status:           status,
		Duration:         duration.Round(time.Millisecond).String(),
		PromptTokens:     promptTokens,
		CompletionTokens: completionTokens,
		TotalTokens:      totalTokens,
		Request:          requestBody,
		Response:         responseBody,
	}
	if err != nil {
		turn.Error = err.Error()
	}

	// Append turn to session file
	al.appendTurnToSession(sessionID, clientIP, model, format, turn)

	// Write summary line
	al.rotateIfNeeded()
	entry := AuditEntry{
		ID:               id,
		Timestamp:        ts,
		Action:           action,
		KeyUsed:          maskKey(key),
		KeyIndex:         keyIndex,
		Model:            model,
		Status:           status,
		Duration:         duration.Round(time.Millisecond).String(),
		SessionID:        sessionID,
		ClientIP:         clientIP,
		PromptTokens:     promptTokens,
		CompletionTokens: completionTokens,
		TotalTokens:      totalTokens,
		TokensEstimated:  tokensEstimated,
		RequestSummary:   summarizeRequest(requestBody),
		ResponseSummary:  summarizeResponse(responseBody),
	}
	if err != nil {
		entry.Error = err.Error()
	}
	al.writeSummaryLine(entry)
}

// ── 查询方法 ──────────────────────────────────────────

// Query reads summary entries from all daily JSONL files.
func (al *AuditLogger) Query(filter AuditFilter) ([]AuditEntry, error) {
	al.mu.Lock()
	defer al.mu.Unlock()

	entries, err := al.readAllLogs(filter)
	if err != nil {
		return nil, err
	}

	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Timestamp > entries[j].Timestamp
	})

	start := filter.Offset
	if start > len(entries) {
		start = len(entries)
	}
	entries = entries[start:]

	if filter.Limit > 0 && filter.Limit < len(entries) {
		entries = entries[:filter.Limit]
	}
	return entries, nil
}

// GetSession reads a session file by ID.
func (al *AuditLogger) GetSession(sessionID string) (*Session, error) {
	path := filepath.Join(al.dir, "sessions", "sess_"+sessionID+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var s Session
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, err
	}
	return &s, nil
}

// ListSessions returns all session files, most recently updated first.
func (al *AuditLogger) ListSessions() ([]Session, error) {
	pattern := filepath.Join(al.dir, "sessions", "sess_*.json")
	files, err := filepath.Glob(pattern)
	if err != nil {
		return nil, err
	}

	var sessions []Session
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		var s Session
		if err := json.Unmarshal(data, &s); err != nil {
			continue
		}
		sessions = append(sessions, s)
	}

	sort.Slice(sessions, func(i, j int) bool {
		return sessions[i].UpdatedAt > sessions[j].UpdatedAt
	})
	return sessions, nil
}

// Close flushes and closes the audit log file.
func (al *AuditLogger) Close() error {
	al.mu.Lock()
	defer al.mu.Unlock()
	return al.closeFile()
}

// Dir returns the audit log directory.
func (al *AuditLogger) Dir() string {
	return al.dir
}

// ── Session 管理 ──────────────────────────────────────

func (al *AuditLogger) appendTurnToSession(sessionID, clientIP, model, format string, turn Turn) {
	path := filepath.Join(al.dir, "sessions", "sess_"+sessionID+".json")

	var sess Session
	if data, err := os.ReadFile(path); err == nil {
		json.Unmarshal(data, &sess)
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)

	if sess.SessionID == "" {
		// New session
		sess = Session{
			SessionID:  sessionID,
			ClientIP:   clientIP,
			Model:      model,
			Format:     format,
			CreatedAt:  now,
			UpdatedAt:  now,
		}
	} else {
		sess.UpdatedAt = now
	}

	sess.TotalTurns++
	sess.PromptTokens += turn.PromptTokens
	sess.CompletionTokens += turn.CompletionTokens
	sess.TotalTokens += turn.TotalTokens
	sess.Turns = append(sess.Turns, turn)

	data, _ := json.MarshalIndent(sess, "", "  ")
	_ = os.WriteFile(path, data, 0644)
}

// ── 内部方法 ──────────────────────────────────────────

func (al *AuditLogger) openToday() error {
	al.closeFile()

	today := time.Now().UTC().Format("2006-01-02")
	al.date = today
	path := filepath.Join(al.dir, today+".jsonl")

	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		return fmt.Errorf("open audit log: %w", err)
	}
	al.file = f
	al.writer = bufio.NewWriter(f)
	return nil
}

func (al *AuditLogger) closeFile() error {
	if al.writer != nil {
		_ = al.writer.Flush()
	}
	if al.file != nil {
		err := al.file.Close()
		al.file = nil
		al.writer = nil
		return err
	}
	return nil
}

func (al *AuditLogger) rotateIfNeeded() {
	today := time.Now().UTC().Format("2006-01-02")
	if today != al.date {
		_ = al.openToday()
	}
}

func (al *AuditLogger) writeSummaryLine(entry AuditEntry) error {
	data, err := json.Marshal(entry)
	if err != nil {
		return nil
	}
	al.writer.Write(data)
	al.writer.Write([]byte("\n"))
	al.writer.Flush()
	return nil
}

func (al *AuditLogger) countExisting() int64 {
	var count int64
	files, _ := filepath.Glob(filepath.Join(al.dir, "*.jsonl"))
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		for _, b := range data {
			if b == '\n' {
				count++
			}
		}
	}
	return count
}

func (al *AuditLogger) readAllLogs(filter AuditFilter) ([]AuditEntry, error) {
	files, err := filepath.Glob(filepath.Join(al.dir, "*.jsonl"))
	if err != nil {
		return nil, err
	}

	var results []AuditEntry
	for _, f := range files {
		file, err := os.Open(f)
		if err != nil {
			continue
		}
		scanner := bufio.NewScanner(file)
		scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for scanner.Scan() {
			line := scanner.Bytes()
			if len(line) == 0 {
				continue
			}
			var entry AuditEntry
			if err := json.Unmarshal(line, &entry); err != nil {
				continue
			}
			if !al.matchesFilter(entry, filter) {
				continue
			}
			results = append(results, entry)
		}
		file.Close()
	}
	return results, nil
}

func (al *AuditLogger) matchesFilter(entry AuditEntry, filter AuditFilter) bool {
	if filter.Action != "" && entry.Action != filter.Action {
		return false
	}
	if filter.KeyUsed != "" && entry.KeyUsed != filter.KeyUsed {
		return false
	}
	if filter.Status != "" && entry.Status != filter.Status {
		return false
	}
	if filter.SessionID != "" && entry.SessionID != filter.SessionID {
		return false
	}
	if !filter.Since.IsZero() {
		t, err := time.Parse(time.RFC3339Nano, entry.Timestamp)
		if err != nil || t.Before(filter.Since) {
			return false
		}
	}
	return true
}

// ── Session ID 生成 ────────────────────────────────────

// ResolveSessionID determines the session ID for a request.
// Priority:
//  1. X-Session-ID header (client-controlled)
//  2. Auto-generate from client IP + first user message content hash
//     (same first message from same IP = same session, enabling
//     multi-turn conversation correlation)
func ResolveSessionID(r *http.Request, requestBody interface{}) string {
	// 1. Explicit header
	if sid := r.Header.Get("X-Session-ID"); sid != "" {
		return sid
	}

	// 2. Auto from IP + first user message
	clientIP := r.RemoteAddr
	firstMsg := extractFirstUserMessage(requestBody)
	raw := clientIP + "|" + firstMsg
	h := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(h[:8]) // 16 hex chars is enough
}

func extractFirstUserMessage(body interface{}) string {
	if body == nil {
		return ""
	}
	data, _ := json.Marshal(body)
	var req map[string]interface{}
	if err := json.Unmarshal(data, &req); err != nil {
		return ""
	}
	msgs, ok := req["messages"].([]interface{})
	if !ok || len(msgs) == 0 {
		return ""
	}
	// First user message
	for _, m := range msgs {
		if msg, ok := m.(map[string]interface{}); ok {
			if role, _ := msg["role"].(string); role == "user" {
				if content, _ := msg["content"].(string); content != "" {
					return content
				}
			}
		}
	}
	return ""
}

// ── 摘要工具 ──────────────────────────────────────────

func summarizeRequest(body interface{}) string {
	if body == nil {
		return ""
	}
	data, _ := json.Marshal(body)
	var req map[string]interface{}
	if err := json.Unmarshal(data, &req); err != nil {
		return truncate(string(data), 120)
	}

	parts := []string{}
	if model, ok := req["model"].(string); ok {
		parts = append(parts, "model="+model)
	}
	if msgs, ok := req["messages"].([]interface{}); ok {
		parts = append(parts, fmt.Sprintf("msgs=%d", len(msgs)))
		for i := len(msgs) - 1; i >= 0; i-- {
			if m, ok := msgs[i].(map[string]interface{}); ok {
				if role, _ := m["role"].(string); role == "user" {
					if c, _ := m["content"].(string); c != "" {
						parts = append(parts, "user=\""+truncate(c, 60)+"\"")
						break
					}
				}
			}
		}
	}
	if tools, ok := req["tools"].([]interface{}); ok {
		parts = append(parts, fmt.Sprintf("tools=%d", len(tools)))
	}
	if stream, ok := req["stream"].(bool); ok && stream {
		parts = append(parts, "stream")
	}
	return strings.Join(parts, ", ")
}

func summarizeResponse(body interface{}) string {
	if body == nil {
		return ""
	}
	data, _ := json.Marshal(body)
	var resp map[string]interface{}
	if err := json.Unmarshal(data, &resp); err != nil {
		return truncate(string(data), 120)
	}

	parts := []string{}
	if choices, ok := resp["choices"].([]interface{}); ok && len(choices) > 0 {
		if c, ok := choices[0].(map[string]interface{}); ok {
			if fr, _ := c["finish_reason"].(string); fr != "" {
				parts = append(parts, "finish="+fr)
			}
			if msg, ok := c["message"].(map[string]interface{}); ok {
				if tcs, ok := msg["tool_calls"].([]interface{}); ok {
					names := []string{}
					for _, tc := range tcs {
						if t, ok := tc.(map[string]interface{}); ok {
							if fn, ok := t["function"].(map[string]interface{}); ok {
								if name, _ := fn["name"].(string); name != "" {
									names = append(names, name)
								}
							}
						}
					}
					if len(names) > 0 {
						parts = append(parts, "tools=["+strings.Join(names, ",")+"]")
					}
				}
			}
		}
	}
	if stop, ok := resp["stop_reason"].(string); ok {
		parts = append(parts, "stop="+stop)
	}
	if usage, ok := resp["usage"].(map[string]interface{}); ok {
		pt, _ := usage["prompt_tokens"].(float64)
		ct, _ := usage["completion_tokens"].(float64)
		if pt > 0 || ct > 0 {
			parts = append(parts, fmt.Sprintf("tok=%d/%d", int(pt), int(ct)))
		}
		it, _ := usage["input_tokens"].(float64)
		ot, _ := usage["output_tokens"].(float64)
		if it > 0 || ot > 0 {
			parts = append(parts, fmt.Sprintf("tok=%d/%d", int(it), int(ot)))
		}
	}
	return strings.Join(parts, ", ")
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
