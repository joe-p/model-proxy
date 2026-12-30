// Package opencodego implements the OpenCode Go provider on top of the
// OpenAI-compatible transport. OpenCode Go requires a stable
// x-opencode-session header on every inference request, so the provider
// forwards a client-supplied session id when present and otherwise derives one
// from the start of the conversation.
package opencodego

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/joe-p/model-proxy/internal/provider"
	"github.com/joe-p/model-proxy/internal/provider/openaicompat"
)

const (
	// DefaultBaseURL is the OpenAI-compatible root of the Go subscription API.
	DefaultBaseURL = "https://opencode.ai/inference/go/openai/v1"

	// SessionHeader is the header OpenCode requires on Go inference requests.
	SessionHeader = "X-Opencode-Session"

	// DefaultUserAgent identifies model-proxy instead of a generic HTTP client.
	DefaultUserAgent = "model-proxy"
)

// Provider is an OpenCode Go transport. Chat Completions and Responses requests
// carry an x-opencode-session header.
type Provider struct {
	upstream *openaicompat.Provider
}

// New returns an OpenCode Go provider. An empty baseURL uses DefaultBaseURL.
func New(name, baseURL, apiKey string, dialTimeout, responseHeaderTimeout time.Duration, imagesPath string, extraHeaders ...map[string]string) (*Provider, error) {
	baseURL = strings.TrimSpace(baseURL)
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	usageURL, err := usageEndpoint(baseURL)
	if err != nil {
		return nil, err
	}
	headers := map[string]string{"User-Agent": DefaultUserAgent}
	for _, extra := range extraHeaders {
		for key, value := range extra {
			headers[key] = value
		}
	}
	upstream, err := openaicompat.New(openaicompat.Options{
		Name:                  name,
		BaseURL:               baseURL,
		APIKey:                apiKey,
		DialTimeout:           dialTimeout,
		ResponseHeaderTimeout: responseHeaderTimeout,
		ImagesPath:            imagesPath,
		UsageURL:              usageURL,
		Headers:               headers,
	})
	if err != nil {
		return nil, err
	}
	return &Provider{upstream: upstream}, nil
}

func (p *Provider) Name() string {
	return p.upstream.Name()
}

// ChatCompletions forwards a Chat Completions request with an
// x-opencode-session header.
func (p *Provider) ChatCompletions(ctx context.Context, req provider.Request) (*http.Response, error) {
	req = withSession(req)
	return p.upstream.ChatCompletions(ctx, req)
}

// Responses forwards a Responses request with an x-opencode-session header.
func (p *Provider) Responses(ctx context.Context, req provider.Request) (*http.Response, error) {
	req = withSession(req)
	return p.upstream.Responses(ctx, req)
}

// Images forwards image requests unchanged. OpenCode Go's image surface is
// provider-specific; keeping the method lets a misconfigured alias fail at the
// upstream instead of at the proxy.
func (p *Provider) Images(ctx context.Context, req provider.Request) (*http.Response, error) {
	return p.upstream.Images(ctx, req)
}

// ImagesEdit forwards multipart image edit requests.
func (p *Provider) ImagesEdit(ctx context.Context, req provider.Request) (*http.Response, error) {
	return p.upstream.ImagesEdit(ctx, req)
}

// Models lists the upstream model ids.
func (p *Provider) Models(ctx context.Context) ([]string, error) {
	return p.upstream.Models(ctx)
}

// ModelCatalog lists upstream models with metadata.
func (p *Provider) ModelCatalog(ctx context.Context) ([]provider.ModelEntry, error) {
	return p.upstream.ModelCatalog(ctx)
}

// Usage fetches the OpenCode Go subscription's rolling, weekly, and monthly
// usage meters. The raw upstream payload is returned unchanged.
func (p *Provider) Usage(ctx context.Context) (*http.Response, error) {
	return p.upstream.Usage(ctx)
}

// usageEndpoint derives the Go usage URL from the configured OpenAI-compatible
// base URL. The standard base URL is
// https://opencode.ai/inference/go/openai/v1, whose sibling usage endpoint is
// https://opencode.ai/inference/go/v1/usage.
func usageEndpoint(baseURL string) (string, error) {
	u, err := url.Parse(baseURL)
	if err != nil {
		return "", fmt.Errorf("parse OpenCode Go base URL: %w", err)
	}
	if u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("OpenCode Go base URL must include a scheme and host")
	}

	path := strings.TrimRight(u.Path, "/")
	switch {
	case strings.HasSuffix(path, "/openai/v1"):
		path = strings.TrimSuffix(path, "/openai/v1") + "/v1/usage"
	case strings.HasSuffix(path, "/v1"):
		path += "/usage"
	default:
		path += "/v1/usage"
	}
	u.Path = path
	u.RawQuery = ""
	u.Fragment = ""
	return u.String(), nil
}

func withSession(req provider.Request) provider.Request {
	headers := make(map[string]string, len(req.Headers)+1)
	for key, value := range req.Headers {
		headers[key] = value
	}
	headers[SessionHeader] = sessionID(req)
	req.Headers = headers
	return req
}

// sessionID returns the client's session header when valid, otherwise a stable
// id derived from the model and the start of the conversation. The derived id
// stays the same as turns are appended, so the upstream can keep routing and
// prompt caching affine to one backend.
func sessionID(req provider.Request) string {
	if id := sanitizeSessionID(req.SessionID); id != "" {
		return id
	}
	seed := conversationSeed(req.Body)
	if len(seed) == 0 {
		seed = bytes.TrimSpace(req.Body)
	}
	hash := sha256.New()
	hash.Write([]byte(req.UpstreamModel))
	hash.Write([]byte{0})
	hash.Write(seed)
	sum := hash.Sum(nil)
	return "ses_" + hex.EncodeToString(sum[:16])
}

func sanitizeSessionID(value string) string {
	value = strings.TrimSpace(value)
	if value == "" || len(value) > 256 {
		return ""
	}
	for i := 0; i < len(value); i++ {
		if value[i] < 0x21 || value[i] > 0x7e {
			return ""
		}
	}
	return value
}

// conversationSeed returns the stable prefix of a conversation: system or
// instruction fields plus messages up to and including the first user message.
// Later turns are appended after that prefix, so the seed does not change.
func conversationSeed(body []byte) []byte {
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(body, &payload); err != nil || payload == nil {
		return nil
	}

	for _, field := range []string{"messages", "input"} {
		raw, ok := payload[field]
		if !ok {
			continue
		}
		prefix := conversationPrefix(raw)
		if len(prefix) == 0 {
			continue
		}
		var seed bytes.Buffer
		for _, instructionField := range []string{"system", "instructions"} {
			value, ok := payload[instructionField]
			trimmed := bytes.TrimSpace(value)
			if !ok || len(trimmed) == 0 {
				continue
			}
			seed.WriteString(instructionField)
			seed.WriteByte(':')
			seed.Write(trimmed)
			seed.WriteByte('\n')
		}
		seed.Write(prefix)
		return seed.Bytes()
	}
	return nil
}

func conversationPrefix(raw json.RawMessage) []byte {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}
	if trimmed[0] != '[' {
		// Responses input can be a plain string.
		return trimmed
	}

	var items []json.RawMessage
	if err := json.Unmarshal(trimmed, &items); err != nil || len(items) == 0 {
		return nil
	}
	prefix := make([][]byte, 0, 2)
	foundUser := false
	for _, item := range items {
		prefix = append(prefix, bytes.TrimSpace(item))
		var meta struct {
			Role string `json:"role"`
			Type string `json:"type"`
		}
		_ = json.Unmarshal(item, &meta)
		role := meta.Role
		if role == "" {
			role = meta.Type
		}
		if role == "user" {
			foundUser = true
			break
		}
	}
	if !foundUser && len(prefix) > 1 {
		prefix = prefix[:1]
	}
	return bytes.Join(prefix, []byte{'\n'})
}
