package server

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/joe-p/model-proxy/internal/config"
	"github.com/joe-p/model-proxy/internal/openroutercompat"
	"github.com/joe-p/model-proxy/internal/pricing"
	"github.com/joe-p/model-proxy/internal/provider"
)

// openRouterClientFields are OpenRouter request fields that would bypass the
// alias registry or add paid features. They are dropped and logged.
var openRouterClientFields = []string{"models", "route", "plugins", "transforms"}

// maxUpstreamErrorBytes bounds how much of an upstream error body is buffered
// before it is rewritten into the OpenRouter error envelope.
const maxUpstreamErrorBytes = 1 << 20

// upstreamErrorDetailLimit caps the access-log text sampled from an upstream
// error body.
const upstreamErrorDetailLimit = 300

// tolerateOpenRouterFields drops OpenRouter-only request fields that would
// bypass the alias registry or add paid features, recording them for the access
// log.
func tolerateOpenRouterFields(lr *requestLog, fields map[string]json.RawMessage) {
	var dropped []string
	for _, field := range openRouterClientFields {
		if _, exists := fields[field]; !exists {
			continue
		}
		delete(fields, field)
		dropped = append(dropped, field)
	}
	if len(dropped) > 0 {
		lr.droppedFields = dropped
	}
}

// writeUpstreamError rewrites an upstream error response into OpenRouter's error
// envelope. The upstream status is preserved. The upstream message is recorded
// on the access log so a failed request names its reason, not just the code.
func writeUpstreamError(w http.ResponseWriter, lr *requestLog, resp *http.Response, providerName string) error {
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxUpstreamErrorBytes))
	if err != nil {
		return err
	}
	if lr != nil {
		lr.errorDetail = upstreamErrorDetail(body)
	}
	w.Header().Del("Content-Length")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(resp.StatusCode)
	_, err = w.Write(openroutercompat.NormalizeError(body, providerName, resp.StatusCode))
	return err
}

// upstreamErrorDetail renders an upstream error body as a short single-line
// access-log message.
func upstreamErrorDetail(body []byte) string {
	message := strings.Join(strings.Fields(openroutercompat.ErrorMessage(body)), " ")
	if len(message) > upstreamErrorDetailLimit {
		message = message[:upstreamErrorDetailLimit] + "..."
	}
	return message
}

// modelsPayload renders the model list in OpenRouter's shape.
func (s *Server) modelsPayload(ctx context.Context, st *state, entries []modelEntry) any {
	return s.openRouterModelList(ctx, st, entries, s.startedAt.Unix())
}

// modelEntry is one model id the proxy exposes, with the metadata needed to
// describe it.
type modelEntry struct {
	ID            string
	Name          string
	Provider      string
	Upstream      string
	Passthrough   bool
	ExtraBody     map[string]json.RawMessage
	Pricing       *config.ModelPricing
	UpstreamModel *provider.ModelEntry
}

// modelEntries returns every model id an authenticated key may use: configured
// aliases plus ids discovered from passthrough providers, exposed as
// "<provider>/<id>". Aliases win on conflict.
func (s *Server) modelEntries(ctx context.Context, st *state, key *config.VirtualKey) []modelEntry {
	seen := make(map[string]struct{}, len(st.cfg.Models))
	entries := make([]modelEntry, 0, len(st.cfg.Models))

	for alias, model := range st.cfg.Models {
		if !st.cfg.ModelAllowed(key, alias) {
			continue
		}
		seen[alias] = struct{}{}
		entries = append(entries, modelEntry{
			ID:        alias,
			Name:      alias,
			Provider:  model.Provider,
			Upstream:  model.Upstream,
			ExtraBody: model.ExtraBody,
			Pricing:   model.Pricing,
		})
	}

	for _, providerName := range st.cfg.PassthroughProviderNames() {
		for _, discovered := range s.passthroughModels(ctx, st, providerName) {
			id := discovered.ID
			// Passthrough ids carry their provider as a prefix, matching the
			// shape of configured aliases and keeping ids from different
			// passthrough providers distinct.
			alias := providerName + "/" + id
			if _, exists := seen[alias]; exists {
				continue
			}
			// Policies may name the exposed id or its bare upstream id.
			if !st.cfg.ModelAllowed(key, alias) || !st.cfg.ModelAllowed(key, id) {
				continue
			}
			seen[alias] = struct{}{}
			metadata := discovered
			entries = append(entries, modelEntry{
				ID:            alias,
				Name:          alias,
				Provider:      providerName,
				Upstream:      id,
				Passthrough:   true,
				ExtraBody:     st.cfg.Providers[providerName].ExtraBody,
				UpstreamModel: &metadata,
			})
		}
	}

	sortModelEntries(entries)
	return entries
}

func sortModelEntries(entries []modelEntry) {
	for i := 1; i < len(entries); i++ {
		for j := i; j > 0 && entries[j].ID < entries[j-1].ID; j-- {
			entries[j], entries[j-1] = entries[j-1], entries[j]
		}
	}
}

type openRouterModel struct {
	ID                  string             `json:"id"`
	CanonicalSlug       string             `json:"canonical_slug"`
	Name                string             `json:"name"`
	Created             int64              `json:"created"`
	Description         string             `json:"description"`
	ContextLength       int64              `json:"context_length"`
	Architecture        openRouterArch     `json:"architecture"`
	Pricing             *openRouterPricing `json:"pricing,omitempty"`
	TopProvider         openRouterTopProv  `json:"top_provider"`
	SupportedParameters []string           `json:"supported_parameters"`
	DefaultParameters   map[string]any     `json:"default_parameters"`
}

type openRouterArch struct {
	Modality        string   `json:"modality"`
	InputModalities []string `json:"input_modalities"`
	OutputModality  []string `json:"output_modalities"`
	Tokenizer       string   `json:"tokenizer"`
}

type openRouterPricing struct {
	Prompt         string                    `json:"prompt"`
	Completion     string                    `json:"completion"`
	Request        string                    `json:"request"`
	Image          string                    `json:"image"`
	InputCacheRead string                    `json:"input_cache_read,omitempty"`
	Overrides      []openRouterPriceOverride `json:"overrides,omitempty"`
}

type openRouterPriceOverride struct {
	MinPromptTokens int64  `json:"min_prompt_tokens"`
	Prompt          string `json:"prompt"`
	Completion      string `json:"completion"`
	InputCacheRead  string `json:"input_cache_read,omitempty"`
}

type openRouterTopProv struct {
	ContextLength       int64 `json:"context_length"`
	MaxCompletionTokens int64 `json:"max_completion_tokens"`
	IsModerated         bool  `json:"is_moderated"`
}

// openRouterModelList renders the entries as an OpenRouter /models payload.
// Metadata comes from the pricing catalog, with explicit config pricing winning.
// OpenRouter models additionally use the smallest output limit among the
// endpoints a request may route to.
func (s *Server) openRouterModelList(ctx context.Context, st *state, entries []modelEntry, created int64) map[string]any {
	catalog, _ := st.pricing.(modelCatalog)
	endpointLimits := s.openRouterEndpointLimits(ctx, st, entries)

	data := make([]openRouterModel, 0, len(entries))
	for _, entry := range entries {
		providerCfg := st.cfg.Providers[entry.Provider]

		var info pricing.ModelInfo
		var known bool
		if catalog != nil && providerCfg.PricingProvider != "" {
			info, known = catalog.LookupModel(providerCfg.PricingProvider, entry.Upstream)
		}
		if !known && entry.UpstreamModel != nil {
			if upstreamInfo, ok := modelInfoFromUpstream(*entry.UpstreamModel); ok {
				info = upstreamInfo
				known = true
			}
		}

		inputModalities := normalizeModalities(info.InputModalities, known, info.Attachment)
		outputModalities := normalizeOutputModalities(info.OutputModalities)

		maxOutputTokens := info.MaxOutputTokens
		if limit, ok := endpointLimits[entry.ID]; ok {
			maxOutputTokens = limit
		}

		model := openRouterModel{
			ID:            entry.ID,
			CanonicalSlug: entry.ID,
			Name:          entry.Name,
			Created:       created,
			Description:   "",
			ContextLength: info.ContextLength,
			Architecture: openRouterArch{
				Modality:        modalityString(inputModalities, outputModalities),
				InputModalities: inputModalities,
				OutputModality:  outputModalities,
				Tokenizer:       "Other",
			},
			TopProvider: openRouterTopProv{
				ContextLength:       info.ContextLength,
				MaxCompletionTokens: maxOutputTokens,
				IsModerated:         false,
			},
			SupportedParameters: supportedParameters(providerCfg.Type, info, known),
			DefaultParameters:   map[string]any{},
		}

		// A subscription provider bills per plan, not per token, so its models
		// have no list price to advertise. Catalog rates are still used for the
		// access log's API-equivalent estimate.
		if providerCfg.BillingMode != "subscription" {
			if pricingBody := openRouterPricingFor(entry.Pricing, info, known); pricingBody != nil {
				model.Pricing = pricingBody
			}
		}
		data = append(data, model)
	}

	return map[string]any{"data": data, "total_count": len(data)}
}

// openRouterEndpointLimits looks up the conservative output limit for every
// OpenRouter-backed entry. Lookups run concurrently because an OpenRouter
// provider with passthrough models can expose a large catalog.
func (s *Server) openRouterEndpointLimits(ctx context.Context, st *state, entries []modelEntry) map[string]int64 {
	limits := make(map[string]int64)
	type result struct {
		id    string
		limit int64
	}

	results := make(chan result, len(entries))
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for _, entry := range entries {
		if st.cfg.Providers[entry.Provider].Type != "openrouter" {
			continue
		}
		wg.Add(1)
		go func(entry modelEntry) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			endpoints, ok := s.modelEndpoints(ctx, st, entry.Provider, entry.Upstream)
			if !ok {
				return
			}
			limit, ok := conservativeMaxCompletionTokens(endpoints, providerOrder(entry.ExtraBody))
			if !ok {
				return
			}
			results <- result{id: entry.ID, limit: limit}
		}(entry)
	}
	wg.Wait()
	close(results)
	for item := range results {
		limits[item.id] = item.limit
	}
	return limits
}

// providerOrder returns the requested provider slugs from extra_body. OpenRouter
// nests routing preferences under "provider"; the top-level form is accepted
// for older configurations.
func providerOrder(extra map[string]json.RawMessage) []string {
	if raw, ok := extra["provider"]; ok {
		var preferences struct {
			Order []string `json:"order"`
		}
		if err := json.Unmarshal(raw, &preferences); err == nil && len(preferences.Order) > 0 {
			return preferences.Order
		}
	}
	raw, ok := extra["order"]
	if !ok {
		return nil
	}
	var order []string
	if err := json.Unmarshal(raw, &order); err != nil {
		return nil
	}
	return order
}

// conservativeMaxCompletionTokens returns the smallest positive output limit
// among available endpoints. When order is non-empty, endpoints not named in it
// are ignored so the value reflects the providers the request may actually use.
func conservativeMaxCompletionTokens(endpoints []provider.Endpoint, order []string) (int64, bool) {
	allowed := make(map[string]struct{}, len(order))
	for _, slug := range order {
		slug = strings.ToLower(strings.TrimSpace(slug))
		if slug != "" {
			allowed[slug] = struct{}{}
		}
	}

	var limit int64
	found := false
	for _, endpoint := range endpoints {
		if endpoint.Status < 0 {
			continue
		}
		if len(allowed) > 0 {
			if _, ok := allowed[strings.ToLower(endpoint.Tag)]; !ok {
				continue
			}
		}
		if endpoint.MaxCompletionTokens == nil || *endpoint.MaxCompletionTokens <= 0 {
			continue
		}
		if !found || *endpoint.MaxCompletionTokens < limit {
			limit = *endpoint.MaxCompletionTokens
			found = true
		}
	}
	return limit, found
}

// openRouterPricingFor converts USD per million-token rates into OpenRouter's
// per-token strings. Config pricing wins over the catalog.
func openRouterPricingFor(modelPricing *config.ModelPricing, info pricing.ModelInfo, known bool) *openRouterPricing {
	if modelPricing != nil {
		prompt := modelPricing.InputPerMillion
		cached := prompt
		if modelPricing.CachedInputPerMillion != nil {
			cached = *modelPricing.CachedInputPerMillion
		}
		return &openRouterPricing{
			Prompt:         perToken(prompt),
			Completion:     perToken(modelPricing.OutputPerMillion),
			Request:        "0",
			Image:          "0",
			InputCacheRead: perToken(cached),
		}
	}
	if !known || len(info.RateTable) == 0 {
		return nil
	}

	base := info.RateTable[0].Rates
	pricingBody := &openRouterPricing{
		Prompt:         perToken(base.Input),
		Completion:     perToken(base.Output),
		Request:        "0",
		Image:          "0",
		InputCacheRead: perToken(base.CachedInput),
	}
	for _, tier := range info.RateTable[1:] {
		pricingBody.Overrides = append(pricingBody.Overrides, openRouterPriceOverride{
			MinPromptTokens: tier.MinPromptTokens,
			Prompt:          perToken(tier.Rates.Input),
			Completion:      perToken(tier.Rates.Output),
			InputCacheRead:  perToken(tier.Rates.CachedInput),
		})
	}
	return pricingBody
}

// modelInfoFromUpstream converts an upstream OpenRouter-shaped model entry into
// the catalog metadata shape. It reports false for a bare id so unknown models
// keep the permissive defaults instead of looking like known models with no
// capabilities.
func modelInfoFromUpstream(entry provider.ModelEntry) (pricing.ModelInfo, bool) {
	info := pricing.ModelInfo{
		ContextLength:    entry.ContextLength,
		MaxOutputTokens:  entry.MaxOutputTokens,
		InputModalities:  entry.InputModalities,
		OutputModalities: entry.OutputModalities,
		Reasoning:        entry.Reasoning,
	}
	if entry.ToolUse != nil {
		info.ToolCall = *entry.ToolUse
	} else if len(entry.SupportedParameters) > 0 {
		info.ToolCall = containsString(entry.SupportedParameters, "tools")
	} else {
		// Like an unknown catalog model, absence of a tool-use signal is not a
		// claim that tools are unsupported; most chat models accept them.
		info.ToolCall = true
	}
	if entry.Pricing != nil {
		input, inputOK := perTokenToPerMillion(entry.Pricing.Prompt)
		output, outputOK := perTokenToPerMillion(entry.Pricing.Completion)
		if inputOK && outputOK {
			rates := pricing.Rates{
				Input:       input,
				Output:      output,
				CachedInput: input,
				CacheWrite:  input,
			}
			if cached, ok := perTokenToPerMillion(entry.Pricing.InputCacheRead); ok {
				rates.CachedInput = cached
			}
			info.Rates = rates
			info.RateTable = []pricing.TierRate{{MinPromptTokens: 0, Rates: rates}}
		}
	}
	hasMetadata := info.ContextLength > 0 || info.MaxOutputTokens > 0 ||
		len(info.InputModalities) > 0 || len(info.OutputModalities) > 0 ||
		info.Reasoning || entry.ToolUse != nil || len(info.RateTable) > 0 ||
		len(entry.SupportedParameters) > 0
	return info, hasMetadata
}

func perTokenToPerMillion(value string) (float64, bool) {
	parsed, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
	if err != nil || math.IsNaN(parsed) || math.IsInf(parsed, 0) || parsed < 0 {
		return 0, false
	}
	return parsed * 1_000_000, true
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func perToken(perMillion float64) string {
	if perMillion <= 0 {
		return "0"
	}
	// Round to 12 decimal places so binary float noise (0.4/1e6) does not leak
	// into the per-token string OpenRouter clients parse.
	value := math.Round(perMillion/1_000_000*1e12) / 1e12
	if math.Abs(value) < 1e-15 {
		return "0"
	}
	return strconv.FormatFloat(value, 'f', -1, 64)
}

func normalizeModalities(modalities []string, known, attachment bool) []string {
	if len(modalities) == 0 {
		if !known {
			return []string{"text"}
		}
		if attachment {
			return []string{"text", "image", "file"}
		}
		return []string{"text"}
	}
	normalized := make([]string, 0, len(modalities))
	seen := make(map[string]struct{}, len(modalities))
	for _, modality := range modalities {
		switch modality {
		case "pdf":
			modality = "file"
		case "text", "image", "audio", "video", "file":
		default:
			continue
		}
		if _, exists := seen[modality]; exists {
			continue
		}
		seen[modality] = struct{}{}
		normalized = append(normalized, modality)
	}
	if len(normalized) == 0 {
		return []string{"text"}
	}
	return normalized
}

func normalizeOutputModalities(modalities []string) []string {
	if len(modalities) == 0 {
		return []string{"text"}
	}
	return append([]string(nil), modalities...)
}

func modalityString(input, output []string) string {
	return strings.Join(input, "+") + "->" + strings.Join(output, "+")
}

// supportedParameters reports the request parameters clients may send. Values
// are conservative: a parameter is claimed only when the catalog confirms it, or
// when it is part of the OpenAI-compatible surface every provider accepts.
func supportedParameters(providerType string, info pricing.ModelInfo, known bool) []string {
	parameters := []string{"max_tokens", "max_completion_tokens", "stream", "stop"}
	if !known || info.ToolCall {
		parameters = append(parameters, "tools", "tool_choice", "response_format", "structured_outputs")
	}
	if known && info.Reasoning {
		parameters = append(parameters, "reasoning", "include_reasoning", "reasoning_effort")
	}
	// Codex-style backends reject sampling parameters.
	if providerType != "codex" && providerType != "chatgpt" {
		parameters = append(parameters, "temperature", "top_p", "seed")
	}
	return parameters
}
