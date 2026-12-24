package proxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func roundTripGemini(t *testing.T, answer http.HandlerFunc) CardUsage {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-goog-api-key") != "real-gemini-key" {
			http.Error(w, "bad key", http.StatusForbidden)
			return
		}
		answer(w, r)
	}))
	defer upstream.Close()

	p, err := Start(Config{
		Keys:      map[string]string{"gemini": "real-gemini-key"},
		Upstreams: map[string]string{"gemini": upstream.URL},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()

	env := p.EnvForCard("g1")
	req, _ := http.NewRequest("POST", env["GOOGLE_GEMINI_BASE_URL"]+"/v1beta/models/gemini-2.5-pro:generateContent", strings.NewReader(`{}`))
	req.Header.Set("x-goog-api-key", env["GEMINI_API_KEY"])
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("got status %d, want 200", resp.StatusCode)
	}
	return p.Usage()["g1"]
}

func TestParseUsageCountsGeminiThoughts(t *testing.T) {
	tests := []struct {
		name string
		body string
		want CardUsage
	}{
		{
			name: "candidates and thoughts",
			body: `{"usageMetadata":{"promptTokenCount":1200,"cachedContentTokenCount":800,"candidatesTokenCount":350,"thoughtsTokenCount":1500,"totalTokenCount":3050}}`,
			want: CardUsage{InputTokens: 1200, CachedTokens: 800, OutputTokens: 1850},
		},
		{
			name: "thoughts only",
			body: `{"usageMetadata":{"promptTokenCount":500,"thoughtsTokenCount":900,"totalTokenCount":1400}}`,
			want: CardUsage{InputTokens: 500, OutputTokens: 900},
		},
		{
			name: "candidates without thoughts",
			body: `{"usageMetadata":{"promptTokenCount":500,"candidatesTokenCount":120,"totalTokenCount":620}}`,
			want: CardUsage{InputTokens: 500, OutputTokens: 120},
		},
		{
			name: "wrapped response usageMetadata",
			body: `{"response":{"usageMetadata":{"promptTokenCount":400,"cachedContentTokenCount":100,"candidatesTokenCount":80,"thoughtsTokenCount":620}}}`,
			want: CardUsage{InputTokens: 400, CachedTokens: 100, OutputTokens: 700},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := parseUsage([]byte(tc.body))
			if got != tc.want {
				t.Fatalf("parseUsage() = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestProxyMetersGeminiThinkingJSON(t *testing.T) {
	got := roundTripGemini(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{
  "candidates": [{"content": {"parts": [{"text": "done"}]}}],
  "usageMetadata": {
    "promptTokenCount": 1000,
    "cachedContentTokenCount": 400,
    "candidatesTokenCount": 250,
    "thoughtsTokenCount": 1750,
    "totalTokenCount": 3000
  }
}`)
	})
	want := CardUsage{Requests: 1, InputTokens: 1000, CachedTokens: 400, OutputTokens: 2000}
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestProxyMetersGeminiThinkingSSE(t *testing.T) {
	got := roundTripGemini(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"usageMetadata\":{\"promptTokenCount\":600,\"thoughtsTokenCount\":400}}\n\n")
		_, _ = io.WriteString(w, "data: {\"usageMetadata\":{\"promptTokenCount\":600,\"candidatesTokenCount\":50,\"thoughtsTokenCount\":950}}\n\n")
		_, _ = io.WriteString(w, "data: {\"usageMetadata\":{\"promptTokenCount\":600,\"cachedContentTokenCount\":300,\"candidatesTokenCount\":220,\"thoughtsTokenCount\":950}}\n\n")
	})
	want := CardUsage{Requests: 1, InputTokens: 600, CachedTokens: 300, OutputTokens: 1170}
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestProxyMetersGeminiThinkingSSESplitEvents(t *testing.T) {
	got := roundTripGemini(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"usageMetadata\":{\"promptTokenCount\":500,\"thoughtsTokenCount\":800}}\n\n")
		_, _ = io.WriteString(w, "data: {\"usageMetadata\":{\"promptTokenCount\":500,\"candidatesTokenCount\":140}}\n\n")
	})
	want := CardUsage{Requests: 1, InputTokens: 500, OutputTokens: 940}
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}
