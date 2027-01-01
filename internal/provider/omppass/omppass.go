// Package omppass implements the omp pass (Stencil Cloud) subscription
// provider on top of the OpenAI-compatible transport. The subscription uses a
// personal sk-omp-… API key or Stencil OAuth token as a bearer credential and
// serves Chat Completions, Responses, and model discovery under
// https://cloud.stencil.so/v1.
package omppass

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/joe-p/model-proxy/internal/provider"
	"github.com/joe-p/model-proxy/internal/provider/openaicompat"
)

const (
	// DefaultBaseURL is the OpenAI-compatible root of Stencil Cloud, the
	// service behind omp pass.
	DefaultBaseURL = "https://cloud.stencil.so/v1"

	// DefaultUserAgent identifies model-proxy instead of a generic HTTP client.
	DefaultUserAgent = "model-proxy"

	// ClientHeader is the optional attribution header Stencil Cloud reads. The
	// default identifies this proxy rather than impersonating an omp client.
	ClientHeader = "X-Stencil-Client"

	// DefaultClientHeader is the default value of ClientHeader.
	DefaultClientHeader = "model-proxy"
)

// Provider is an omp pass transport. Inference and model discovery use the
// OpenAI-compatible routes under the configured base URL, and Usage reads the
// subscription's plan and window gauges from /v1/usage.
type Provider struct {
	upstream *openaicompat.Provider
}

// New returns an omp pass provider. An empty baseURL uses DefaultBaseURL.
func New(name, baseURL, apiKey string, dialTimeout, responseHeaderTimeout time.Duration, imagesPath string, extraHeaders ...map[string]string) (*Provider, error) {
	baseURL = strings.TrimSpace(baseURL)
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	usageURL, err := usageEndpoint(baseURL)
	if err != nil {
		return nil, err
	}
	headers := map[string]string{
		"User-Agent": DefaultUserAgent,
		ClientHeader: DefaultClientHeader,
	}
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

// ChatCompletions forwards a Chat Completions request.
func (p *Provider) ChatCompletions(ctx context.Context, req provider.Request) (*http.Response, error) {
	return p.upstream.ChatCompletions(ctx, req)
}

// Responses forwards a Responses request.
func (p *Provider) Responses(ctx context.Context, req provider.Request) (*http.Response, error) {
	return p.upstream.Responses(ctx, req)
}

// Images forwards image generation requests.
func (p *Provider) Images(ctx context.Context, req provider.Request) (*http.Response, error) {
	return p.upstream.Images(ctx, req)
}

// ImagesEdit forwards multipart image edit requests.
func (p *Provider) ImagesEdit(ctx context.Context, req provider.Request) (*http.Response, error) {
	return p.upstream.ImagesEdit(ctx, req)
}

// Models lists the upstream model ids from Stencil Cloud's curated roster.
func (p *Provider) Models(ctx context.Context) ([]string, error) {
	return p.upstream.Models(ctx)
}

// ModelCatalog lists upstream models with metadata from the roster's context
// window, capabilities, and list prices.
func (p *Provider) ModelCatalog(ctx context.Context) ([]provider.ModelEntry, error) {
	return p.upstream.ModelCatalog(ctx)
}

// Usage fetches the omp pass subscription's plan, windows, and reset credits.
// The raw upstream payload is returned unchanged.
func (p *Provider) Usage(ctx context.Context) (*http.Response, error) {
	return p.upstream.Usage(ctx)
}

// usageEndpoint derives the Stencil Cloud usage URL from the configured base
// URL. The standard base URL is https://cloud.stencil.so/v1, whose sibling
// usage endpoint is https://cloud.stencil.so/v1/usage.
func usageEndpoint(baseURL string) (string, error) {
	u, err := url.Parse(baseURL)
	if err != nil {
		return "", fmt.Errorf("parse omp pass base URL: %w", err)
	}
	if u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("omp pass base URL must include a scheme and host")
	}

	path := strings.TrimRight(u.Path, "/")
	if strings.HasSuffix(path, "/v1") {
		path += "/usage"
	} else {
		path += "/v1/usage"
	}
	u.Path = path
	u.RawQuery = ""
	u.Fragment = ""
	return u.String(), nil
}
