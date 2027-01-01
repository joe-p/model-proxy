package omppass_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/joe-p/model-proxy/internal/provider/omppass"
)

func TestUsageFetchesDerivedEndpoint(t *testing.T) {
	var gotPath, gotAuth, gotUserAgent, gotClient string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotUserAgent = r.Header.Get("User-Agent")
		gotClient = r.Header.Get("X-Stencil-Client")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"windows":{"rolling5h":{"usedFraction":0.3}}}`))
	}))
	defer upstream.Close()

	p, err := omppass.New("omp-pass", upstream.URL+"/v1", "sk-omp-key", time.Second, time.Second, "", nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	resp, err := p.Usage(context.Background())
	if err != nil {
		t.Fatalf("Usage: %v", err)
	}
	resp.Body.Close()

	if gotPath != "/v1/usage" {
		t.Fatalf("path = %q", gotPath)
	}
	if gotAuth != "Bearer sk-omp-key" {
		t.Fatalf("authorization = %q", gotAuth)
	}
	if gotUserAgent != omppass.DefaultUserAgent {
		t.Fatalf("user agent = %q", gotUserAgent)
	}
	if gotClient != omppass.DefaultClientHeader {
		t.Fatalf("client header = %q", gotClient)
	}
}

func TestModelCatalogParsesStencilRoster(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{
			"id":"deepseek/deepseek-v4.1-flash",
			"name":"DeepSeek V4.1 Flash",
			"available":true,
			"capabilities":["streaming","tools","reasoning","vision"],
			"contextWindow":1048576,
			"maxTokens":384000,
			"listPrice":{"input":0.15,"output":0.6,"cacheRead":0.003,"cacheWrite":0}
		},{
			"id":"hidden/model","available":false,"capabilities":["streaming"]
		}]}`))
	}))
	defer upstream.Close()

	p, err := omppass.New("omp-pass", upstream.URL+"/v1", "sk-omp-key", time.Second, time.Second, "")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	entries, err := p.ModelCatalog(context.Background())
	if err != nil {
		t.Fatalf("ModelCatalog: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("entries = %+v", entries)
	}
	got := entries[0]
	if got.ID != "deepseek/deepseek-v4.1-flash" || got.ContextLength != 1048576 || got.MaxOutputTokens != 384000 {
		t.Fatalf("entry sizing = %+v", got)
	}
	if !got.Reasoning || got.ToolUse == nil || !*got.ToolUse {
		t.Fatalf("entry capabilities = %+v", got)
	}
	if len(got.InputModalities) != 2 || got.InputModalities[1] != "image" {
		t.Fatalf("entry modalities = %+v", got)
	}
	if got.Pricing == nil || got.Pricing.Prompt != "0.00000015" || got.Pricing.Completion != "0.0000006" || got.Pricing.InputCacheRead != "0.000000003" {
		t.Fatalf("entry pricing = %+v", got.Pricing)
	}
}
