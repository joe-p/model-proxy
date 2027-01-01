// Package openaicompat implements the OpenAI-compatible chat completions
// transport shared by providers such as OpenRouter and Private AI Gateway.
package openaicompat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/joe-p/model-proxy/internal/provider"
)

// DefaultPath is appended to the configured base URL for chat requests.
const DefaultPath = "/chat/completions"

// DefaultResponsesPath is appended to the configured base URL for Responses
// API requests.
const DefaultResponsesPath = "/responses"

// DefaultModelsPath is appended to the configured base URL for model listing.
const DefaultModelsPath = "/models"

// DefaultImagesPath is appended to the configured base URL for image
// generation. Some APIs use a different path, such as OpenRouter's
// "/images", so it is configurable per provider.
const DefaultImagesPath = "/images/generations"

// DefaultImagesEditPath is appended to the configured base URL for multipart
// image edit requests.
const DefaultImagesEditPath = "/images/edits"

// maxModelsBodyBytes caps how much of a model listing response is read.
const maxModelsBodyBytes = 4 << 20

// TokenSource resolves a per-request upstream credential. Implementations such
// as the Codex authenticator read and refresh credentials from disk.
type TokenSource interface {
	Token(ctx context.Context) (accessToken, accountID string, err error)
}

// Options configures an OpenAI-compatible provider.
type Options struct {
	Name                  string
	BaseURL               string
	APIKey                string
	DialTimeout           time.Duration
	ResponseHeaderTimeout time.Duration

	// TokenSource supplies a dynamic credential instead of APIKey. When set,
	// it takes precedence over APIKey.
	TokenSource TokenSource

	// Path is appended to BaseURL for chat completions. DefaultPath is used
	// when empty.
	Path string

	// ResponsesPath is appended to BaseURL for Responses API calls.
	// DefaultResponsesPath is used when empty.
	ResponsesPath string

	// ModelsPath is appended to BaseURL for model listing. DefaultModelsPath is
	// used when empty.
	ModelsPath string

	// ImagesPath is appended to BaseURL for image generation requests.
	// DefaultImagesPath is used when empty.
	ImagesPath string

	// ModelsQuery is an optional raw query appended to the model listing URL,
	// such as Codex's required client_version parameter.
	ModelsQuery string

	// UsageURL is an absolute URL for subscription usage queries. It is
	// optional and only used by providers that expose a usage endpoint.
	UsageURL string

	// Headers are additional request headers, such as OpenRouter's
	// attribution headers. They are set after the standard headers.
	Headers map[string]string
}

type Provider struct {
	name          string
	baseURL       string
	path          string
	responsesPath string
	imagesPath    string
	modelsPath    string
	modelsQuery   string
	usageURL      string
	apiKey        string
	tokenSource   TokenSource
	headers       http.Header
	client        *http.Client
}

func New(opts Options) (*Provider, error) {
	if opts.Name == "" {
		return nil, fmt.Errorf("provider name must not be empty")
	}
	if opts.BaseURL == "" {
		return nil, fmt.Errorf("provider base URL must not be empty")
	}
	if opts.APIKey == "" && opts.TokenSource == nil {
		return nil, fmt.Errorf("provider API key or token source must not be empty")
	}
	if opts.DialTimeout <= 0 {
		return nil, fmt.Errorf("provider dial timeout must be positive")
	}
	if opts.ResponseHeaderTimeout <= 0 {
		return nil, fmt.Errorf("provider response header timeout must be positive")
	}

	path := normalizePath(opts.Path, DefaultPath)
	responsesPath := normalizePath(opts.ResponsesPath, DefaultResponsesPath)
	imagesPath := normalizePath(opts.ImagesPath, DefaultImagesPath)
	modelsPath := normalizePath(opts.ModelsPath, DefaultModelsPath)

	headers := make(http.Header, len(opts.Headers))
	for key, value := range opts.Headers {
		headers.Set(key, value)
	}

	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: opts.DialTimeout, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   opts.DialTimeout,
		ResponseHeaderTimeout: opts.ResponseHeaderTimeout,
		DisableCompression:    true,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   20,
		IdleConnTimeout:       90 * time.Second,
	}

	return &Provider{
		name:          opts.Name,
		baseURL:       strings.TrimRight(opts.BaseURL, "/"),
		path:          path,
		responsesPath: responsesPath,
		imagesPath:    imagesPath,
		modelsPath:    modelsPath,
		modelsQuery:   strings.TrimPrefix(strings.TrimSpace(opts.ModelsQuery), "?"),
		usageURL:      strings.TrimSpace(opts.UsageURL),
		apiKey:        opts.APIKey,
		tokenSource:   opts.TokenSource,
		headers:       headers,
		client: &http.Client{
			Transport: transport,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}, nil
}

func normalizePath(path, fallback string) string {
	if path == "" {
		path = fallback
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return path
}

func (p *Provider) Name() string {
	return p.name
}

func (p *Provider) ChatCompletions(ctx context.Context, req provider.Request) (*http.Response, error) {
	return p.do(ctx, p.path, req)
}

func (p *Provider) Responses(ctx context.Context, req provider.Request) (*http.Response, error) {
	return p.do(ctx, p.responsesPath, req)
}

// Images sends an OpenAI-compatible image generation request. The upstream
// response is returned unmodified; image payloads are opaque to the proxy.
func (p *Provider) Images(ctx context.Context, req provider.Request) (*http.Response, error) {
	return p.do(ctx, p.imagesPath, req)
}

// ImagesEdit sends an OpenAI-compatible multipart image edit request. The
// server supplies a body whose Content-Type carries the multipart boundary.
func (p *Provider) ImagesEdit(ctx context.Context, req provider.Request) (*http.Response, error) {
	return p.do(ctx, DefaultImagesEditPath, req)
}

// Usage fetches subscription usage from the configured usage URL. The upstream
// response is returned unmodified; the server decides how to expose it.
func (p *Provider) Usage(ctx context.Context) (*http.Response, error) {
	if p.usageURL == "" {
		return nil, &provider.Error{Kind: provider.Unavailable, Err: errors.New("usage endpoint is not configured")}
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, p.usageURL, nil)
	if err != nil {
		return nil, &provider.Error{Kind: provider.Unavailable, Err: err}
	}
	httpReq.Header.Set("Accept", "application/json")
	if err := p.authorize(ctx, httpReq); err != nil {
		return nil, err
	}

	resp, err := p.client.Do(httpReq)
	if err != nil {
		if ctx.Err() != nil {
			return nil, err
		}
		kind := provider.Unavailable
		var netErr net.Error
		if errors.As(err, &netErr) && netErr.Timeout() || errors.Is(err, context.DeadlineExceeded) {
			kind = provider.Timeout
		}
		return nil, &provider.Error{Kind: kind, Err: err}
	}
	return resp, nil
}

func (p *Provider) do(ctx context.Context, path string, req provider.Request) (*http.Response, error) {
	endpoint := p.baseURL + path
	if req.Query != "" {
		endpoint += "?" + req.Query
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(req.Body))
	if err != nil {
		return nil, &provider.Error{Kind: provider.Unavailable, Err: err}
	}

	if err := p.authorize(ctx, httpReq); err != nil {
		return nil, err
	}

	contentType := req.ContentType
	if contentType == "" {
		contentType = "application/json"
	}
	httpReq.Header.Set("Content-Type", contentType)
	if req.Accept != "" {
		httpReq.Header.Set("Accept", req.Accept)
	} else if req.Stream {
		httpReq.Header.Set("Accept", "text/event-stream")
	} else {
		httpReq.Header.Set("Accept", "application/json")
	}
	if req.RequestID != "" {
		httpReq.Header.Set("X-Request-ID", req.RequestID)
	}
	for key, values := range p.headers {
		for _, value := range values {
			httpReq.Header.Set(key, value)
		}
	}
	for key, value := range req.Headers {
		if key == "" || value == "" {
			continue
		}
		httpReq.Header.Set(key, value)
	}

	resp, err := p.client.Do(httpReq)
	if err != nil {
		if ctx.Err() != nil {
			return nil, err
		}
		kind := provider.Unavailable
		var netErr net.Error
		if errors.As(err, &netErr) && netErr.Timeout() || errors.Is(err, context.DeadlineExceeded) {
			kind = provider.Timeout
		}
		return nil, &provider.Error{Kind: kind, Err: err}
	}
	return resp, nil
}

// authorize applies the provider credential to a request. Token sources are
// consulted per request so refreshed credentials are picked up immediately.
func (p *Provider) authorize(ctx context.Context, req *http.Request) error {
	token := p.apiKey
	if p.tokenSource != nil {
		var accountID string
		var err error
		token, accountID, err = p.tokenSource.Token(ctx)
		if err != nil {
			return &provider.Error{Kind: provider.Unavailable, Err: fmt.Errorf("resolve upstream credential: %w", err)}
		}
		if token == "" {
			return &provider.Error{Kind: provider.Unavailable, Err: errors.New("upstream credential is empty")}
		}
		if accountID != "" {
			req.Header.Set("ChatGPT-Account-Id", accountID)
		}
	}
	req.Header.Set("Authorization", "Bearer "+token)
	for key, values := range p.headers {
		for _, value := range values {
			req.Header.Set(key, value)
		}
	}
	return nil
}

// Models lists the upstream model ids. It understands both the OpenAI
// shape ({"data":[{"id":...}]}) and the Codex shape
// ({"models":[{"slug":...}]}), so a single implementation serves every
// provider.
func (p *Provider) Models(ctx context.Context) ([]string, error) {
	entries, err := p.ModelCatalog(ctx)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(entries))
	for _, entry := range entries {
		ids = append(ids, entry.ID)
	}
	return ids, nil
}

// ModelCatalog lists upstream models with any OpenRouter-shaped metadata they
// advertise. Callers that only need ids can use Models.
func (p *Provider) ModelCatalog(ctx context.Context) ([]provider.ModelEntry, error) {
	endpoint := p.baseURL + p.modelsPath
	if p.modelsQuery != "" {
		endpoint += "?" + p.modelsQuery
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, &provider.Error{Kind: provider.Unavailable, Err: err}
	}
	httpReq.Header.Set("Accept", "application/json")
	if err := p.authorize(ctx, httpReq); err != nil {
		return nil, err
	}

	resp, err := p.client.Do(httpReq)
	if err != nil {
		if ctx.Err() != nil {
			return nil, err
		}
		kind := provider.Unavailable
		var netErr net.Error
		if errors.As(err, &netErr) && netErr.Timeout() || errors.Is(err, context.DeadlineExceeded) {
			kind = provider.Timeout
		}
		return nil, &provider.Error{Kind: kind, Err: err}
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxModelsBodyBytes))
	if err != nil {
		return nil, &provider.Error{Kind: provider.Unavailable, Err: err}
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("upstream model listing returned %d: %s", resp.StatusCode, snippet(body))
	}

	entries, err := parseModelEntries(body)
	if err != nil {
		return nil, fmt.Errorf("parse upstream model listing: %w", err)
	}
	return entries, nil
}

// ModelEndpoints fetches the serving options for one model. OpenRouter exposes
// them as GET /models/<id>/endpoints with a {"data":{"endpoints":[...]}}
// envelope; other OpenAI-compatible providers return 404, which the server
// treats as "no endpoint metadata".
func (p *Provider) ModelEndpoints(ctx context.Context, modelID string) ([]provider.Endpoint, error) {
	modelID = strings.TrimSpace(modelID)
	if modelID == "" {
		return nil, errors.New("model id must not be empty")
	}
	endpoint := p.baseURL + p.modelsPath + "/" + escapeModelPath(modelID) + "/endpoints"

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, &provider.Error{Kind: provider.Unavailable, Err: err}
	}
	httpReq.Header.Set("Accept", "application/json")
	if err := p.authorize(ctx, httpReq); err != nil {
		return nil, err
	}

	resp, err := p.client.Do(httpReq)
	if err != nil {
		if ctx.Err() != nil {
			return nil, err
		}
		kind := provider.Unavailable
		var netErr net.Error
		if errors.As(err, &netErr) && netErr.Timeout() || errors.Is(err, context.DeadlineExceeded) {
			kind = provider.Timeout
		}
		return nil, &provider.Error{Kind: kind, Err: err}
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxModelsBodyBytes))
	if err != nil {
		return nil, &provider.Error{Kind: provider.Unavailable, Err: err}
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("upstream endpoints returned %d: %s", resp.StatusCode, snippet(body))
	}

	var payload struct {
		Data struct {
			Endpoints []struct {
				Tag                 string `json:"tag"`
				ProviderName        string `json:"provider_name"`
				MaxCompletionTokens *int64 `json:"max_completion_tokens"`
				Status              int    `json:"status"`
			} `json:"endpoints"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("parse upstream endpoints: %w", err)
	}

	endpoints := make([]provider.Endpoint, 0, len(payload.Data.Endpoints))
	for _, entry := range payload.Data.Endpoints {
		endpoints = append(endpoints, provider.Endpoint{
			Tag:                 entry.Tag,
			ProviderName:        entry.ProviderName,
			MaxCompletionTokens: entry.MaxCompletionTokens,
			Status:              entry.Status,
		})
	}
	return endpoints, nil
}

// escapeModelPath escapes each segment of a slash-separated model id while
// leaving the separators intact, matching the upstream route.
func escapeModelPath(modelID string) string {
	parts := strings.Split(modelID, "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	return strings.Join(parts, "/")
}

type rawModelEntry struct {
	ID            string `json:"id"`
	Slug          string `json:"slug"`
	ContextLength int64  `json:"context_length"`
	ContextWindow int64  `json:"contextWindow"`
	Available     *bool  `json:"available"`
	Architecture  *struct {
		InputModalities  []string `json:"input_modalities"`
		OutputModalities []string `json:"output_modalities"`
	} `json:"architecture"`
	TopProvider *struct {
		ContextLength       int64 `json:"context_length"`
		MaxCompletionTokens int64 `json:"max_completion_tokens"`
	} `json:"top_provider"`
	Pricing *struct {
		Prompt         json.RawMessage `json:"prompt"`
		Completion     json.RawMessage `json:"completion"`
		InputCacheRead json.RawMessage `json:"input_cache_read"`
	} `json:"pricing"`
	// ListPrice is Stencil Cloud's roster pricing, in USD per million tokens.
	ListPrice *struct {
		Input     json.RawMessage `json:"input"`
		Output    json.RawMessage `json:"output"`
		CacheRead json.RawMessage `json:"cacheRead"`
	} `json:"listPrice"`
	Reasoning           json.RawMessage `json:"reasoning"`
	ToolUse             *bool           `json:"tool_use"`
	SupportedParameters []string        `json:"supported_parameters"`
	// Capabilities is either OpenCode's capability object or Stencil Cloud's
	// string array such as ["streaming", "tools", "reasoning", "vision"].
	Capabilities json.RawMessage `json:"capabilities"`
	Limit        *struct {
		Context int64 `json:"context"`
		Output  int64 `json:"output"`
	} `json:"limit"`
	Modalities *struct {
		Input  []string `json:"input"`
		Output []string `json:"output"`
	} `json:"modalities"`
	MaxTokens       int64              `json:"maxTokens"`
	MaxOutputTokens int64              `json:"maxOutputTokens"`
	OutputTokens    int64              `json:"outputTokens"`
	MaxTokensSnake  int64              `json:"max_tokens"`
	MaxOutputSnake  int64              `json:"max_output_tokens"`
	Cost            *openCodeCostBlock `json:"cost"`
}

func parseModelEntries(body []byte) ([]provider.ModelEntry, error) {
	var payload struct {
		Data   []rawModelEntry `json:"data"`
		Models []rawModelEntry `json:"models"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, err
	}

	seen := make(map[string]struct{}, len(payload.Data)+len(payload.Models))
	entries := make([]provider.ModelEntry, 0, len(payload.Data)+len(payload.Models))
	add := func(raw rawModelEntry) {
		id := strings.TrimSpace(raw.ID)
		if id == "" {
			id = strings.TrimSpace(raw.Slug)
		}
		if id == "" {
			return
		}
		// Stencil Cloud marks models the plan cannot currently use; hide them
		// from discovery just like unavailable upstream models.
		if raw.Available != nil && !*raw.Available {
			return
		}
		if _, exists := seen[id]; exists {
			return
		}
		seen[id] = struct{}{}
		caps := parseModelCapabilities(raw.Capabilities)
		entry := provider.ModelEntry{
			ID:                  id,
			ContextLength:       raw.ContextLength,
			Reasoning:           parseReasoning(raw.Reasoning),
			ToolUse:             raw.ToolUse,
			SupportedParameters: raw.SupportedParameters,
		}
		if entry.ContextLength <= 0 && raw.ContextWindow > 0 {
			entry.ContextLength = raw.ContextWindow
		}
		if entry.ContextLength <= 0 && raw.TopProvider != nil {
			entry.ContextLength = raw.TopProvider.ContextLength
		}
		if raw.TopProvider != nil {
			entry.MaxOutputTokens = raw.TopProvider.MaxCompletionTokens
		}
		if raw.Architecture != nil {
			entry.InputModalities = raw.Architecture.InputModalities
			entry.OutputModalities = raw.Architecture.OutputModalities
		}
		if raw.Limit != nil {
			if entry.ContextLength <= 0 {
				entry.ContextLength = raw.Limit.Context
			}
			if entry.MaxOutputTokens <= 0 {
				entry.MaxOutputTokens = raw.Limit.Output
			}
		}
		if entry.MaxOutputTokens <= 0 {
			for _, value := range []int64{
				raw.MaxTokens,
				raw.MaxOutputTokens,
				raw.OutputTokens,
				raw.MaxTokensSnake,
				raw.MaxOutputSnake,
			} {
				if value > 0 {
					entry.MaxOutputTokens = value
					break
				}
			}
		}
		if raw.Modalities != nil {
			if len(entry.InputModalities) == 0 {
				entry.InputModalities = raw.Modalities.Input
			}
			if len(entry.OutputModalities) == 0 {
				entry.OutputModalities = raw.Modalities.Output
			}
		}
		if caps.object {
			if caps.reasoning {
				entry.Reasoning = true
			}
			if entry.ToolUse == nil && caps.tools != nil {
				entry.ToolUse = caps.tools
			}
		} else if caps.list {
			if caps.reasoning {
				entry.Reasoning = true
			}
			if entry.ToolUse == nil {
				supported := caps.hasTools
				entry.ToolUse = &supported
			}
			if len(entry.InputModalities) == 0 {
				entry.InputModalities = []string{"text"}
				if caps.hasVision {
					entry.InputModalities = append(entry.InputModalities, "image")
				}
				if caps.hasAudio {
					entry.InputModalities = append(entry.InputModalities, "audio")
				}
			}
			if len(entry.OutputModalities) == 0 {
				entry.OutputModalities = []string{"text"}
			}
		} else if caps.reasoning {
			entry.Reasoning = true
		}
		if raw.Pricing != nil {
			prompt := rawPricingValue(raw.Pricing.Prompt)
			completion := rawPricingValue(raw.Pricing.Completion)
			if prompt != "" || completion != "" {
				entry.Pricing = &provider.ModelPricing{
					Prompt:         prompt,
					Completion:     completion,
					InputCacheRead: rawPricingValue(raw.Pricing.InputCacheRead),
				}
			}
		}
		if entry.Pricing == nil {
			entry.Pricing = openCodeModelPricing(raw.Cost)
		}
		if entry.Pricing == nil && raw.ListPrice != nil {
			prompt := perMillionToPerToken(raw.ListPrice.Input)
			completion := perMillionToPerToken(raw.ListPrice.Output)
			if prompt != "" || completion != "" {
				entry.Pricing = &provider.ModelPricing{
					Prompt:         prompt,
					Completion:     completion,
					InputCacheRead: perMillionToPerToken(raw.ListPrice.CacheRead),
				}
			}
		}
		entries = append(entries, entry)
	}
	for _, raw := range payload.Data {
		add(raw)
	}
	for _, raw := range payload.Models {
		add(raw)
	}
	return entries, nil
}

type parsedCapabilities struct {
	object    bool
	list      bool
	tools     *bool
	hasTools  bool
	reasoning bool
	hasVision bool
	hasAudio  bool
}

func parseModelCapabilities(raw json.RawMessage) parsedCapabilities {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return parsedCapabilities{}
	}
	if trimmed[0] == '[' {
		var list []string
		if err := json.Unmarshal(trimmed, &list); err != nil {
			return parsedCapabilities{}
		}
		out := parsedCapabilities{list: true}
		for _, capability := range list {
			switch capability {
			case "tools":
				out.hasTools = true
			case "reasoning":
				out.reasoning = true
			case "vision":
				out.hasVision = true
			case "audio":
				out.hasAudio = true
			}
		}
		return out
	}
	var object struct {
		Tools *struct {
			Supported bool `json:"supported"`
		} `json:"tools"`
		Reasoning *struct {
			Supported bool `json:"supported"`
		} `json:"reasoning"`
	}
	if err := json.Unmarshal(trimmed, &object); err != nil {
		return parsedCapabilities{}
	}
	out := parsedCapabilities{object: true}
	if object.Tools != nil {
		supported := object.Tools.Supported
		out.tools = &supported
	}
	if object.Reasoning != nil && object.Reasoning.Supported {
		out.reasoning = true
	}
	return out
}

func rawPricingValue(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		return strings.TrimSpace(text)
	}
	var number json.Number
	if err := json.Unmarshal(raw, &number); err == nil {
		return number.String()
	}
	return ""
}

// openCodeCostBlock is the cost object in OpenCode's model listing, in USD
// per million tokens.
type openCodeCostBlock struct {
	Text *struct {
		Input *struct {
			Price json.RawMessage `json:"price"`
			Cache *struct {
				Read json.RawMessage `json:"read"`
			} `json:"cache"`
		} `json:"input"`
		Output *struct {
			Price json.RawMessage `json:"price"`
		} `json:"output"`
	} `json:"text"`
}

// openCodeModelPricing converts OpenCode's model-list cost block into the
// per-token strings the proxy uses for OpenRouter-shaped metadata.
func openCodeModelPricing(cost *openCodeCostBlock) *provider.ModelPricing {
	if cost == nil || cost.Text == nil {
		return nil
	}
	var prompt, completion, cached string
	if cost.Text.Input != nil {
		prompt = perMillionToPerToken(cost.Text.Input.Price)
		if cost.Text.Input.Cache != nil {
			cached = perMillionToPerToken(cost.Text.Input.Cache.Read)
		}
	}
	if cost.Text.Output != nil {
		completion = perMillionToPerToken(cost.Text.Output.Price)
	}
	if prompt == "" && completion == "" {
		return nil
	}
	return &provider.ModelPricing{
		Prompt:         prompt,
		Completion:     completion,
		InputCacheRead: cached,
	}
}

func perMillionToPerToken(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	value, ok := numericValue(raw)
	if !ok || value < 0 || math.IsNaN(value) || math.IsInf(value, 0) {
		return ""
	}
	converted := math.Round(value/1_000_000*1e12) / 1e12
	if converted == 0 {
		return "0"
	}
	return strconv.FormatFloat(converted, 'f', -1, 64)
}

func numericValue(raw json.RawMessage) (float64, bool) {
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		value, err := strconv.ParseFloat(strings.TrimSpace(text), 64)
		return value, err == nil
	}
	var number json.Number
	if err := json.Unmarshal(raw, &number); err == nil {
		value, err := strconv.ParseFloat(number.String(), 64)
		return value, err == nil
	}
	return 0, false
}

func parseReasoning(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var enabled bool
	if err := json.Unmarshal(raw, &enabled); err == nil {
		return enabled
	}
	var detail struct {
		Supported bool `json:"supported"`
	}
	if err := json.Unmarshal(raw, &detail); err == nil {
		return detail.Supported
	}
	return false
}

func snippet(body []byte) string {
	const maxSnippet = 200
	text := strings.TrimSpace(string(body))
	if len(text) > maxSnippet {
		text = text[:maxSnippet] + "..."
	}
	return text
}
