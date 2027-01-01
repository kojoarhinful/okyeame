// Package connectors talks to third party services through the Fly.io
// Sprites connector gateway. The gateway holds provider keys and attaches them
// in transit, so no provider credential is stored on the Sprite and requests
// never carry an Authorization header.
package connectors

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

var ErrNotConnected = errors.New("connector is not connected")

type Connector struct {
	Provider       string
	ID             string
	GatewayBaseURL string
	UsageSnippet   string
}

type Gateway struct {
	mu       sync.Mutex
	cache    map[string]*Connector
	failed   map[string]time.Time
	client   *http.Client
	lookPath func(string) (string, error)
}

const failedLookupTTL = 20 * time.Second

func NewGateway() *Gateway {
	return &Gateway{
		cache:    map[string]*Connector{},
		failed:   map[string]time.Time{},
		client:   &http.Client{Timeout: 60 * time.Second},
		lookPath: exec.LookPath,
	}
}

func (g *Gateway) Resolve(ctx context.Context, provider string) (*Connector, error) {
	provider = strings.ToLower(strings.TrimSpace(provider))
	if provider == "" {
		return nil, errors.New("connector provider is empty")
	}
	g.mu.Lock()
	if c, ok := g.cache[provider]; ok {
		g.mu.Unlock()
		return c, nil
	}
	if until, ok := g.failed[provider]; ok && time.Now().Before(until) {
		g.mu.Unlock()
		return nil, fmt.Errorf("%w: attach the %s connector to this Sprite in the Fly.io dashboard", ErrNotConnected, provider)
	}
	g.mu.Unlock()

	c, err := g.discover(ctx, provider)
	if err != nil {
		g.mu.Lock()
		if g.failed == nil {
			g.failed = map[string]time.Time{}
		}
		g.failed[provider] = time.Now().Add(failedLookupTTL)
		g.mu.Unlock()
		return nil, err
	}
	g.mu.Lock()
	g.cache[provider] = c
	delete(g.failed, provider)
	g.mu.Unlock()
	return c, nil
}

func (g *Gateway) Connected(ctx context.Context, provider string) bool {
	if g == nil {
		return false
	}
	_, err := g.Resolve(ctx, provider)
	return err == nil
}

func (g *Gateway) discover(ctx context.Context, provider string) (*Connector, error) {
	upper := strings.ToUpper(strings.NewReplacer("-", "_").Replace(provider))
	if raw := strings.TrimSpace(os.Getenv("CONNECTOR_" + upper + "_GATEWAY_URL")); raw != "" {
		return &Connector{Provider: provider, ID: "env", GatewayBaseURL: strings.TrimRight(raw, "/")}, nil
	}
	if id := strings.TrimSpace(os.Getenv("CONNECTOR_" + upper + "_ID")); id != "" {
		return &Connector{Provider: provider, ID: id, GatewayBaseURL: DefaultGatewayBase() + "/" + provider + "/" + id}, nil
	}
	if c, err := g.findWithSpriteEnv(ctx, provider); err == nil && c != nil {
		return c, nil
	}
	if c, err := g.findWithList(ctx, provider); err == nil && c != nil {
		return c, nil
	}
	return nil, fmt.Errorf("%w: attach the %s connector to this Sprite in the Fly.io dashboard", ErrNotConnected, provider)
}

func DefaultGatewayBase() string {
	if v := strings.TrimSpace(os.Getenv("SPRITES_GATEWAY_BASE")); v != "" {
		return strings.TrimRight(v, "/")
	}
	if strings.EqualFold(strings.TrimSpace(os.Getenv("SPRITES_VERSION")), "1") {
		return "https://api.sprites.dev/v1/gateway"
	}
	return "http://sprite.internal/v1/gateway"
}

func (g *Gateway) findWithSpriteEnv(ctx context.Context, provider string) (*Connector, error) {
	if _, err := g.lookPath("sprite-env"); err != nil {
		return nil, err
	}
	callCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	out, err := exec.CommandContext(callCtx, "sprite-env", "connectors", "find", provider).Output()
	if err != nil {
		return nil, err
	}
	var doc struct {
		Match     string `json:"match"`
		Gateway   string `json:"gateway_base_url"`
		Connector *struct {
			ID             string `json:"id"`
			Provider       string `json:"provider"`
			GatewayBaseURL string `json:"gateway_base_url"`
			UsageSnippet   string `json:"usage_snippet"`
		} `json:"connector"`
	}
	if err := json.Unmarshal(out, &doc); err != nil {
		return nil, fmt.Errorf("could not read sprite-env output: %w", err)
	}
	base := strings.TrimSpace(doc.Gateway)
	id, usage := "", ""
	if doc.Connector != nil {
		if strings.TrimSpace(doc.Connector.GatewayBaseURL) != "" {
			base = strings.TrimSpace(doc.Connector.GatewayBaseURL)
		}
		id = doc.Connector.ID
		usage = doc.Connector.UsageSnippet
	}
	if base == "" {
		if doc.Match != "" && doc.Match != "connected" {
			return nil, fmt.Errorf("%s connector match is %q", provider, doc.Match)
		}
		return nil, errors.New("sprite-env did not return a gateway URL")
	}
	return &Connector{Provider: provider, ID: id, GatewayBaseURL: strings.TrimRight(base, "/"), UsageSnippet: usage}, nil
}

type GatewayList struct {
	Connections []GatewayConnection `json:"connections"`
	Restricted  []GatewayConnection `json:"restricted"`
	Available   []GatewayConnection `json:"available"`
}

type GatewayConnection struct {
	ID             string `json:"id"`
	Provider       string `json:"provider"`
	Name           string `json:"name"`
	GatewayBaseURL string `json:"gateway_base_url"`
	UsageSnippet   string `json:"usage_snippet"`
}

func (g *Gateway) findWithList(ctx context.Context, provider string) (*Connector, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, DefaultGatewayBase()+"/list", nil)
	if err != nil {
		return nil, err
	}
	resp, err := g.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("gateway list returned %s", resp.Status)
	}
	var list GatewayList
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&list); err != nil {
		return nil, err
	}
	for _, c := range list.Connections {
		if strings.EqualFold(c.Provider, provider) || strings.EqualFold(c.Name, provider) {
			if strings.TrimSpace(c.GatewayBaseURL) == "" {
				continue
			}
			return &Connector{Provider: provider, ID: c.ID, GatewayBaseURL: strings.TrimRight(c.GatewayBaseURL, "/"), UsageSnippet: c.UsageSnippet}, nil
		}
	}
	return nil, fmt.Errorf("%s is not in the gateway connections list", provider)
}

type Response struct {
	Status      int
	Header      http.Header
	Body        []byte
	ContentType string
}

// Do sends a request through the connector gateway and returns the response.
// It never sends an Authorization header unless the caller explicitly puts one
// in headers, which the connectors in this package never do for gateway calls.
func (g *Gateway) Do(ctx context.Context, provider, method, path, contentType string, body []byte, headers map[string]string) (*Response, error) {
	c, err := g.Resolve(ctx, provider)
	if err != nil {
		return nil, err
	}
	url := c.GatewayBaseURL + "/" + strings.TrimLeft(path, "/")
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, reader)
	if err != nil {
		return nil, err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := g.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 24<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("%s gateway returned %s: %s", provider, resp.Status, shortBody(raw))
	}
	return &Response{
		Status:      resp.StatusCode,
		Header:      resp.Header.Clone(),
		Body:        raw,
		ContentType: resp.Header.Get("Content-Type"),
	}, nil
}

func (g *Gateway) DoJSON(ctx context.Context, provider, method, path string, headers map[string]string, in, out any) error {
	var body []byte
	contentType := ""
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = raw
		contentType = "application/json"
	}
	if headers == nil {
		headers = map[string]string{}
	}
	if _, ok := headers["Accept"]; !ok {
		headers["Accept"] = "application/json"
	}
	resp, err := g.Do(ctx, provider, method, path, contentType, body, headers)
	if err != nil {
		return err
	}
	if out == nil || len(bytes.TrimSpace(resp.Body)) == 0 {
		return nil
	}
	if err := json.Unmarshal(resp.Body, out); err != nil {
		return fmt.Errorf("%s returned unexpected JSON: %w", provider, err)
	}
	return nil
}

func shortBody(b []byte) string {
	s := strings.Join(strings.Fields(string(b)), " ")
	if len(s) > 220 {
		s = strings.ToValidUTF8(s[:220], "") + "..."
	}
	return s
}
