package proxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

func TestProxyPreservesEscapedSlashes(t *testing.T) {
	tests := []struct {
		name           string
		route          string
		upstreamSuffix string
		reqPath        string
		wantURI        string
		wantEscaped    string
		wantPath       string
	}{
		{
			name:        "root upstream with uppercase %2F",
			route:       "openai",
			reqPath:     "/v1/models/meta-llama%2FLlama-3",
			wantURI:     "/v1/models/meta-llama%2FLlama-3",
			wantEscaped: "/v1/models/meta-llama%2FLlama-3",
			wantPath:    "/v1/models/meta-llama/Llama-3",
		},
		{
			name:        "root upstream with lowercase %2f",
			route:       "openai",
			reqPath:     "/v1/models/meta-llama%2fLlama-3",
			wantURI:     "/v1/models/meta-llama%2fLlama-3",
			wantEscaped: "/v1/models/meta-llama%2fLlama-3",
			wantPath:    "/v1/models/meta-llama/Llama-3",
		},
		{
			name:        "multiple escaped slashes in one path",
			route:       "openai",
			reqPath:     "/v1/models/org%2Fteam%2Fmodel",
			wantURI:     "/v1/models/org%2Fteam%2Fmodel",
			wantEscaped: "/v1/models/org%2Fteam%2Fmodel",
			wantPath:    "/v1/models/org/team/model",
		},
		{
			name:        "escaped slash with query string",
			route:       "openai",
			reqPath:     "/v1/models/meta-llama%2FLlama-3?details=true&tag=a%2Fb",
			wantURI:     "/v1/models/meta-llama%2FLlama-3?details=true&tag=a%2Fb",
			wantEscaped: "/v1/models/meta-llama%2FLlama-3",
			wantPath:    "/v1/models/meta-llama/Llama-3",
		},
		{
			name:        "mixed percent encodings and colon",
			route:       "openai",
			reqPath:     "/v1/files/my%20dir%2Ffile%252Fname:v1",
			wantURI:     "/v1/files/my%20dir%2Ffile%252Fname:v1",
			wantEscaped: "/v1/files/my%20dir%2Ffile%252Fname:v1",
			wantPath:    "/v1/files/my dir/file%2Fname:v1",
		},
		{
			name:        "trailing literal slash after escaped slash",
			route:       "openai",
			reqPath:     "/v1/models/meta-llama%2FLlama-3/",
			wantURI:     "/v1/models/meta-llama%2FLlama-3/",
			wantEscaped: "/v1/models/meta-llama%2FLlama-3/",
			wantPath:    "/v1/models/meta-llama/Llama-3/",
		},
		{
			name:        "trailing escaped slash",
			route:       "openai",
			reqPath:     "/v1/models/meta-llama%2F",
			wantURI:     "/v1/models/meta-llama%2F",
			wantEscaped: "/v1/models/meta-llama%2F",
			wantPath:    "/v1/models/meta-llama/",
		},
		{
			name:           "upstream with base path",
			route:          "openrouter",
			upstreamSuffix: "/api",
			reqPath:        "/v1/models/meta-llama%2FLlama-3",
			wantURI:        "/api/v1/models/meta-llama%2FLlama-3",
			wantEscaped:    "/api/v1/models/meta-llama%2FLlama-3",
			wantPath:       "/api/v1/models/meta-llama/Llama-3",
		},
		{
			name:           "upstream with base path and trailing slash",
			route:          "openrouter",
			upstreamSuffix: "/api/",
			reqPath:        "/v1/models/meta-llama%2FLlama-3",
			wantURI:        "/api/v1/models/meta-llama%2FLlama-3",
			wantEscaped:    "/api/v1/models/meta-llama%2FLlama-3",
			wantPath:       "/api/v1/models/meta-llama/Llama-3",
		},
		{
			name:           "upstream base path containing escaped slash",
			route:          "compat",
			upstreamSuffix: "/tenant%2Fone",
			reqPath:        "/v1/models/meta-llama%2FLlama-3",
			wantURI:        "/tenant%2Fone/v1/models/meta-llama%2FLlama-3",
			wantEscaped:    "/tenant%2Fone/v1/models/meta-llama%2FLlama-3",
			wantPath:       "/tenant/one/v1/models/meta-llama/Llama-3",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var gotURI, gotEscaped, gotPath string
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotURI = r.RequestURI
				gotEscaped = r.URL.EscapedPath()
				gotPath = r.URL.Path
				w.WriteHeader(http.StatusOK)
			}))
			defer upstream.Close()

			p, err := Start(Config{
				Keys:      map[string]string{tc.route: "real-secret"},
				Upstreams: map[string]string{tc.route: upstream.URL + tc.upstreamSuffix},
			})
			if err != nil {
				t.Fatal(err)
			}
			defer p.Close()

			tok := p.IssueToken("c-esc")
			req, err := http.NewRequest(http.MethodGet, p.BaseURL()+"/"+tc.route+tc.reqPath, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+tok)

			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()

			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status = %d, want 200", resp.StatusCode)
			}
			if gotURI != tc.wantURI {
				t.Errorf("upstream RequestURI = %q, want %q", gotURI, tc.wantURI)
			}
			if gotEscaped != tc.wantEscaped {
				t.Errorf("upstream EscapedPath = %q, want %q", gotEscaped, tc.wantEscaped)
			}
			if gotPath != tc.wantPath {
				t.Errorf("upstream Path = %q, want %q", gotPath, tc.wantPath)
			}
		})
	}
}

func TestProxyPreservesEscapedSlashWithGeminiQueryKey(t *testing.T) {
	var gotEscaped, gotKey string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotEscaped = r.URL.EscapedPath()
		gotKey = r.URL.Query().Get("key")
		w.WriteHeader(http.StatusOK)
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

	tok := p.IssueToken("c-gem")
	req, err := http.NewRequest(http.MethodGet, p.BaseURL()+"/gemini/v1beta/models/org%2Fgemini-2.5-pro:generateContent?key="+tok, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if want := "/v1beta/models/org%2Fgemini-2.5-pro:generateContent"; gotEscaped != want {
		t.Errorf("upstream EscapedPath = %q, want %q", gotEscaped, want)
	}
	if gotKey != "real-gemini-key" {
		t.Errorf("upstream query key = %q, want real-gemini-key", gotKey)
	}
}

func TestProxyRejectsEscapedSlashInRouteSegment(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("upstream should not be called, got %q", r.RequestURI)
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	p, err := Start(Config{
		Keys:      map[string]string{"openai": "real-openai-key"},
		Upstreams: map[string]string{"openai": upstream.URL},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()

	tok := p.IssueToken("c-route")
	req, err := http.NewRequest(http.MethodGet, p.BaseURL()+"/openai%2Fv1/models", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+tok)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()

	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", resp.StatusCode)
	}
}

func TestJoinUpstreamPath(t *testing.T) {
	tests := []struct {
		name        string
		upstreamURL string
		rawRest     string
		wantPath    string
		wantRawPath string
		wantEscaped string
	}{
		{
			name:        "plain path clears RawPath",
			upstreamURL: "https://api.openai.com",
			rawRest:     "v1/chat/completions",
			wantPath:    "/v1/chat/completions",
			wantRawPath: "",
			wantEscaped: "/v1/chat/completions",
		},
		{
			name:        "escaped slash keeps RawPath",
			upstreamURL: "https://api.openai.com",
			rawRest:     "v1/models/meta-llama%2FLlama-3",
			wantPath:    "/v1/models/meta-llama/Llama-3",
			wantRawPath: "/v1/models/meta-llama%2FLlama-3",
			wantEscaped: "/v1/models/meta-llama%2FLlama-3",
		},
		{
			name:        "empty rest keeps base path",
			upstreamURL: "https://openrouter.ai/api/",
			rawRest:     "",
			wantPath:    "/api",
			wantRawPath: "",
			wantEscaped: "/api",
		},
		{
			name:        "base path with escaped slash and empty rest",
			upstreamURL: "https://example.com/a%2Fb",
			rawRest:     "",
			wantPath:    "/a/b",
			wantRawPath: "/a%2Fb",
			wantEscaped: "/a%2Fb",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			u, err := url.Parse(tc.upstreamURL)
			if err != nil {
				t.Fatal(err)
			}
			gotPath, gotRawPath := joinUpstreamPath(u, tc.rawRest)
			if gotPath != tc.wantPath {
				t.Errorf("path = %q, want %q", gotPath, tc.wantPath)
			}
			if gotRawPath != tc.wantRawPath {
				t.Errorf("rawPath = %q, want %q", gotRawPath, tc.wantRawPath)
			}
			out := &url.URL{Path: gotPath, RawPath: gotRawPath}
			if gotEsc := out.EscapedPath(); gotEsc != tc.wantEscaped {
				t.Errorf("EscapedPath() = %q, want %q", gotEsc, tc.wantEscaped)
			}
		})
	}
}
