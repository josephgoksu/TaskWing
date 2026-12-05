package proxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestProxySwapsKeysRejectsBadTokenAndMetersUsage(t *testing.T) {
	var gotKey, gotPath string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotKey = r.Header.Get("x-api-key")
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"model":"claude-sonnet-4-5","usage":{"input_tokens":1200,"output_tokens":350}}`)
	}))
	defer upstream.Close()

	p, err := Start(Config{
		Keys:      map[string]string{"anthropic": "sk-ant-real-secret-value"},
		Upstreams: map[string]string{"anthropic": upstream.URL},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()

	env := p.EnvForCard("c1")
	if !strings.HasPrefix(env["ANTHROPIC_API_KEY"], "tw-proxy-") {
		t.Fatalf("expected tw-proxy- placeholder, got %q", env["ANTHROPIC_API_KEY"])
	}
	if strings.Contains(env["ANTHROPIC_API_KEY"], "real-secret") {
		t.Fatal("real secret leaked into box env")
	}

	// 1. Bad token must be rejected with 401.
	badReq, _ := http.NewRequest("POST", env["ANTHROPIC_BASE_URL"]+"/v1/messages", strings.NewReader(`{}`))
	badReq.Header.Set("x-api-key", "tw-proxy-wrong")
	resp, err := http.DefaultClient.Do(badReq)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("bad token got %d, want 401", resp.StatusCode)
	}

	// 2. Valid placeholder token swaps to real key and meters tokens per card.
	req, _ := http.NewRequest("POST", env["ANTHROPIC_BASE_URL"]+"/v1/messages", strings.NewReader(`{"model":"claude-sonnet-4-5"}`))
	req.Header.Set("x-api-key", env["ANTHROPIC_API_KEY"])
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("valid token got %d, want 200", resp.StatusCode)
	}
	if gotKey != "sk-ant-real-secret-value" {
		t.Fatalf("upstream got key %q, want real key", gotKey)
	}
	if gotPath != "/v1/messages" {
		t.Fatalf("upstream got path %q, want /v1/messages", gotPath)
	}
	u := p.Usage()["c1"]
	if u.Requests != 1 || u.InputTokens != 1200 || u.OutputTokens != 350 || u.Model != "claude-sonnet-4-5" {
		t.Fatalf("unexpected usage: %+v", u)
	}
}

func TestProxyMetersSSEResponse(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk-real-openai" {
			http.Error(w, "bad auth", 403)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"model\":\"gpt-5.3-codex\",\"usage\":{\"prompt_tokens\":800,\"completion_tokens\":200}}\n\ndata: [DONE]\n\n")
	}))
	defer upstream.Close()

	p, err := Start(Config{
		Keys:      map[string]string{"openai": "sk-real-openai"},
		Upstreams: map[string]string{"openai": upstream.URL},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()

	env := p.EnvForCard("c2")
	req, _ := http.NewRequest("POST", env["OPENAI_BASE_URL"]+"/chat/completions", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer "+env["OPENAI_API_KEY"])
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("got %d", resp.StatusCode)
	}
	u := p.Usage()["c2"]
	if u.Requests != 1 || u.InputTokens != 800 || u.OutputTokens != 200 || u.Model != "gpt-5.3-codex" {
		t.Fatalf("unexpected SSE usage: %+v", u)
	}
}
