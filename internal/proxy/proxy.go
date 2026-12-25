// Package proxy runs a host-side API key proxy for sandboxed workers
// (PRINCIPLES.md #3). Each card receives a unique placeholder token
// (tw-proxy-...) and a base URL pointing at this proxy. The proxy validates
// the placeholder, swaps in the real API key on the host, forwards the request
// upstream, and passively meters per-card requests and token usage.
//
// Subscription logins are never held by this proxy: API keys only.
package proxy

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

// DefaultUpstreams maps provider route names to their upstream API base URLs.
var DefaultUpstreams = map[string]string{
	"anthropic":  "https://api.anthropic.com",
	"openai":     "https://api.openai.com",
	"gemini":     "https://generativelanguage.googleapis.com",
	"openrouter": "https://openrouter.ai/api",
}

// Config configures a KeyProxy.
type Config struct {
	ListenAddr    string            // e.g. "127.0.0.1:0" or "0.0.0.0:0"
	AdvertiseHost string            // host written into box env URLs (e.g. "127.0.0.1" or "host.docker.internal")
	Keys          map[string]string // route name -> real API key
	Upstreams     map[string]string // optional route name -> upstream base URL overrides
}

// CardUsage is the API usage the proxy saw for one card.
type CardUsage struct {
	Model        string `json:"model,omitempty"`
	Requests     int    `json:"requests"`
	InputTokens  int64  `json:"input_tokens"` // all of them, cached ones included
	CachedTokens int64  `json:"cached_tokens"`
	OutputTokens int64  `json:"output_tokens"`
}

// routeKeys names the environment variable that holds each route's API key.
var routeKeys = map[string]string{
	"anthropic":  "ANTHROPIC_API_KEY",
	"openai":     "OPENAI_API_KEY",
	"gemini":     "GEMINI_API_KEY",
	"openrouter": "OPENROUTER_API_KEY",
}

// agentRoutes are the routes that can serve each agent, the usual one first.
var agentRoutes = map[string][]string{
	"claude":   {"anthropic"},
	"codex":    {"openai", "compat"},
	"gemini":   {"gemini"},
	"opencode": {"openrouter", "anthropic", "openai", "gemini", "compat"},
}

// NeedKey says which variable to set before agent can work in a container,
// where the user's own login does not exist; nil when keys already serve it.
func NeedKey(agent string, keys map[string]string) error {
	key := MissingKey(agent, keys)
	if key == "" {
		return nil
	}
	return fmt.Errorf("%s in Docker needs an API key: export %s=... (it stays on this machine, sandboxes only get a placeholder). A subscription login works with --provider boat, or --provider local without isolation", agent, key)
}

// MissingKey names the variable to set before agent can work behind the
// proxy, or "" when keys already serve it.
func MissingKey(agent string, keys map[string]string) string {
	routes := agentRoutes[agent]
	if len(routes) == 0 || slices.ContainsFunc(routes, func(r string) bool { return keys[r] != "" }) {
		return ""
	}
	return routeKeys[routes[0]]
}

// KeysFromEnv collects the API keys set on this machine. Subscription tokens
// (CLAUDE_CODE_OAUTH_TOKEN) are never read (PRINCIPLES.md #3).
func KeysFromEnv() (keys, upstreams map[string]string) {
	keys, upstreams = map[string]string{}, map[string]string{}
	for route, name := range routeKeys {
		if v := strings.TrimSpace(os.Getenv(name)); v != "" {
			keys[route] = v
		}
	}
	if v := strings.TrimSpace(os.Getenv("GOOGLE_API_KEY")); v != "" && keys["gemini"] == "" {
		keys["gemini"] = v
	}
	if base := strings.TrimSpace(os.Getenv("TASKWING_OPENAI_BASE_URL")); base != "" {
		// Boxes call /v1/... themselves, and most people paste the URL with it.
		upstreams["compat"] = strings.TrimSuffix(strings.TrimRight(base, "/"), "/v1")
		// Ollama and vLLM accept any key.
		keys["compat"] = cmp.Or(strings.TrimSpace(os.Getenv("TASKWING_COMPAT_API_KEY")), "local-compat")
	}
	return keys, upstreams
}

// Proxy is a running host-side HTTP key-swapping reverse proxy.
type Proxy struct {
	srv           *http.Server
	ln            net.Listener
	advertiseHost string
	port          int
	keys          map[string]string
	upstreams     map[string]*url.URL

	mu     sync.Mutex
	tokens map[string]string // placeholder token -> cardID
	usage  map[string]*CardUsage
}

// Start creates and starts a Proxy. Call Close when the run finishes.
func Start(cfg Config) (*Proxy, error) {
	addr, host := cmp.Or(cfg.ListenAddr, "127.0.0.1:0"), cmp.Or(cfg.AdvertiseHost, "127.0.0.1")
	upstreams := map[string]*url.URL{}
	for _, m := range []map[string]string{DefaultUpstreams, cfg.Upstreams} {
		for name, raw := range m {
			u, err := url.Parse(raw)
			if err != nil {
				return nil, fmt.Errorf("upstream %s: %w", name, err)
			}
			upstreams[name] = u
		}
	}
	keys := map[string]string{}
	for k, v := range cfg.Keys {
		if strings.TrimSpace(v) != "" {
			keys[k] = v
		}
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("key proxy listen: %w", err)
	}
	tcpAddr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		ln.Close()
		return nil, errors.New("key proxy: non-TCP listener")
	}
	p := &Proxy{
		ln:            ln,
		advertiseHost: host,
		port:          tcpAddr.Port,
		keys:          keys,
		upstreams:     upstreams,
		tokens:        map[string]string{},
		usage:         map[string]*CardUsage{},
	}
	p.srv = &http.Server{
		Handler:           p,
		ReadHeaderTimeout: 30 * time.Second,
	}
	go func() { _ = p.srv.Serve(ln) }()
	return p, nil
}

// Close shuts down the proxy server.
func (p *Proxy) Close() error {
	if p == nil || p.srv == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return p.srv.Shutdown(ctx)
}

// BaseURL returns the base URL reachable from boxes (e.g. http://127.0.0.1:54321).
func (p *Proxy) BaseURL() string {
	return fmt.Sprintf("http://%s:%d", p.advertiseHost, p.port)
}

// IssueToken mints a per-card placeholder token (prefixed with "tw-proxy-")
// that authenticates requests from that card without revealing any real key.
func (p *Proxy) IssueToken(cardID string) string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	tok := "tw-proxy-" + hex.EncodeToString(b)
	p.mu.Lock()
	p.tokens[tok] = cardID
	p.mu.Unlock()
	return tok
}

// EnvForCard returns the placeholder environment variables for a worker box.
// Only routes with real keys configured on the host are exposed.
func (p *Proxy) EnvForCard(cardID string) map[string]string {
	if p == nil || len(p.keys) == 0 {
		return nil
	}
	tok := p.IssueToken(cardID)
	base := p.BaseURL()
	env := map[string]string{}
	if p.keys["anthropic"] != "" {
		env["ANTHROPIC_BASE_URL"] = base + "/anthropic"
		env["ANTHROPIC_API_KEY"] = tok
	}
	if p.keys["openai"] != "" {
		env["OPENAI_BASE_URL"] = base + "/openai/v1"
		env["OPENAI_API_KEY"] = tok
	}
	if p.keys["gemini"] != "" {
		env["GOOGLE_GEMINI_BASE_URL"] = base + "/gemini"
		env["GEMINI_API_KEY"] = tok
	}
	if p.keys["openrouter"] != "" {
		env["OPENROUTER_BASE_URL"] = base + "/openrouter/v1"
		env["OPENROUTER_API_KEY"] = tok
	}
	if p.keys["compat"] != "" && p.upstreams["compat"] != nil {
		env["OPENAI_BASE_URL"] = base + "/compat/v1"
		env["OPENAI_API_KEY"] = tok
	}
	return env
}

// Usage returns a snapshot of metered usage per card.
func (p *Proxy) Usage() map[string]CardUsage {
	out := map[string]CardUsage{}
	if p == nil {
		return out
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for k, u := range p.usage {
		out[k] = *u
	}
	return out
}

func (p *Proxy) matchToken(candidate string) (cardID string, ok bool) {
	if candidate == "" {
		return "", false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for tok, cid := range p.tokens {
		if subtle.ConstantTimeCompare([]byte(candidate), []byte(tok)) == 1 {
			return cid, true
		}
	}
	return "", false
}

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Path format: /<route>/<rest...>
	// Split on the escaped path so encoded slashes (%2F) inside segments stay encoded.
	trimmed := strings.TrimPrefix(r.URL.EscapedPath(), "/")
	rawRoute, rawRest, _ := strings.Cut(trimmed, "/")
	route, err := url.PathUnescape(rawRoute)
	if err != nil {
		http.Error(w, "unknown or unconfigured proxy route", http.StatusNotFound)
		return
	}
	upstream, ok := p.upstreams[route]
	realKey := p.keys[route]
	if !ok || realKey == "" {
		http.Error(w, "unknown or unconfigured proxy route", http.StatusNotFound)
		return
	}

	// Authenticate the box's placeholder token.
	candidate := extractPlaceholder(r)
	cardID, valid := p.matchToken(candidate)
	if !valid {
		http.Error(w, "invalid proxy token", http.StatusUnauthorized)
		return
	}

	p.record(cardID, func(u *CardUsage) { u.Requests++ })

	// Build upstream reverse proxy with real credential injected on the host.
	rp := &httputil.ReverseProxy{
		Director: func(req *http.Request) {
			req.URL.Scheme = upstream.Scheme
			req.URL.Host = upstream.Host
			req.URL.Path, req.URL.RawPath = joinUpstreamPath(upstream, rawRest)
			req.Host = upstream.Host
			// Go's transport then asks for gzip itself and unpacks it. Passed
			// on, the box's own header brings back bytes nobody here can meter.
			req.Header.Del("Accept-Encoding")
			injectKey(req, route, realKey)
		},
		ModifyResponse: func(resp *http.Response) error {
			if resp.Body != nil && resp.StatusCode >= 200 && resp.StatusCode < 300 {
				resp.Body = &meterReader{ReadCloser: resp.Body, proxy: p, cardID: cardID}
			}
			return nil
		},
	}
	// Without this the server closes the request's body once the answer starts.
	// If forwarding is still reading its end, that cuts the answer off.
	_ = http.NewResponseController(w).EnableFullDuplex()
	rp.ServeHTTP(w, r)
}

func joinUpstreamPath(upstream *url.URL, rawRest string) (path, rawPath string) {
	rawBase := strings.TrimRight(upstream.EscapedPath(), "/")
	if rawRest != "" {
		rawPath = rawBase + "/" + rawRest
	} else {
		rawPath = rawBase
	}
	path, err := url.PathUnescape(rawPath)
	if err != nil {
		basePath := strings.TrimRight(upstream.Path, "/")
		if rawRest != "" {
			return basePath + "/" + rawRest, ""
		}
		return basePath, ""
	}
	if rawPath == path {
		rawPath = ""
	}
	return path, rawPath
}

func extractPlaceholder(r *http.Request) string {
	if k := r.Header.Get("x-api-key"); k != "" {
		return k
	}
	if k := r.Header.Get("x-goog-api-key"); k != "" {
		return k
	}
	if auth := r.Header.Get("Authorization"); auth != "" {
		if tok, ok := strings.CutPrefix(auth, "Bearer "); ok {
			return strings.TrimSpace(tok)
		}
	}
	if q := r.URL.Query().Get("key"); q != "" {
		return q
	}
	return ""
}

func injectKey(req *http.Request, route, realKey string) {
	switch route {
	case "anthropic":
		req.Header.Set("x-api-key", realKey)
		if req.Header.Get("Authorization") != "" {
			req.Header.Set("Authorization", "Bearer "+realKey)
		}
	case "gemini":
		req.Header.Set("x-goog-api-key", realKey)
		req.Header.Del("Authorization") // the placeholder
		q := req.URL.Query()
		if q.Has("key") {
			q.Set("key", realKey)
			req.URL.RawQuery = q.Encode()
		}
	default: // openai, openrouter, compat
		req.Header.Set("Authorization", "Bearer "+realKey)
		req.Header.Del("x-api-key")
	}
}

func (p *Proxy) record(cardID string, f func(*CardUsage)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.usage[cardID] == nil {
		p.usage[cardID] = &CardUsage{}
	}
	f(p.usage[cardID])
}

// meterReader passes a response through and picks out the usage it reports,
// line by line: an answer of any length ends with its usage.
type meterReader struct {
	io.ReadCloser
	proxy  *Proxy
	cardID string
	line   []byte
	seen   CardUsage
	done   bool
}

// maxMeterLine bounds what is kept of one line (or of one JSON body).
const maxMeterLine = 8 << 20

func (m *meterReader) Read(p []byte) (int, error) {
	n, err := m.ReadCloser.Read(p)
	for b := p[:n]; len(b) > 0; {
		i := bytes.IndexByte(b, '\n')
		end := i + 1
		if i < 0 {
			end = len(b)
		}
		if len(m.line)+end <= maxMeterLine {
			m.line = append(m.line, b[:end]...)
		}
		b = b[end:]
		// A line of a JSON body is not an event: keep it until the body ends.
		if i >= 0 && !bytes.HasPrefix(bytes.TrimSpace(m.line), []byte("{")) {
			m.take()
		}
	}
	if err != nil {
		m.finish()
	}
	return n, err
}

func (m *meterReader) Close() error {
	m.finish()
	return m.ReadCloser.Close()
}

func (m *meterReader) finish() {
	if m.done {
		return
	}
	m.done = true
	m.take()
	m.proxy.record(m.cardID, func(u *CardUsage) {
		if m.seen.Model != "" {
			u.Model = m.seen.Model
		}
		u.InputTokens += m.seen.InputTokens
		u.CachedTokens += m.seen.CachedTokens
		u.OutputTokens += m.seen.OutputTokens
	})
}

// take reads the usage in the pending line. Counts grow over a stream, so the
// highest of each is the total.
func (m *meterReader) take() {
	line := bytes.TrimSpace(bytes.TrimPrefix(bytes.TrimSpace(m.line), []byte("data:")))
	if len(line) > 0 && line[0] == '{' {
		u := parseUsage(line)
		if u.Model != "" {
			m.seen.Model = u.Model
		}
		m.seen.InputTokens = max(m.seen.InputTokens, u.InputTokens)
		m.seen.CachedTokens = max(m.seen.CachedTokens, u.CachedTokens)
		m.seen.OutputTokens = max(m.seen.OutputTokens, u.OutputTokens)
	}
	m.line = m.line[:0]
}

type cachedTokens struct {
	Cached int64 `json:"cached_tokens"`
}

// usageBody is where the APIs put a model and its usage: at the top (most
// answers), in "message" (Anthropic streams) or in "response" (OpenAI
// Responses streams).
type usageBody struct {
	Model string `json:"model"`
	Usage struct {
		Input         int64        `json:"input_tokens"`
		CacheCreation int64        `json:"cache_creation_input_tokens"` // Anthropic: not part of input_tokens
		CacheRead     int64        `json:"cache_read_input_tokens"`     // Anthropic: not part of input_tokens
		InputDetails  cachedTokens `json:"input_tokens_details"`
		Output        int64        `json:"output_tokens"`
		Prompt        int64        `json:"prompt_tokens"`
		PromptDetails cachedTokens `json:"prompt_tokens_details"`
		Completion    int64        `json:"completion_tokens"`
	} `json:"usage"`
}

func parseUsage(data []byte) CardUsage {
	var body struct {
		usageBody
		Message  usageBody `json:"message"`
		Response usageBody `json:"response"`
		Gemini   struct {
			Prompt     int64 `json:"promptTokenCount"`
			Cached     int64 `json:"cachedContentTokenCount"`
			Candidates int64 `json:"candidatesTokenCount"`
			Thoughts   int64 `json:"thoughtsTokenCount"` // not part of candidatesTokenCount
		} `json:"usageMetadata"`
	}
	if json.Unmarshal(data, &body) != nil {
		return CardUsage{}
	}
	out := CardUsage{InputTokens: body.Gemini.Prompt, CachedTokens: body.Gemini.Cached, OutputTokens: body.Gemini.Candidates + body.Gemini.Thoughts}
	for _, b := range []usageBody{body.usageBody, body.Message, body.Response} {
		if b.Model != "" {
			out.Model = b.Model
		}
		u := b.Usage
		out.InputTokens = max(out.InputTokens, u.Input+u.CacheCreation+u.CacheRead, u.Prompt)
		out.CachedTokens = max(out.CachedTokens, u.CacheRead, u.InputDetails.Cached, u.PromptDetails.Cached)
		out.OutputTokens = max(out.OutputTokens, u.Output, u.Completion)
	}
	return out
}
