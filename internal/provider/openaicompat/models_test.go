package openaicompat_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/joe-p/model-proxy/internal/provider/openaicompat"
)

func newProvider(t *testing.T, opts openaicompat.Options) *openaicompat.Provider {
	t.Helper()
	if opts.Name == "" {
		opts.Name = "test"
	}
	if opts.APIKey == "" {
		opts.APIKey = "upstream-key"
	}
	if opts.DialTimeout == 0 {
		opts.DialTimeout = time.Second
	}
	if opts.ResponseHeaderTimeout == 0 {
		opts.ResponseHeaderTimeout = time.Second
	}
	p, err := openaicompat.New(opts)
	if err != nil {
		t.Fatalf("new provider: %v", err)
	}
	return p
}

func TestModelCatalogParsesOpenRouterMetadata(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{
			"id":"zerosignal/Model-A",
			"context_length":65536,
			"architecture":{"input_modalities":["text","image"],"output_modalities":["text"]},
			"pricing":{"prompt":"0.000001","completion":"0.000002","input_cache_read":"0.0000001"},
			"top_provider":{"context_length":65536,"max_completion_tokens":8192},
			"reasoning":{"supported":true},
			"tool_use":true
		}]}`))
	}))
	defer upstream.Close()

	p := newProvider(t, openaicompat.Options{BaseURL: upstream.URL + "/v1"})
	entries, err := p.ModelCatalog(context.Background())
	if err != nil {
		t.Fatalf("ModelCatalog: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("entries = %+v, want 1", entries)
	}
	got := entries[0]
	if got.ID != "zerosignal/Model-A" || got.ContextLength != 65536 || got.MaxOutputTokens != 8192 {
		t.Fatalf("entry identity/sizing = %+v", got)
	}
	if got.Pricing == nil || got.Pricing.Prompt != "0.000001" || got.Pricing.Completion != "0.000002" || got.Pricing.InputCacheRead != "0.0000001" {
		t.Fatalf("entry pricing = %+v", got.Pricing)
	}
	if len(got.InputModalities) != 2 || len(got.OutputModalities) != 1 {
		t.Fatalf("entry modalities = %+v", got)
	}
	if !got.Reasoning || got.ToolUse == nil || !*got.ToolUse {
		t.Fatalf("entry capabilities = %+v", got)
	}
}

func TestModelsParsesOpenAIShape(t *testing.T) {
	var gotPath, gotAuth string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.RequestURI()
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"openai/gpt-4o-mini"},{"id":"anthropic/claude-sonnet-4"},{"id":"openai/gpt-4o-mini"}]}`))
	}))
	defer upstream.Close()

	p := newProvider(t, openaicompat.Options{BaseURL: upstream.URL + "/v1"})
	ids, err := p.Models(context.Background())
	if err != nil {
		t.Fatalf("Models: %v", err)
	}
	if gotPath != "/v1/models" {
		t.Fatalf("path = %q", gotPath)
	}
	if gotAuth != "Bearer upstream-key" {
		t.Fatalf("authorization = %q", gotAuth)
	}
	want := []string{"openai/gpt-4o-mini", "anthropic/claude-sonnet-4"}
	if len(ids) != len(want) || ids[0] != want[0] || ids[1] != want[1] {
		t.Fatalf("ids = %v, want %v", ids, want)
	}
}

func TestModelEndpointsParsesOpenRouterShape(t *testing.T) {
	var gotPath, gotAuth string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.RequestURI()
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"endpoints":[
			{"tag":"wafer/mxfp4","provider_name":"Wafer","max_completion_tokens":943718,"status":0},
			{"tag":"disabled","provider_name":"Disabled","max_completion_tokens":null,"status":-2}
		]}}`))
	}))
	defer upstream.Close()

	p := newProvider(t, openaicompat.Options{BaseURL: upstream.URL + "/v1"})
	endpoints, err := p.ModelEndpoints(context.Background(), "deepseek/deepseek-v4.1-flash-1017")
	if err != nil {
		t.Fatalf("ModelEndpoints: %v", err)
	}
	if gotPath != "/v1/models/deepseek/deepseek-v4.1-flash-1017/endpoints" {
		t.Fatalf("path = %q", gotPath)
	}
	if gotAuth != "Bearer upstream-key" {
		t.Fatalf("authorization = %q", gotAuth)
	}
	if len(endpoints) != 2 {
		t.Fatalf("endpoints = %+v", endpoints)
	}
	first := endpoints[0]
	if first.Tag != "wafer/mxfp4" || first.ProviderName != "Wafer" || first.MaxCompletionTokens == nil || *first.MaxCompletionTokens != 943718 {
		t.Fatalf("first endpoint = %+v", first)
	}
	if endpoints[1].MaxCompletionTokens != nil || endpoints[1].Status != -2 {
		t.Fatalf("second endpoint = %+v", endpoints[1])
	}
}

func TestModelsParsesCodexShapeWithQuery(t *testing.T) {
	var gotPath string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.RequestURI()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"models":[{"slug":"gpt-5.6-sol"},{"slug":"gpt-5.6-terra"},{"slug":""}]}`))
	}))
	defer upstream.Close()

	p := newProvider(t, openaicompat.Options{
		BaseURL:     upstream.URL + "/backend-api/codex",
		ModelsQuery: "client_version=0.167.0",
		Headers:     map[string]string{"originator": "codex_cli_rs"},
	})
	ids, err := p.Models(context.Background())
	if err != nil {
		t.Fatalf("Models: %v", err)
	}
	if gotPath != "/backend-api/codex/models?client_version=0.167.0" {
		t.Fatalf("path = %q", gotPath)
	}
	want := []string{"gpt-5.6-sol", "gpt-5.6-terra"}
	if len(ids) != len(want) || ids[0] != want[0] || ids[1] != want[1] {
		t.Fatalf("ids = %v, want %v", ids, want)
	}
}

func TestModelsReportsUpstreamStatusAndBadBody(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bad/models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`not json`))
		default:
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"nope"}}`))
		}
	}))
	defer upstream.Close()

	unauthorized := newProvider(t, openaicompat.Options{BaseURL: upstream.URL + "/denied"})
	if _, err := unauthorized.Models(context.Background()); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("expected status error, got %v", err)
	}

	bad := newProvider(t, openaicompat.Options{BaseURL: upstream.URL + "/bad"})
	if _, err := bad.Models(context.Background()); err == nil || !strings.Contains(err.Error(), "parse") {
		t.Fatalf("expected parse error, got %v", err)
	}
}

func TestModelsUsesTokenSourceCredentials(t *testing.T) {
	var gotAuth, gotAccount string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotAccount = r.Header.Get("ChatGPT-Account-Id")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"models":[{"slug":"gpt-5.6-sol"}]}`))
	}))
	defer upstream.Close()

	p := newProvider(t, openaicompat.Options{
		BaseURL:     upstream.URL,
		TokenSource: staticToken{token: "access-token", account: "account-id"},
	})
	if _, err := p.Models(context.Background()); err != nil {
		t.Fatalf("Models: %v", err)
	}
	if gotAuth != "Bearer access-token" {
		t.Fatalf("authorization = %q", gotAuth)
	}
	if gotAccount != "account-id" {
		t.Fatalf("account header = %q", gotAccount)
	}
}

type staticToken struct{ token, account string }

func (s staticToken) Token(context.Context) (string, string, error) {
	return s.token, s.account, nil
}
