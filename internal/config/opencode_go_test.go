package config

import (
	"testing"
)

func TestLoadOpenCodeGoDefaults(t *testing.T) {
	dir := t.TempDir()
	writeBaseKeysFile(t, dir)
	path := writeFile(t, dir, "config.json", `{
  "key_file": "keys.json",
  "providers": {
    "opencode-go": {
      "type": "opencode-go"
    }
  },
  "models": {
    "go": {"provider": "opencode-go", "upstream": "deepseek-v4.1-flash"}
  }
}`)
	t.Setenv("PROXY_KEY", "secret")
	t.Setenv("OPENCODE_API_KEY", "go-key")

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	provider := cfg.Providers["opencode-go"]
	if provider.BaseURL != "https://opencode.ai/inference/go/openai/v1" {
		t.Fatalf("base_url = %q", provider.BaseURL)
	}
	if provider.APIKey != "go-key" {
		t.Fatalf("api key = %q", provider.APIKey)
	}
	if provider.BillingMode != "subscription" {
		t.Fatalf("billing_mode = %q", provider.BillingMode)
	}
	if provider.PricingProvider != "opencode-go" {
		t.Fatalf("pricing_provider = %q", provider.PricingProvider)
	}
}

func TestLoadOpenCodeGoOverrides(t *testing.T) {
	dir := t.TempDir()
	writeBaseKeysFile(t, dir)
	path := writeFile(t, dir, "config.json", `{
  "key_file": "keys.json",
  "providers": {
    "go": {
      "type": "opencode-go",
      "base_url": "https://opencode.ai/zen/go/v1",
      "api_key_env": "CUSTOM_OPENCODE_KEY",
      "billing_mode": "api",
      "pricing_provider": "opencode"
    }
  },
  "models": {
    "go": {"provider": "go", "upstream": "deepseek-v4.1-flash"}
  }
}`)
	t.Setenv("PROXY_KEY", "secret")
	t.Setenv("CUSTOM_OPENCODE_KEY", "custom-key")

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	provider := cfg.Providers["go"]
	if provider.BaseURL != "https://opencode.ai/zen/go/v1" {
		t.Fatalf("base_url = %q", provider.BaseURL)
	}
	if provider.APIKey != "custom-key" {
		t.Fatalf("api key = %q", provider.APIKey)
	}
	if provider.BillingMode != "api" || provider.PricingProvider != "opencode" {
		t.Fatalf("provider = %+v", provider)
	}
}
