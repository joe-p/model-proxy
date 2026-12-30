package server_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/joe-p/model-proxy/internal/config"
)

func TestOpenCodeGoForwardsOrDerivesSessionHeader(t *testing.T) {
	var mu sync.Mutex
	var sessions []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		sessions = append(sessions, r.Header.Get("X-Opencode-Session"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`))
	}))
	defer upstream.Close()

	proxy, _ := newTestProxyWithProvider(t, upstream.URL, "opencode-go", func(cfg *config.Config) {
		providerCfg := cfg.Providers["phala"]
		providerCfg.BaseURL = upstream.URL + "/v1"
		cfg.Providers["phala"] = providerCfg
	})

	do := func(session string) {
		req, err := http.NewRequest(http.MethodPost, proxy.URL+"/v1/chat/completions", strings.NewReader(`{"model":"fast","messages":[{"role":"user","content":"hello"}]}`))
		if err != nil {
			t.Fatalf("new request: %v", err)
		}
		req.Header.Set("Authorization", "Bearer test-key")
		req.Header.Set("Content-Type", "application/json")
		if session != "" {
			req.Header.Set("X-Opencode-Session", session)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("do request: %v", err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d", resp.StatusCode)
		}
	}

	do("ses_from_client")
	do("")
	do("")

	mu.Lock()
	defer mu.Unlock()
	if len(sessions) != 3 || sessions[0] != "ses_from_client" {
		t.Fatalf("sessions = %v", sessions)
	}
	if !strings.HasPrefix(sessions[1], "ses_") || sessions[1] != sessions[2] {
		t.Fatalf("derived sessions = %v", sessions[1:])
	}
}
