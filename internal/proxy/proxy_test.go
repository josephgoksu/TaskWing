package proxy

import (
	"compress/gzip"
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

// roundTrip sends one Claude request through a proxy in front of answer.
func roundTrip(t *testing.T, answer http.HandlerFunc) CardUsage {
	t.Helper()
	upstream := httptest.NewServer(answer)
	defer upstream.Close()
	p, err := Start(Config{Keys: map[string]string{"anthropic": "sk-real"}, Upstreams: map[string]string{"anthropic": upstream.URL}})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	env := p.EnvForCard("c1")
	req, _ := http.NewRequest("POST", env["ANTHROPIC_BASE_URL"]+"/v1/messages", strings.NewReader("{}"))
	req.Header.Set("x-api-key", env["ANTHROPIC_API_KEY"])
	req.Header.Set("Accept-Encoding", "gzip") // as every agent CLI sends
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return p.Usage()["c1"]
}

func TestMeterReadsCompressedAnswers(t *testing.T) {
	got := roundTrip(t, func(w http.ResponseWriter, r *http.Request) {
		body := []byte("{\n  \"model\": \"claude-opus-5-6\",\n  \"usage\": {\"input_tokens\": 10, \"cache_read_input_tokens\": 900, \"cache_creation_input_tokens\": 90, \"output_tokens\": 7}\n}")
		if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			w.Header().Set("Content-Encoding", "gzip")
			z := gzip.NewWriter(w)
			defer z.Close()
			_, _ = z.Write(body)
			return
		}
		_, _ = w.Write(body)
	})
	if want := (CardUsage{Model: "claude-opus-5-6", Requests: 1, InputTokens: 1000, CachedTokens: 900, OutputTokens: 7}); got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

// The final counts come last, after any amount of text.
func TestMeterReadsTheEndOfALongStream(t *testing.T) {
	got := roundTrip(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"model\":\"claude-opus-5-6\",\"usage\":{\"input_tokens\":50,\"output_tokens\":1}}}\n\n")
		for range 5000 {
			_, _ = io.WriteString(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"text\":\""+strings.Repeat("x", 200)+"\"}}\n\n")
		}
		_, _ = io.WriteString(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":4000}}\n\n")
	})
	if got.InputTokens != 50 || got.OutputTokens != 4000 || got.Model != "claude-opus-5-6" {
		t.Errorf("got %+v", got)
	}
}

func TestKeysFromEnv(t *testing.T) {
	for _, name := range routeKeys {
		t.Setenv(name, "")
	}
	t.Setenv("GOOGLE_API_KEY", "")
	t.Setenv("TASKWING_OPENAI_BASE_URL", "http://localhost:11434/v1/")
	keys, upstreams := KeysFromEnv()
	if upstreams["compat"] != "http://localhost:11434" {
		t.Errorf("compat upstream = %q: boxes add /v1 themselves", upstreams["compat"])
	}
	if got := MissingKey("claude", keys); got != "ANTHROPIC_API_KEY" {
		t.Errorf("claude is missing %q", got)
	}
	if err := NeedKey("claude", keys); err == nil || !strings.Contains(err.Error(), "export ANTHROPIC_API_KEY=") {
		t.Errorf("NeedKey(claude) = %v", err)
	}
	if got := MissingKey("codex", keys); got != "" {
		t.Errorf("codex works with the local server, but is missing %q", got)
	}
}
