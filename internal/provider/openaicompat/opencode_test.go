package openaicompat_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/joe-p/model-proxy/internal/provider/openaicompat"
)

func TestModelCatalogParsesOpenCodeGoShape(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"object":"list","data":[{
			"id":"deepseek-v4.1-flash",
			"object":"model",
			"type":"chat",
			"modalities":{"input":["text","image/jpeg","image/png"],"output":["text"]},
			"capabilities":{"tools":{"supported":true},"reasoning":{"supported":true}},
			"limit":{"context":1000000,"output":384000},
			"cost":{"text":{
				"input":{"price":0.15,"cache":{"read":0.003}},
				"output":{"price":0.6}
			}}
		}]}`))
	}))
	defer upstream.Close()

	p := newProvider(t, openaicompat.Options{BaseURL: upstream.URL + "/openai/v1"})
	entries, err := p.ModelCatalog(context.Background())
	if err != nil {
		t.Fatalf("ModelCatalog: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("entries = %+v", entries)
	}
	got := entries[0]
	if got.ID != "deepseek-v4.1-flash" || got.ContextLength != 1000000 || got.MaxOutputTokens != 384000 {
		t.Fatalf("entry identity/sizing = %+v", got)
	}
	if len(got.InputModalities) != 3 || len(got.OutputModalities) != 1 {
		t.Fatalf("entry modalities = %+v", got)
	}
	if !got.Reasoning || got.ToolUse == nil || !*got.ToolUse {
		t.Fatalf("entry capabilities = %+v", got)
	}
	if got.Pricing == nil || got.Pricing.Prompt != "0.00000015" || got.Pricing.Completion != "0.0000006" || got.Pricing.InputCacheRead != "0.000000003" {
		t.Fatalf("entry pricing = %+v", got.Pricing)
	}
}
