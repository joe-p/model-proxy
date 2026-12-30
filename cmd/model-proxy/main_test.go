package main

import (
	"testing"
	"time"

	"github.com/joe-p/model-proxy/internal/config"
)

func TestBuildProvidersSupportsOpenAICompatibleAliases(t *testing.T) {
	for _, providerType := range []string{"openai-compatible", "openai", "private-ai-gateway", "phala"} {
		t.Run(providerType, func(t *testing.T) {
			cfg := &config.Config{
				Providers: map[string]config.ProviderConfig{
					"phala": {
						Name:                  "phala",
						Type:                  providerType,
						BaseURL:               "https://inference.phala.com/v1",
						APIKey:                "key",
						DialTimeout:           time.Second,
						ResponseHeaderTimeout: time.Second,
					},
				},
				Models: map[string]config.ModelConfig{
					"private": {Alias: "private", Provider: "phala", Upstream: "z-ai/glm-5.3"},
				},
			}

			providers, err := buildProviders(cfg)
			if err != nil {
				t.Fatalf("buildProviders: %v", err)
			}
			if got := providers["phala"].Name(); got != "phala" {
				t.Fatalf("provider name = %q", got)
			}
		})
	}
}

func TestBuildProvidersSupportsCodex(t *testing.T) {
	cfg := &config.Config{
		Providers: map[string]config.ProviderConfig{
			"codex": {
				Name:                  "codex",
				Type:                  "codex",
				BaseURL:               "https://chatgpt.com/backend-api/codex",
				AuthDir:               t.TempDir(),
				DialTimeout:           time.Second,
				ResponseHeaderTimeout: time.Second,
			},
		},
		Models: map[string]config.ModelConfig{
			"gpt": {Alias: "gpt", Provider: "codex", Upstream: "gpt-5"},
		},
	}

	providers, err := buildProviders(cfg)
	if err != nil {
		t.Fatalf("buildProviders: %v", err)
	}
	if got := providers["codex"].Name(); got != "codex" {
		t.Fatalf("provider name = %q", got)
	}
}

func TestBuildProvidersSupportsOpenCodeGo(t *testing.T) {
	cfg := &config.Config{
		Providers: map[string]config.ProviderConfig{
			"opencode-go": {
				Name:                  "opencode-go",
				Type:                  "opencode-go",
				BaseURL:               "https://opencode.ai/inference/go/openai/v1",
				APIKey:                "key",
				DialTimeout:           time.Second,
				ResponseHeaderTimeout: time.Second,
			},
		},
		Models: map[string]config.ModelConfig{
			"go": {Alias: "go", Provider: "opencode-go", Upstream: "deepseek-v4.1-flash"},
		},
	}

	providers, err := buildProviders(cfg)
	if err != nil {
		t.Fatalf("buildProviders: %v", err)
	}
	if got := providers["opencode-go"].Name(); got != "opencode-go" {
		t.Fatalf("provider name = %q", got)
	}
}

func TestBuildProvidersRejectsUnknownType(t *testing.T) {
	cfg := &config.Config{
		Providers: map[string]config.ProviderConfig{
			"custom": {
				Name:                  "custom",
				Type:                  "unknown",
				BaseURL:               "https://example.test/v1",
				APIKey:                "key",
				DialTimeout:           time.Second,
				ResponseHeaderTimeout: time.Second,
			},
		},
		Models: map[string]config.ModelConfig{
			"model": {Alias: "model", Provider: "custom", Upstream: "model"},
		},
	}
	if _, err := buildProviders(cfg); err == nil {
		t.Fatal("expected unsupported provider type error")
	}
}
