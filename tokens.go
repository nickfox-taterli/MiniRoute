package main

import (
	"encoding/json"
	"unicode"
)

// estimateTokens provides a rough token count estimation based on text content.
// Uses ~4 chars/token for Latin text, ~1.5 chars/token for CJK characters.
// This is a conservative approximation — actual counts depend on the tokenizer.
func estimateTokens(text string) int {
	if text == "" {
		return 0
	}
	latinRunes := 0
	cjkRunes := 0
	for _, r := range text {
		if unicode.Is(unicode.Han, r) ||
			unicode.Is(unicode.Hangul, r) ||
			unicode.Is(unicode.Hiragana, r) ||
			unicode.Is(unicode.Katakana, r) {
			cjkRunes++
		} else {
			latinRunes++
		}
	}
	// CJK: ~1.5 chars/token, Latin: ~4 chars/token
	tokens := cjkRunes*2/3 + latinRunes/4
	if tokens == 0 {
		tokens = 1
	}
	return tokens
}

// extractRequestText extracts all user+assistant text from a request body for token estimation.
func extractRequestText(req interface{}) string {
	if req == nil {
		return ""
	}
	data, _ := json.Marshal(req)
	var m map[string]interface{}
	if err := json.Unmarshal(data, &m); err != nil {
		return ""
	}
	msgs, ok := m["messages"].([]interface{})
	if !ok {
		return ""
	}
	var combined string
	for _, msg := range msgs {
		if mm, ok := msg.(map[string]interface{}); ok {
			if content, _ := mm["content"].(string); content != "" {
				combined += content + " "
			}
			// Handle array content (multimodal)
			if arr, ok := mm["content"].([]interface{}); ok {
				for _, item := range arr {
					if itemMap, ok := item.(map[string]interface{}); ok {
						if text, _ := itemMap["text"].(string); text != "" {
							combined += text + " "
						}
					}
				}
			}
		}
	}
	return combined
}

// extractResponseText extracts text content from a response body for token estimation.
func extractResponseText(resp interface{}) string {
	if resp == nil {
		return ""
	}
	data, _ := json.Marshal(resp)
	var m map[string]interface{}
	if err := json.Unmarshal(data, &m); err != nil {
		return ""
	}

	var combined string

	// OpenAI format: choices[].message.content
	if choices, ok := m["choices"].([]interface{}); ok {
		for _, c := range choices {
			if cm, ok := c.(map[string]interface{}); ok {
				if msg, ok := cm["message"].(map[string]interface{}); ok {
					if content, _ := msg["content"].(string); content != "" {
						combined += content + " "
					}
				}
			}
		}
	}

	// Anthropic format: content[].text
	if contentArr, ok := m["content"].([]interface{}); ok {
		for _, c := range contentArr {
			if cm, ok := c.(map[string]interface{}); ok {
				if text, _ := cm["text"].(string); text != "" {
					combined += text + " "
				}
			}
		}
	}

	return combined
}

// resolveTokens tries to get real token counts from usage; falls back to estimation.
// Returns (prompt, completion, total, estimated) where estimated=true means values
// are approximations because the upstream did not return a usage field.
func resolveTokens(resp interface{}, req interface{}) (prompt, completion, total int, estimated bool) {
	prompt, completion, total = extractTokens(resp)
	if prompt > 0 || completion > 0 {
		return prompt, completion, total, false // real usage available
	}

	// No usage returned — estimate from content
	prompt = estimateTokens(extractRequestText(req))
	completion = estimateTokens(extractResponseText(resp))
	total = prompt + completion
	return prompt, completion, total, true
}
