package models

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/mohammednawas8/kite/internal/jsonv"
)

// Error is a model that could not be reached or gave no usable answer.
type Error struct{ Msg string }

func (e *Error) Error() string { return e.Msg }

func errorf(format string, args ...any) error { return &Error{fmt.Sprintf(format, args...)} }

// Client is a text-in, text-out LLM call, optionally with one PNG screenshot.
type Client interface {
	Model() string
	Complete(system, prompt string, image []byte, maxTokens int) (string, error)
}

const (
	maxRetries      = 3
	llmTimeout      = 90 * time.Second
	anthropicURL    = "https://api.anthropic.com"
	geminiURL       = "https://generativelanguage.googleapis.com"
	replyHeadroom   = 1024 // Claude writes longer reasons than the callers' budgets assume; a reply cut short loses its closing brace.
	thinkingReserve = 2048
)

var httpClient = &http.Client{Transport: &http.Transport{
	Proxy: http.ProxyFromEnvironment, DialContext: (&net.Dialer{Timeout: 20 * time.Second}).DialContext,
	TLSHandshakeTimeout: 20 * time.Second, ForceAttemptHTTP2: true, MaxIdleConnsPerHost: 16, IdleConnTimeout: 90 * time.Second,
}}

// sleep is replaced in tests.
var sleep = time.Sleep

// post sends body and returns the JSON of a 200 reply. Retries rate limits, server errors and network failures.
func post(url string, headers map[string]string, body any, timeout time.Duration) (jsonv.V, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return jsonv.V{}, err
	}
	send := func() (int, string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
		if err != nil {
			return 0, "", err
		}
		req.Header.Set("Content-Type", "application/json")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := httpClient.Do(req)
		if err != nil {
			return 0, "", err
		}
		defer resp.Body.Close()
		text, err := io.ReadAll(resp.Body)
		return resp.StatusCode, string(text), err
	}
	for attempt := 1; ; attempt++ {
		status, text, err := send()
		wait := time.Second << (attempt - 1)
		switch {
		case err != nil:
			err = errorf("LLM request failed: %v", err)
		case status == http.StatusOK:
			reply, err := jsonv.Parse(text)
			if err != nil {
				return reply, errorf("LLM API sent invalid JSON: %v", err)
			}
			return reply, nil
		case status == http.StatusTooManyRequests:
			// Rate limits are per minute, and parallel devices share one key: 5 s, 20 s, 45 s outlasts the window.
			wait = []time.Duration{5, 20, 45}[min(attempt, 3)-1] * time.Second
			err = errorf("LLM API returned %d after %d retries", status, maxRetries)
		case status >= 500:
			err = errorf("LLM API returned %d after %d retries", status, maxRetries)
		default:
			return jsonv.V{}, errorf("LLM API returned %d: %s", status, text[:min(len(text), 300)])
		}
		if attempt > maxRetries {
			return jsonv.V{}, err
		}
		sleep(wait)
	}
}

// clientFromEnv is the client for a model name: gemini-* goes to Google, anything else to Anthropic.
func clientFromEnv(model, keyEnv, baseURL string) (Client, error) {
	gemini := strings.HasPrefix(model, "gemini")
	defaultEnv, defaultURL := "ANTHROPIC_API_KEY", anthropicURL
	if gemini {
		defaultEnv, defaultURL = "GEMINI_API_KEY", geminiURL
	}
	if keyEnv == "" {
		keyEnv = defaultEnv
	}
	if baseURL == "" {
		baseURL = defaultURL
	}
	key := os.Getenv(keyEnv)
	if strings.TrimSpace(key) == "" {
		return nil, errorf("Set %s to use the LLM, or use models.decision: heuristic for an offline dry run", keyEnv)
	}
	if gemini {
		return &geminiClient{key, model, baseURL}, nil
	}
	return &anthropicClient{key, model, baseURL}, nil
}

type object = map[string]any

// anthropicClient calls Anthropic's Messages API (https://docs.claude.com).
type anthropicClient struct{ key, model, baseURL string }

func (c *anthropicClient) Model() string { return c.model }

func (c *anthropicClient) Complete(system, prompt string, image []byte, maxTokens int) (string, error) {
	var content []object
	if image != nil {
		content = append(content, object{"type": "image", "source": object{
			"type": "base64", "media_type": "image/png", "data": base64.StdEncoding.EncodeToString(image),
		}})
	}
	content = append(content, object{"type": "text", "text": prompt})
	reply, err := post(c.baseURL+"/v1/messages", map[string]string{"x-api-key": c.key, "anthropic-version": "2023-06-01"}, object{
		"model": c.model, "max_tokens": maxTokens + replyHeadroom, "system": system,
		"messages": []object{{"role": "user", "content": content}},
	}, llmTimeout)
	if err != nil {
		return "", err
	}
	var text strings.Builder
	for _, part := range reply.Get("content").Items() {
		if part.Get("type").Text("") == "text" {
			text.WriteString(part.Get("text").Text(""))
		}
	}
	return text.String(), nil
}

// geminiClient calls Google's Gemini API (generateContent, https://ai.google.dev/api/generate-content).
type geminiClient struct{ key, model, baseURL string }

func (c *geminiClient) Model() string { return c.model }

func (c *geminiClient) Complete(system, prompt string, image []byte, maxTokens int) (string, error) {
	var parts []object
	if image != nil {
		parts = append(parts, object{"inlineData": object{"mimeType": "image/png", "data": base64.StdEncoding.EncodeToString(image)}})
	}
	parts = append(parts, object{"text": prompt})
	reply, err := post(c.baseURL+"/v1beta/models/"+c.model+":generateContent", map[string]string{"x-goog-api-key": c.key}, object{
		"systemInstruction": object{"parts": []object{{"text": system}}},
		"contents":          []object{{"role": "user", "parts": parts}},
		// shortcut: thinking tokens count against maxOutputTokens, so add fixed headroom; set thinkingConfig per model if replies still come back cut off
		"generationConfig": object{"maxOutputTokens": maxTokens + thinkingReserve},
	}, llmTimeout)
	if err != nil {
		return "", err
	}
	candidate := reply.Get("candidates", "0")
	var text strings.Builder
	for _, part := range candidate.Get("content", "parts").Items() {
		if !part.Get("thought").Bool(false) {
			text.WriteString(part.Get("text").Text(""))
		}
	}
	// An empty reply would otherwise surface as a confusing "no JSON" error further up.
	if strings.TrimSpace(text.String()) == "" {
		return "", errorf("Gemini returned no text (finishReason=%s)", candidate.Get("finishReason").Text("none"))
	}
	return text.String(), nil
}
