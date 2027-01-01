package connectors

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

type OpenRouter struct {
	gw     *Gateway
	client *http.Client
}

func NewOpenRouter(gw *Gateway) *OpenRouter {
	return &OpenRouter{
		gw:     gw,
		client: &http.Client{Timeout: 90 * time.Second},
	}
}

// Connected reports whether the OpenRouter connector is attached or a local
// OPENROUTER_API_KEY fallback is configured.
func (o *OpenRouter) Connected(ctx context.Context) bool {
	if o == nil {
		return false
	}
	if o.gw != nil && o.gw.Connected(ctx, "openrouter") {
		return true
	}
	return strings.TrimSpace(os.Getenv("OPENROUTER_API_KEY")) != ""
}

// Chat sends a single-turn completion. It prefers the Sprites OpenRouter
// connector; a local OPENROUTER_API_KEY is only used when no connector exists.
func (o *OpenRouter) Chat(ctx context.Context, system, user string, maxTokens int) (string, error) {
	if o == nil || o.gw == nil {
		return "", ErrNotConnected
	}
	url := ""
	headers := map[string]string{}
	model := envOr("OPENROUTER_MODEL", "google/gemini-3.5-flash")
	if c, err := o.gw.Resolve(ctx, "openrouter"); err == nil {
		url = openRouterURL(c.GatewayBaseURL)
	} else {
		key := strings.TrimSpace(os.Getenv("OPENROUTER_API_KEY"))
		if key == "" {
			return "", fmt.Errorf("%w: attach the OpenRouter connector or set OPENROUTER_API_KEY locally", ErrNotConnected)
		}
		url = openRouterURL(strings.TrimSpace(os.Getenv("OPENROUTER_BASE_URL")))
		headers["Authorization"] = "Bearer " + key
	}
	if maxTokens <= 0 {
		maxTokens = 900
	}
	payload := map[string]any{
		"model": model,
		"messages": []map[string]string{
			{"role": "system", "content": system},
			{"role": "user", "content": user},
		},
		"temperature": 0.15,
		"max_tokens":  maxTokens,
		// Keep reasoning short so the fixed answer budgets are spent on the reply.
		"reasoning": map[string]string{"effort": "minimal"},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	headers["Content-Type"] = "application/json"
	headers["Accept"] = "application/json"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := o.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("OpenRouter returned %s: %s", resp.Status, shortBody(body))
	}
	var out struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return "", fmt.Errorf("OpenRouter returned unexpected JSON: %w", err)
	}
	if len(out.Choices) == 0 {
		return "", fmt.Errorf("OpenRouter returned no answer")
	}
	if out.Choices[0].FinishReason == "length" {
		return "", fmt.Errorf("OpenRouter answer was cut off")
	}
	answer := strings.TrimSpace(out.Choices[0].Message.Content)
	if answer == "" {
		return "", fmt.Errorf("OpenRouter returned an empty answer")
	}
	return answer, nil
}

func openRouterURL(base string) string {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if base == "" {
		base = "https://openrouter.ai/api/v1"
	}
	if strings.Contains(base, "/v1/gateway/") {
		return base + "/v1/chat/completions"
	}
	if !strings.HasSuffix(base, "/api/v1") {
		base += "/api/v1"
	}
	return base + "/chat/completions"
}
