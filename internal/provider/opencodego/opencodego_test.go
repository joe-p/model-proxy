package opencodego_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joe-p/model-proxy/internal/provider"
	"github.com/joe-p/model-proxy/internal/provider/opencodego"
)

type capturedRequest struct {
	path          string
	authorization string
	session       string
	userAgent     string
	body          string
}

func TestChatCompletionsUsesSessionHeader(t *testing.T) {
	var mu sync.Mutex
	var got capturedRequest
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		got = capturedRequest{
			path:          r.URL.Path,
			authorization: r.Header.Get("Authorization"),
			session:       r.Header.Get("X-Opencode-Session"),
			userAgent:     r.Header.Get("User-Agent"),
			body:          string(body),
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[]}`))
	}))
	defer upstream.Close()

	p, err := opencodego.New("opencode-go", upstream.URL+"/v1", "go-key", time.Second, time.Second, "", nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	resp, err := p.ChatCompletions(context.Background(), provider.Request{
		UpstreamModel: "deepseek-v4.1-flash",
		Body:          []byte(`{"model":"deepseek-v4.1-flash","messages":[{"role":"user","content":"hello"}]}`),
		SessionID:     "ses_client-supplied",
	})
	if err != nil {
		t.Fatalf("ChatCompletions: %v", err)
	}
	resp.Body.Close()

	mu.Lock()
	defer mu.Unlock()
	if got.path != "/v1/chat/completions" {
		t.Fatalf("path = %q", got.path)
	}
	if got.authorization != "Bearer go-key" {
		t.Fatalf("authorization = %q", got.authorization)
	}
	if got.session != "ses_client-supplied" {
		t.Fatalf("session = %q", got.session)
	}
	if got.userAgent != opencodego.DefaultUserAgent {
		t.Fatalf("user agent = %q", got.userAgent)
	}
}

func TestDerivedSessionIsStableAcrossTurns(t *testing.T) {
	var mu sync.Mutex
	var sessions []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		sessions = append(sessions, r.Header.Get("X-Opencode-Session"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[]}`))
	}))
	defer upstream.Close()

	p, err := opencodego.New("opencode-go", upstream.URL+"/v1", "go-key", time.Second, time.Second, "", nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	bodies := []string{
		`{"model":"deepseek-v4.1-flash","messages":[{"role":"system","content":"be brief"},{"role":"user","content":"hello"}]}`,
		`{"model":"deepseek-v4.1-flash","messages":[{"role":"system","content":"be brief"},{"role":"user","content":"hello"},{"role":"assistant","content":"hi"},{"role":"user","content":"next"}]}`,
		`{"model":"deepseek-v4.1-flash","messages":[{"role":"system","content":"be brief"},{"role":"user","content":"different"}]}`,
	}
	for _, body := range bodies {
		resp, err := p.ChatCompletions(context.Background(), provider.Request{
			UpstreamModel: "deepseek-v4.1-flash",
			Body:          []byte(body),
		})
		if err != nil {
			t.Fatalf("ChatCompletions: %v", err)
		}
		resp.Body.Close()
	}

	mu.Lock()
	defer mu.Unlock()
	if len(sessions) != 3 {
		t.Fatalf("sessions = %v", sessions)
	}
	for i, session := range sessions {
		if !strings.HasPrefix(session, "ses_") || len(session) != len("ses_")+32 {
			t.Fatalf("session[%d] = %q", i, session)
		}
	}
	if sessions[0] != sessions[1] {
		t.Fatalf("session changed between turns: %q != %q", sessions[0], sessions[1])
	}
	if sessions[0] == sessions[2] {
		t.Fatalf("different conversations shared session %q", sessions[0])
	}
}

func TestResponsesDerivedSessionUsesResponsesInput(t *testing.T) {
	var mu sync.Mutex
	var sessions []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		sessions = append(sessions, r.Header.Get("X-Opencode-Session"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"output":[]}`))
	}))
	defer upstream.Close()

	p, err := opencodego.New("opencode-go", upstream.URL+"/v1", "go-key", time.Second, time.Second, "")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	for _, body := range []string{
		`{"model":"deepseek-v4.1-flash","input":"hello"}`,
		`{"model":"deepseek-v4.1-flash","input":"hello"}`,
		`{"model":"deepseek-v4.1-flash","input":"other"}`,
	} {
		resp, err := p.Responses(context.Background(), provider.Request{
			UpstreamModel: "deepseek-v4.1-flash",
			Body:          []byte(body),
		})
		if err != nil {
			t.Fatalf("Responses: %v", err)
		}
		resp.Body.Close()
	}
	mu.Lock()
	defer mu.Unlock()
	if len(sessions) != 3 || sessions[0] == "" {
		t.Fatalf("sessions = %v", sessions)
	}
	if sessions[0] != sessions[1] || sessions[0] == sessions[2] {
		t.Fatalf("unexpected sessions = %v", sessions)
	}
}

func TestConfiguredHeadersApplyAndUserAgentCanBeOverridden(t *testing.T) {
	var mu sync.Mutex
	var userAgent, custom string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		userAgent = r.Header.Get("User-Agent")
		custom = r.Header.Get("X-Custom")
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	defer upstream.Close()

	p, err := opencodego.New(
		"opencode-go",
		upstream.URL+"/v1",
		"go-key",
		time.Second,
		time.Second,
		"",
		map[string]string{"User-Agent": "my-agent/1.0", "X-Custom": "yes"},
	)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := p.Models(context.Background()); err != nil {
		t.Fatalf("Models: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if userAgent != "my-agent/1.0" || custom != "yes" {
		t.Fatalf("headers user-agent=%q custom=%q", userAgent, custom)
	}
}

func TestUsageFetchesDerivedEndpoint(t *testing.T) {
	var mu sync.Mutex
	var path, authorization, userAgent string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		path = r.URL.Path
		authorization = r.Header.Get("Authorization")
		userAgent = r.Header.Get("User-Agent")
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"usage":{"rolling":{"status":"ok","percent":30}}}`))
	}))
	defer upstream.Close()

	p, err := opencodego.New(
		"opencode-go",
		upstream.URL+"/inference/go/openai/v1",
		"go-key",
		time.Second,
		time.Second,
		"",
	)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	resp, err := p.Usage(context.Background())
	if err != nil {
		t.Fatalf("Usage: %v", err)
	}
	resp.Body.Close()

	mu.Lock()
	defer mu.Unlock()
	if path != "/inference/go/v1/usage" {
		t.Fatalf("path = %q", path)
	}
	if authorization != "Bearer go-key" {
		t.Fatalf("authorization = %q", authorization)
	}
	if userAgent != opencodego.DefaultUserAgent {
		t.Fatalf("user agent = %q", userAgent)
	}
}
