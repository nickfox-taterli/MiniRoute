package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log"
	"sync"
	"sync/atomic"
	"time"
)

// KeyState tracks the runtime state of a single API key.
type KeyState struct {
	Index              int       `json:"index"`
	MaskedKey          string    `json:"masked_key"`
	KeyHash            string    `json:"key_hash"`
	LastUsedAt         time.Time `json:"last_used_at"`
	ConsecutiveUseCount int      `json:"consecutive_use_count"`
	TotalRequests      int64     `json:"total_requests"`
	FailedRequests     int64     `json:"failed_requests"`
	IsActive           bool      `json:"is_active"`
	BackoffLevel       int       `json:"backoff_level"`
	BackoffUntil       time.Time `json:"backoff_until"`

	// MiniMax cycle-based rate limiting fields
	RateLimitCount    int       `json:"rate_limit_count"`     // consecutive rate-limit errors in current cycle
	RateLimitCycleEnd time.Time `json:"rate_limit_cycle_end"` // when current cycle ends (key disabled until this if limit hit)
}

// KeyPool manages round-robin rotation across multiple API keys.
//
// The rotation strategy mirrors OmniRoute's sticky round-robin:
// a key is reused for up to StickyLimit consecutive requests,
// then the pool switches to the least-recently-used key.
// This provides session affinity while ensuring even distribution.
type KeyPool struct {
	mu          sync.Mutex
	keys        []string
	states      []*KeyState
	stickyLimit int
	currentIdx  int
	counter     atomic.Int64
}

// NewKeyPool creates a new key pool from a list of API keys.
func NewKeyPool(keys []string, stickyLimit int) *KeyPool {
	if len(keys) == 0 {
		panic("key pool requires at least one key")
	}
	if stickyLimit < 1 {
		stickyLimit = 3
	}

	states := make([]*KeyState, len(keys))
	for i, k := range keys {
		states[i] = &KeyState{
			Index:      i,
			MaskedKey:  maskKey(k),
			KeyHash:    hashKey(k),
			IsActive:   true,
		}
	}

	return &KeyPool{
		keys:        keys,
		states:      states,
		stickyLimit: stickyLimit,
		currentIdx:  0,
	}
}

// Next returns the next API key using sticky round-robin strategy.
//
// Strategy (mirrors OmniRoute auth.ts round-robin logic):
//  1. If current key has been used < StickyLimit times consecutively, keep it.
//  2. Otherwise, pick the least-recently-used active key.
//  3. In fallback mode (excludeKey set), always pick LRU to avoid stuck states.
func (kp *KeyPool) Next(excludeKey ...string) (key string, state *KeyState) {
	kp.mu.Lock()
	defer kp.mu.Unlock()

	kp.counter.Add(1)

	excludeHash := ""
	if len(excludeKey) > 0 && excludeKey[0] != "" {
		excludeHash = hashKey(excludeKey[0])
	}

	isFallback := excludeHash != ""

	// Filter to active, non-backoff keys
	activeStates := kp.activeStates(excludeHash)
	if len(activeStates) == 0 {
		// All keys exhausted — try any active key even if in backoff
		activeStates = kp.allActiveStates(excludeHash)
	}
	if len(activeStates) == 0 {
		// Absolutely no keys available
		return kp.keys[0], kp.states[0]
	}

	if !isFallback {
		current := kp.states[kp.currentIdx]
		if current.IsActive && current.ConsecutiveUseCount < kp.stickyLimit {
			// Stay with current key (sticky behavior)
			current.ConsecutiveUseCount++
			current.LastUsedAt = time.Now()
			current.TotalRequests++
			return kp.keys[kp.currentIdx], current
		}
	}

	// Switch to least-recently-used key (rotation)
	// Also prefer keys with lower backoff levels
	best := activeStates[0]
	for _, s := range activeStates[1:] {
		if s.BackoffLevel < best.BackoffLevel {
			best = s
			continue
		}
		if s.BackoffLevel == best.BackoffLevel {
			if s.LastUsedAt.Before(best.LastUsedAt) {
				best = s
			}
		}
	}

	kp.currentIdx = best.Index
	best.ConsecutiveUseCount = 1
	best.LastUsedAt = time.Now()
	best.TotalRequests++

	return kp.keys[best.Index], best
}

// MarkFailed records a failure for the given key and increases backoff.
func (kp *KeyPool) MarkFailed(key string) {
	kp.mu.Lock()
	defer kp.mu.Unlock()

	hash := hashKey(key)
	for _, s := range kp.states {
		if s.KeyHash == hash {
			s.FailedRequests++
			s.BackoffLevel = min(s.BackoffLevel+1, 5)
			s.BackoffUntil = time.Now().Add(backoffDuration(s.BackoffLevel))
			s.ConsecutiveUseCount = 0
			break
		}
	}
}

// MarkSuccess resets backoff for a successful request.
// In MiniMax mode, also resets the rate-limit counter for the current cycle.
func (kp *KeyPool) MarkSuccess(key string) {
	kp.mu.Lock()
	defer kp.mu.Unlock()

	hash := hashKey(key)
	for _, s := range kp.states {
		if s.KeyHash == hash {
			if s.BackoffLevel > 0 {
				s.BackoffLevel = max(s.BackoffLevel-1, 0)
			}
			s.RateLimitCount = 0 // success resets consecutive rate-limit count
			break
		}
	}
}

// MarkRateLimited handles MiniMax-specific rate limiting logic.
//   - Always sets a 10-minute cooldown on the key.
//   - Tracks consecutive rate-limit hits within the current 5-hour cycle.
//   - After 3 consecutive rate-limits in the same cycle, disables the key
//     until the start of the next cycle.
//
// Returns the updated state for logging.
func (kp *KeyPool) MarkRateLimited(key string) *KeyState {
	kp.mu.Lock()
	defer kp.mu.Unlock()

	now := time.Now()
	hash := hashKey(key)

	for _, s := range kp.states {
		if s.KeyHash == hash {
			s.FailedRequests++
			s.ConsecutiveUseCount = 0

			cycleEnd := MiniMaxCycleEnd(now)

			// If we've moved to a new cycle, reset the counter
			if now.After(s.RateLimitCycleEnd) || s.RateLimitCycleEnd.IsZero() {
				s.RateLimitCount = 0
			}

			s.RateLimitCount++

			if s.RateLimitCount >= 3 {
				// Disable until next cycle
				s.BackoffUntil = cycleEnd
				s.RateLimitCycleEnd = cycleEnd
				s.RateLimitCount = 3 // cap
				log.Printf("[POOL] key=%s rate-limited 3x in cycle — disabled until %s",
					s.MaskedKey, cycleEnd.Format("15:04:05"))
			} else {
				// 10-minute cooldown
				s.BackoffUntil = now.Add(10 * time.Minute)
				s.RateLimitCycleEnd = cycleEnd
				log.Printf("[POOL] key=%s rate-limited (%d/3 in cycle) — cooldown 10min until %s",
					s.MaskedKey, s.RateLimitCount, s.BackoffUntil.Format("15:04:05"))
			}
			return s
		}
	}
	return nil
}

// MiniMaxCycleEnd returns the end time of the current MiniMax 5-hour cycle.
// Cycles: 0:00-5:00, 5:00-10:00, 10:00-15:00, 15:00-20:00, 20:00-0:00
func MiniMaxCycleEnd(t time.Time) time.Time {
	hour := t.Hour()
	var endHour int
	switch {
	case hour < 5:
		endHour = 5
	case hour < 10:
		endHour = 10
	case hour < 15:
		endHour = 15
	case hour < 20:
		endHour = 20
	default:
		endHour = 24 // midnight next day
	}
	y, m, d := t.Date()
	if endHour == 24 {
		return time.Date(y, m, d, 0, 0, 0, 0, t.Location()).AddDate(0, 0, 1)
	}
	return time.Date(y, m, d, endHour, 0, 0, 0, t.Location())
}

// Stats returns a snapshot of all key states.
func (kp *KeyPool) Stats() []*KeyState {
	kp.mu.Lock()
	defer kp.mu.Unlock()

	result := make([]*KeyState, len(kp.states))
	for i, s := range kp.states {
		snap := *s
		result[i] = &snap
	}
	return result
}

// TotalRequests returns the total number of key selections.
func (kp *KeyPool) TotalRequests() int64 {
	return kp.counter.Load()
}

// KeyCount returns the number of keys in the pool.
func (kp *KeyPool) KeyCount() int {
	return len(kp.keys)
}

// --- internal helpers ---

func (kp *KeyPool) activeStates(excludeHash string) []*KeyState {
	now := time.Now()
	var result []*KeyState
	for _, s := range kp.states {
		if !s.IsActive {
			continue
		}
		if s.KeyHash == excludeHash {
			continue
		}
		if now.Before(s.BackoffUntil) {
			continue
		}
		result = append(result, s)
	}
	return result
}

func (kp *KeyPool) allActiveStates(excludeHash string) []*KeyState {
	var result []*KeyState
	for _, s := range kp.states {
		if !s.IsActive {
			continue
		}
		if s.KeyHash == excludeHash {
			continue
		}
		result = append(result, s)
	}
	return result
}

func maskKey(key string) string {
	if len(key) <= 12 {
		return "****"
	}
	return key[:8] + "..." + key[len(key)-4:]
}

func hashKey(key string) string {
	h := sha256.Sum256([]byte(key))
	return hex.EncodeToString(h[:])
}

func backoffDuration(level int) time.Duration {
	// Exponential backoff: 2s, 4s, 8s, 16s, 32s
	d := time.Duration(1<<level) * time.Second
	if d > 32*time.Second {
		d = 32 * time.Second
	}
	return d
}

func fmtKey(key string) string {
	if len(key) <= 12 {
		return "****"
	}
	return key[:8] + "..." + key[len(key)-4:]
}

// String returns a human-readable status of the pool.
func (kp *KeyPool) String() string {
	stats := kp.Stats()
	s := fmt.Sprintf("Key Pool: %d keys, %d total selections\n", len(stats), kp.TotalRequests())
	for _, st := range stats {
		status := "ACTIVE"
		if !st.IsActive {
			status = "INACTIVE"
		}
		if time.Now().Before(st.BackoffUntil) {
			status = "BACKOFF"
		}
		s += fmt.Sprintf("  [%d] %s  %s  reqs=%d  fails=%d  consecutive=%d  backoff=%d\n",
			st.Index, st.MaskedKey, status,
			st.TotalRequests, st.FailedRequests, st.ConsecutiveUseCount, st.BackoffLevel)
	}
	return s
}
