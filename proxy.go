package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"
)

// ProxyHandler forwards AI API requests to MiniMax with key rotation.
type ProxyHandler struct {
	pool   *KeyPool
	audit  *AuditLogger
	config *Config
	client *http.Client
}

func NewProxyHandler(pool *KeyPool, audit *AuditLogger, config *Config) *ProxyHandler {
	return &ProxyHandler{
		pool:   pool,
		audit:  audit,
		config: config,
		client: &http.Client{Timeout: 300 * time.Second},
	}
}

func (ph *ProxyHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()

	// Health check (no auth)
	if r.URL.Path == "/health" {
		w.WriteHeader(http.StatusOK)
		fmt.Fprintf(w, `{"status":"ok","keys":%d,"total_requests":%d}`,
			ph.pool.KeyCount(), ph.pool.TotalRequests())
		return
	}

	// Stats (requires auth)
	if r.URL.Path == "/stats" {
		if !ph.authenticate(r) {
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		ph.handleStats(w, r)
		return
	}

	// Authenticate
	if !ph.authenticate(r) {
		ph.audit.Log(AuditEntry{
			Action: "auth.denied",
			Details: map[string]interface{}{
				"path":   r.URL.Path,
				"method": r.Method,
				"ip":     r.RemoteAddr,
			},
		})
		http.Error(w, `{"error":"unauthorized — provide valid API key via Authorization: Bearer <key> or x-api-key header"}`, http.StatusUnauthorized)
		return
	}

	// Detect format
	baseURL, upstreamPath, action := ph.detectFormat(r.URL.Path)
	if baseURL == "" {
		http.Error(w, `{"error":"unknown endpoint — use /v1/... or /anthropic/..."}`, http.StatusBadRequest)
		return
	}

	// Pick key
	key, state := ph.pool.Next()
	upstreamURL := baseURL + upstreamPath

	// Read request body
	reqBody, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, `{"error":"read body failed"}`, http.StatusInternalServerError)
		return
	}
	defer r.Body.Close()

	// Parse for audit + session
	var reqParsed interface{}
	json.Unmarshal(reqBody, &reqParsed)
	sessionID := ResolveSessionID(r, reqParsed)
	clientIP := extractClientIP(r)
	model := extractModelFromRequest(reqParsed)

	// Create upstream request
	upstreamReq, err := http.NewRequestWithContext(r.Context(), r.Method, upstreamURL, bytes.NewReader(reqBody))
	if err != nil {
		http.Error(w, `{"error":"create upstream request failed"}`, http.StatusInternalServerError)
		return
	}

	// Copy headers except auth, set upstream key
	for k, vv := range r.Header {
		if strings.EqualFold(k, "Authorization") || strings.EqualFold(k, "X-Api-Key") {
			continue
		}
		for _, v := range vv {
			upstreamReq.Header.Add(k, v)
		}
	}
	if strings.Contains(baseURL, "/anthropic") {
		upstreamReq.Header.Set("x-api-key", key)
	} else {
		upstreamReq.Header.Set("Authorization", "Bearer "+key)
	}

	// Execute upstream
	resp, err := ph.client.Do(upstreamReq)
	if err != nil {
		ph.pool.MarkFailed(key)
		ph.audit.LogRequest(key, state.Index, model, action, "error", time.Since(start),
			0, 0, 0, false, sessionID, clientIP, reqParsed, nil, err)
		http.Error(w, fmt.Sprintf(`{"error":"upstream failed: %s"}`, err.Error()), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	// Read entire response body for audit
	respBody, _ := io.ReadAll(resp.Body)

	// Parse response for tokens
	var respParsed interface{}
	json.Unmarshal(respBody, &respParsed)
	pt, ct, tt, estimated := resolveTokens(respParsed, reqParsed)

	// Audit + mark success/failure
	auditErr := func(e error) error { return e }
	if resp.StatusCode == 429 || isMiniMaxRateLimitError(respParsed) {
		// MiniMax-specific rate limiting: 10-min cooldown, cycle-based disable
		ph.pool.MarkRateLimited(key)
		ph.audit.LogRequest(key, state.Index, model, action, "ratelimit", time.Since(start),
			pt, ct, tt, estimated, sessionID, clientIP, reqParsed, respParsed,
			fmt.Errorf("HTTP %d rate-limited", resp.StatusCode))
	} else if resp.StatusCode >= 500 {
		ph.pool.MarkFailed(key)
		ph.audit.LogRequest(key, state.Index, model, action, "error", time.Since(start),
			pt, ct, tt, estimated, sessionID, clientIP, reqParsed, respParsed,
			fmt.Errorf("HTTP %d", resp.StatusCode))
	} else if resp.StatusCode < 400 {
		ph.pool.MarkSuccess(key)
		ph.audit.LogRequest(key, state.Index, model, action, "success", time.Since(start),
			pt, ct, tt, estimated, sessionID, clientIP, reqParsed, respParsed, nil)
	} else {
		ph.audit.LogRequest(key, state.Index, model, action, "error", time.Since(start),
			pt, ct, tt, estimated, sessionID, clientIP, reqParsed, respParsed,
			fmt.Errorf("HTTP %d", resp.StatusCode))
	}

	// Stream response back
	for k, vv := range resp.Header {
		for _, v := range vv {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	w.Write(respBody)

	// Log with model and token source indicator (~ = estimated)
	tokSrc := ""
	if estimated {
		tokSrc = "~"
	}
	log.Printf("[PROXY] %s %s -> %d  key=%s  ip=%s  model=%s  session=%s  tokens=%s%d/%d  dur=%s",
		r.Method, upstreamURL, resp.StatusCode, state.MaskedKey, clientIP, model, sessionID,
		tokSrc, pt, ct, time.Since(start).Round(time.Millisecond))

	_ = auditErr // suppress unused warning
}

func (ph *ProxyHandler) authenticate(r *http.Request) bool {
	if ph.config.ProxyAPIKey == "" {
		return true
	}
	auth := r.Header.Get("Authorization")
	if strings.HasPrefix(auth, "Bearer ") {
		return strings.TrimPrefix(auth, "Bearer ") == ph.config.ProxyAPIKey
	}
	if apiKey := r.Header.Get("x-api-key"); apiKey != "" {
		return apiKey == ph.config.ProxyAPIKey
	}
	return false
}

func (ph *ProxyHandler) detectFormat(path string) (baseURL, rewrittenPath, action string) {
	if strings.HasPrefix(path, "/v1/") {
		if ph.config.OpenAIBaseURL == "" {
			return "", "", ""
		}
		return ph.config.OpenAIBaseURL, strings.TrimPrefix(path, "/v1"), "proxy.openai"
	}
	if strings.HasPrefix(path, "/anthropic/") {
		if ph.config.AnthropicBaseURL == "" {
			return "", "", ""
		}
		return ph.config.AnthropicBaseURL, strings.TrimPrefix(path, "/anthropic"), "proxy.anthropic"
	}
	if strings.HasPrefix(path, "/chat/completions") {
		if ph.config.OpenAIBaseURL == "" {
			return "", "", ""
		}
		return ph.config.OpenAIBaseURL, "/v1" + path, "proxy.openai"
	}
	return "", "", ""
}

// isMiniMaxRateLimitError checks if the response body contains a MiniMax rate-limit error code.
// Relevant error codes: 1002 (请求频率超限), 2045 (请求频率增长超限), 2056 (超出Token Plan资源限制)
func isMiniMaxRateLimitError(resp interface{}) bool {
	if resp == nil {
		return false
	}
	data, _ := json.Marshal(resp)
	var m map[string]interface{}
	if err := json.Unmarshal(data, &m); err != nil {
		return false
	}
	// MiniMax wraps errors in {"base_resp":{"status_code":1002,...}}
	if baseResp, ok := m["base_resp"].(map[string]interface{}); ok {
		if code, ok := baseResp["status_code"].(float64); ok {
			return isRateLimitCode(int(code))
		}
	}
	// Also check top-level error code
	if code, ok := m["error_code"].(float64); ok {
		return isRateLimitCode(int(code))
	}
	return false
}

// isRateLimitCode checks if a MiniMax error code indicates rate limiting.
func isRateLimitCode(code int) bool {
	switch code {
	case 1002, 2045, 2056: // 请求频率超限, 请求频率增长超限, 超出Token Plan资源限制
		return true
	}
	return false
}

// extractClientIP determines the real client IP from the request.
// Priority: X-Real-IP > X-Forwarded-For (first entry) > RemoteAddr (port stripped).
func extractClientIP(r *http.Request) string {
	if ip := r.Header.Get("X-Real-IP"); ip != "" {
		return ip
	}
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		// X-Forwarded-For: client, proxy1, proxy2 — take the first
		if idx := strings.Index(xff, ","); idx > 0 {
			return strings.TrimSpace(xff[:idx])
		}
		return strings.TrimSpace(xff)
	}
	// RemoteAddr includes port, e.g. "1.2.3.4:12345" — strip it
	addr := r.RemoteAddr
	if idx := strings.LastIndex(addr, ":"); idx > 0 {
		return addr[:idx]
	}
	return addr
}

func extractModelFromRequest(req interface{}) string {
	if req == nil {
		return ""
	}
	data, _ := json.Marshal(req)
	var m map[string]interface{}
	if err := json.Unmarshal(data, &m); err != nil {
		return ""
	}
	if model, ok := m["model"].(string); ok {
		return model
	}
	return ""
}

func extractTokens(resp interface{}) (prompt, completion, total int) {
	if resp == nil {
		return 0, 0, 0
	}
	data, _ := json.Marshal(resp)
	var m map[string]interface{}
	if err := json.Unmarshal(data, &m); err != nil {
		return 0, 0, 0
	}
	if usage, ok := m["usage"].(map[string]interface{}); ok {
		if v, ok := usage["prompt_tokens"].(float64); ok {
			prompt = int(v)
		}
		if v, ok := usage["completion_tokens"].(float64); ok {
			completion = int(v)
		}
		if v, ok := usage["total_tokens"].(float64); ok {
			total = int(v)
		}
		if prompt == 0 {
			if v, ok := usage["input_tokens"].(float64); ok {
				prompt = int(v)
			}
		}
		if completion == 0 {
			if v, ok := usage["output_tokens"].(float64); ok {
				completion = int(v)
			}
		}
		if total == 0 {
			total = prompt + completion
		}
	}
	return
}

func (ph *ProxyHandler) handleStats(w http.ResponseWriter, r *http.Request) {
	stats := ph.pool.Stats()
	type ks struct {
		Index     int    `json:"index"`
		Mask      string `json:"masked_key"`
		Active    bool   `json:"is_active"`
		Reqs      int64  `json:"total_requests"`
		Fails     int64  `json:"failed_requests"`
		Consec    int    `json:"consecutive_use_count"`
		Backoff   int    `json:"backoff_level"`
		RateLimit int    `json:"rate_limit_count"`
		CycleEnd  string `json:"rate_limit_cycle_end,omitempty"`
	}
	result := make([]ks, len(stats))
	for i, s := range stats {
		ce := ""
		if !s.RateLimitCycleEnd.IsZero() {
			ce = s.RateLimitCycleEnd.Format(time.RFC3339)
		}
		result[i] = ks{s.Index, s.MaskedKey, s.IsActive, s.TotalRequests, s.FailedRequests, s.ConsecutiveUseCount, s.BackoffLevel, s.RateLimitCount, ce}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"total_selections": ph.pool.TotalRequests(),
		"keys":             result,
	})
}
