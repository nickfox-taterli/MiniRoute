package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// Config holds the application configuration.
type Config struct {
	// ProxyAPIKey is the API key clients must provide to use this proxy.
	// Requests without a matching key are rejected with 401.
	ProxyAPIKey string `json:"proxy_api_key"`
	// APIKeys are the upstream API keys for round-robin rotation.
	APIKeys []string `json:"api_keys"`
	// OpenAIBaseURL is the OpenAI-compatible endpoint.
	OpenAIBaseURL string `json:"openai_base_url"`
	// AnthropicBaseURL is the Anthropic-compatible endpoint.
	AnthropicBaseURL string `json:"anthropic_base_url"`
	// ListenAddr is the proxy listen address.
	ListenAddr string `json:"listen_addr"`
	// StickyLimit is how many consecutive requests use the same key before rotation.
	StickyLimit int `json:"sticky_limit"`
	// AuditLogPath is the path to the JSON audit log file.
	AuditLogPath string `json:"audit_log_path"`
	// ProviderMode enables provider-specific behavior.
	// "minimax" enables MiniMax 5-hour period rate limit with 10-min cooldown.
	ProviderMode string `json:"provider_mode"`
}

// IsMinimaxMode returns true if provider_mode is set to "minimax".
func (c *Config) IsMinimaxMode() bool {
	return strings.EqualFold(c.ProviderMode, "minimax")
}

// DefaultConfig returns a config with sensible defaults.
// API keys are NOT hardcoded — must be provided via config file.
func DefaultConfig() *Config {
	return &Config{
		ProxyAPIKey:      "",
		OpenAIBaseURL:    "https://api.minimaxi.com/v1",
		AnthropicBaseURL: "https://api.minimaxi.com/anthropic",
		ListenAddr:       "0.0.0.0:9090",
		StickyLimit:      3,
		AuditLogPath:     "audit.jsonl",
	}
}

// LoadConfig reads configuration from a JSON file.
// Falls back to defaults for any missing fields.
func LoadConfig(path string) (*Config, error) {
	cfg := DefaultConfig()

	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return cfg, nil
		}
		return nil, fmt.Errorf("read config: %w", err)
	}

	if err := json.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}

	return cfg, nil
}

// Save persists the config to a JSON file.
func (c *Config) Save(path string) error {
	dir := filepath.Dir(path)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return fmt.Errorf("create config dir: %w", err)
		}
	}

	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}

	return os.WriteFile(path, data, 0644)
}

// ConfigManager provides thread-safe config access.
type ConfigManager struct {
	mu   sync.RWMutex
	cfg  *Config
	path string
}

// NewConfigManager creates a new config manager.
func NewConfigManager(cfg *Config, path string) *ConfigManager {
	return &ConfigManager{cfg: cfg, path: path}
}

// Get returns a snapshot of the current config.
func (cm *ConfigManager) Get() *Config {
	cm.mu.RLock()
	defer cm.mu.RUnlock()
	return cm.cfg
}

// Reload re-reads the config from disk.
func (cm *ConfigManager) Reload() error {
	cm.mu.Lock()
	defer cm.mu.Unlock()

	cfg, err := LoadConfig(cm.path)
	if err != nil {
		return err
	}
	cm.cfg = cfg
	return nil
}
