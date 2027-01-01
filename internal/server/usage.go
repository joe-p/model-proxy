package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"

	"github.com/joe-p/model-proxy/internal/auth"
	"github.com/joe-p/model-proxy/internal/config"
	"github.com/joe-p/model-proxy/internal/provider"
)

// handleUsage proxies ChatGPT's subscription usage endpoint through a Codex
// provider. The upstream payload is returned unchanged so clients such as
// pi-openai-usage can parse the same response they get from ChatGPT directly.
func (s *Server) handleUsage(w http.ResponseWriter, r *http.Request) {
	s.handleSubscriptionUsage(w, r, isCodexProviderType, "codex")
}

// handleOpenCodeGoUsage proxies the OpenCode Go subscription usage endpoint
// through an opencode-go provider. The upstream payload is returned unchanged.
func (s *Server) handleOpenCodeGoUsage(w http.ResponseWriter, r *http.Request) {
	s.handleSubscriptionUsage(w, r, isOpenCodeGoProviderType, "opencode-go")
}

// handleOMPPassUsage proxies the omp pass (Stencil Cloud) subscription usage
// endpoint through an omp-pass provider. The upstream payload is returned
// unchanged.
func (s *Server) handleOMPPassUsage(w http.ResponseWriter, r *http.Request) {
	s.handleSubscriptionUsage(w, r, isOMPPassProviderType, "omp-pass")
}

// maxUnifiedUsageBodyBytes bounds the upstream usage payload buffered before
// it is wrapped in the unified response.
const maxUnifiedUsageBodyBytes = 1 << 20

type unifiedUsageResponse struct {
	Type  string          `json:"type"`
	Usage json.RawMessage `json:"usage"`
}

// handleUnifiedUsage serves subscription usage for the provider that owns the
// requested model. The response is {"type":"openai"|"opencode"|"omp","usage":...},
// where usage is the provider's usage payload: Codex's and omp pass's raw
// usage object, or the value of the OpenCode Go response's "usage" field.
func (s *Server) handleUnifiedUsage(w http.ResponseWriter, r *http.Request) {
	lr := logRecordFrom(r.Context())
	if r.Method != http.MethodGet {
		writeAPIError(w, lr, errMethodNotAllowed(http.MethodGet))
		return
	}

	st := stateFrom(r.Context())
	key, ok := auth.Authenticate(r, st.cfg.Auth.Enabled, st.cfg.Keys)
	if !ok {
		writeAPIError(w, lr, errInvalidAPIKey())
		return
	}
	logKey(lr, st.cfg, key)

	requestedModel := strings.TrimSpace(r.URL.Query().Get("model"))
	if requestedModel == "" {
		writeAPIError(w, lr, errInvalidRequest("Query parameter \"model\" is required"))
		return
	}

	model, resolveErr := resolveModel(st.cfg, key, requestedModel)
	if resolveErr != nil {
		writeAPIError(w, lr, resolveErr)
		return
	}

	providerName := model.Provider
	providerCfg, exists := st.cfg.Providers[providerName]
	if !exists {
		lr.errorDetail = fmt.Sprintf("provider %q is not available", providerName)
		writeAPIError(w, lr, errInternal())
		return
	}
	usageType, ok := usageTypeForProvider(providerCfg)
	if !ok {
		writeAPIError(w, lr, errInvalidRequest(fmt.Sprintf("Provider %q does not expose usage", providerName)))
		return
	}

	prov, exists := st.providers[providerName]
	if !exists {
		lr.errorDetail = fmt.Sprintf("provider %q is not available", providerName)
		writeAPIError(w, lr, errInternal())
		return
	}

	lr.alias = model.Alias
	lr.provider = providerName
	lr.billingMode = providerCfg.BillingMode
	lr.upstream = model.Upstream
	lr.passthrough = model.Passthrough

	resp, ok := fetchUsageResponse(w, r, lr, providerName, prov)
	if !ok {
		return
	}
	defer resp.Body.Close()

	copyResponseHeaders(w.Header(), resp.Header)
	w.Header().Set(requestIDHeader, lr.requestID)

	if resp.StatusCode >= 400 {
		writeUsageUpstreamError(w, r, lr, resp, providerName)
		return
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxUnifiedUsageBodyBytes+1))
	if err != nil {
		if r.Context().Err() != nil {
			lr.clientCanceled = true
			return
		}
		lr.errorDetail = err.Error()
		writeAPIError(w, lr, errUpstreamUnavailable())
		return
	}
	if len(body) > maxUnifiedUsageBodyBytes {
		lr.errorDetail = "upstream usage response too large"
		writeAPIError(w, lr, errUpstreamUnavailable())
		return
	}

	usage, err := unifiedUsagePayload(usageType, body)
	if err != nil {
		lr.errorDetail = err.Error()
		writeAPIError(w, lr, errUpstreamUnavailable())
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(resp.StatusCode)
	if err := json.NewEncoder(w).Encode(unifiedUsageResponse{Type: usageType, Usage: usage}); err != nil && r.Context().Err() == nil {
		lr.errorDetail = err.Error()
	}
	if r.Context().Err() != nil {
		lr.clientCanceled = true
	}
}

// unifiedUsagePayload extracts the usage object from an upstream payload.
// Codex's response is itself the usage object; OpenCode Go wraps it under a
// top-level "usage" field.
func unifiedUsagePayload(usageType string, body []byte) (json.RawMessage, error) {
	var raw json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("parse upstream usage response: %w", err)
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, errors.New("upstream usage response is empty")
	}

	if usageType != "opencode" {
		return raw, nil
	}

	var payload struct {
		Usage json.RawMessage `json:"usage"`
	}
	if err := json.Unmarshal(trimmed, &payload); err != nil {
		return nil, fmt.Errorf("parse upstream usage response: %w", err)
	}
	usage := bytes.TrimSpace(payload.Usage)
	if len(usage) == 0 || bytes.Equal(usage, []byte("null")) {
		return nil, errors.New("upstream usage response has no usage field")
	}
	return payload.Usage, nil
}

// fetchUsageResponse calls the provider's usage endpoint and writes the
// proxy-level error response for transport failures. Non-2xx upstream
// responses are returned to the caller for provider-specific handling.
func fetchUsageResponse(w http.ResponseWriter, r *http.Request, lr *requestLog, providerName string, prov provider.Provider) (*http.Response, bool) {
	usageProvider, ok := prov.(provider.UsageProvider)
	if !ok {
		lr.errorDetail = fmt.Sprintf("provider %q does not expose usage", providerName)
		writeAPIError(w, lr, errInternal())
		return nil, false
	}

	resp, err := usageProvider.Usage(r.Context())
	if err != nil {
		if r.Context().Err() != nil {
			lr.clientCanceled = true
			return nil, false
		}
		lr.errorDetail = err.Error()
		var providerErr *provider.Error
		if errors.As(err, &providerErr) && providerErr.Kind == provider.Timeout {
			writeAPIError(w, lr, errUpstreamTimeout())
		} else {
			writeAPIError(w, lr, errUpstreamUnavailable())
		}
		return nil, false
	}
	return resp, true
}

func writeUsageUpstreamError(w http.ResponseWriter, r *http.Request, lr *requestLog, resp *http.Response, providerName string) {
	lr.errorCode = "upstream_error"
	if err := writeUpstreamError(w, lr, resp, providerName); err != nil && r.Context().Err() == nil {
		lr.errorDetail = err.Error()
	}
	if r.Context().Err() != nil {
		lr.clientCanceled = true
	}
}

// usageTypeForProvider maps a provider type onto the unified usage response's
// type discriminator.
func usageTypeForProvider(providerCfg config.ProviderConfig) (string, bool) {
	switch providerType(providerCfg) {
	case "codex", "chatgpt":
		return "openai", true
	case "opencode-go", "opencode":
		return "opencode", true
	case "omp-pass", "omp", "stencil":
		return "omp", true
	default:
		return "", false
	}
}

func (s *Server) handleSubscriptionUsage(w http.ResponseWriter, r *http.Request, matches func(config.ProviderConfig) bool, providerKind string) {
	lr := logRecordFrom(r.Context())
	if r.Method != http.MethodGet {
		writeAPIError(w, lr, errMethodNotAllowed(http.MethodGet))
		return
	}

	st := stateFrom(r.Context())
	key, ok := auth.Authenticate(r, st.cfg.Auth.Enabled, st.cfg.Keys)
	if !ok {
		writeAPIError(w, lr, errInvalidAPIKey())
		return
	}
	logKey(lr, st.cfg, key)

	providerName, resolveErr := resolveUsageProvider(st.cfg, r.URL.Query().Get("provider"), matches, providerKind)
	if resolveErr != nil {
		writeAPIError(w, lr, resolveErr)
		return
	}

	prov, exists := st.providers[providerName]
	if !exists {
		lr.errorDetail = fmt.Sprintf("provider %q is not available", providerName)
		writeAPIError(w, lr, errInternal())
		return
	}

	lr.provider = providerName
	lr.billingMode = st.cfg.Providers[providerName].BillingMode

	resp, ok := fetchUsageResponse(w, r, lr, providerName, prov)
	if !ok {
		return
	}
	defer resp.Body.Close()

	copyResponseHeaders(w.Header(), resp.Header)
	w.Header().Set(requestIDHeader, lr.requestID)
	if w.Header().Get("Content-Type") == "" {
		w.Header().Set("Content-Type", "application/json")
	}

	if resp.StatusCode >= 400 {
		writeUsageUpstreamError(w, r, lr, resp, providerName)
		return
	}

	w.WriteHeader(resp.StatusCode)
	if _, err := io.Copy(w, resp.Body); err != nil && r.Context().Err() == nil {
		lr.errorDetail = err.Error()
	}
	if r.Context().Err() != nil {
		lr.clientCanceled = true
	}
}

// resolveUsageProvider chooses the provider that serves a usage request. A
// single configured provider of the requested kind is used automatically; when
// several are configured, the caller must disambiguate with ?provider=<name>.
func resolveUsageProvider(cfg *config.Config, requested string, matches func(config.ProviderConfig) bool, providerKind string) (string, *apiError) {
	names := make([]string, 0, len(cfg.Providers))
	for name, providerCfg := range cfg.Providers {
		if matches(providerCfg) {
			names = append(names, name)
		}
	}
	sort.Strings(names)

	if requested = strings.TrimSpace(requested); requested != "" {
		providerCfg, exists := cfg.Providers[requested]
		if !exists || !matches(providerCfg) {
			return "", errInvalidRequest(fmt.Sprintf("Provider %q is not a %s provider", requested, providerKind))
		}
		return requested, nil
	}

	switch len(names) {
	case 0:
		return "", errInvalidRequest(fmt.Sprintf("Usage is only available when a %s provider is configured", providerKind))
	case 1:
		return names[0], nil
	default:
		return "", errInvalidRequest(fmt.Sprintf(
			"More than one %s provider is configured (%s); specify ?provider=<name>",
			providerKind, strings.Join(names, ", "),
		))
	}
}

func providerType(providerCfg config.ProviderConfig) string {
	providerType := providerCfg.Type
	if providerType == "" {
		providerType = providerCfg.Name
	}
	return providerType
}

func isCodexProviderType(providerCfg config.ProviderConfig) bool {
	return providerType(providerCfg) == "codex" || providerType(providerCfg) == "chatgpt"
}

func isOpenCodeGoProviderType(providerCfg config.ProviderConfig) bool {
	kind := providerType(providerCfg)
	return kind == "opencode-go" || kind == "opencode"
}

func isOMPPassProviderType(providerCfg config.ProviderConfig) bool {
	kind := providerType(providerCfg)
	return kind == "omp-pass" || kind == "omp" || kind == "stencil"
}
