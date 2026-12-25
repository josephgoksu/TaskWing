package proxy

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// The API is asked for the path the agent sent: a model name with an escaped
// slash is one segment, and a plain slash in its place is another address.
func TestProxyKeepsEscapedPaths(t *testing.T) {
	for _, tc := range []struct{ base, path, want string }{
		{"", "/openai/v1/models/meta-llama%2FLlama-3", "/v1/models/meta-llama%2FLlama-3"},
		{"", "/openai/v1/models/a%2fb/?tag=a%2Fb", "/v1/models/a%2fb/?tag=a%2Fb"},
		{"", "/openai/v1/files/my%20dir%2Ffile%252Fname:v1", "/v1/files/my%20dir%2Ffile%252Fname:v1"},
		{"/api/", "/openai/v1/models/a%2Fb", "/api/v1/models/a%2Fb"},
		{"/tenant%2Fone", "/openai/v1/chat", "/tenant%2Fone/v1/chat"},
		{"/api", "/openai", "/api"},
		{"", "/openai%2Fv1/models", ""}, // no such route
	} {
		got := ""
		upstream := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = r.RequestURI }))
		p, err := Start(Config{Keys: map[string]string{"openai": "real-secret"}, Upstreams: map[string]string{"openai": upstream.URL + tc.base}})
		if err != nil {
			t.Fatal(err)
		}
		req, _ := http.NewRequest(http.MethodGet, p.BaseURL()+tc.path, nil)
		req.Header.Set("Authorization", "Bearer "+p.IssueToken("c1"))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if got != tc.want || (resp.StatusCode == http.StatusOK) != (tc.want != "") {
			t.Errorf("%s%s: upstream got %q (status %d), want %q", tc.base, tc.path, got, resp.StatusCode, tc.want)
		}
		p.Close()
		upstream.Close()
	}
}
