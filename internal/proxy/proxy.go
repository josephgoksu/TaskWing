// Package proxy runs a host-side API key proxy for sandboxed workers
// (PRINCIPLES.md #3). Each card receives a unique placeholder token
// (tw-proxy-...) and a base URL pointing at this proxy. The proxy validates
// the placeholder, swaps in the real API key on the host, forwards the request
// upstream, and passively meters per-card requests and token usage.
//
// Subscription logins are never held by this proxy: API keys only.
package proxy

import (
	"bufio"
	"bytes"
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

// CardUsage records API usage observed by the proxy for one card.
type CardUsage struct {
	CardID       string `json:"card_id"`
	Provider     string `json:"provider,omitempty"`
	Model        string `json:"model,omitempty"`
	Requests     int    `json:"requests"`
	InputTokens  int64  `json:"input_tokens"`
	OutputTokens int64  `json:"output_tokens"`
}

// KeysFromEnv collects API keys available in the host environment.
// Subscription tokens (like CLAUDE_CODE_OAUTH_TOKEN) are intentionally never
// read by the key proxy (PRINCIPLES.md #3).
func KeysFromEnv() (keys map[string]string, upstreams map[string]string) {
	keys = map[string]string{}
	upstreams = map[string]string{}
	envMap := map[string]string{
		"anthropic":  "ANTHROPIC_API_KEY",
		"openai":     "OPENAI_API_KEY",
		"gemini":     "GEMINI_API_KEY",
		"openrouter": "OPENROUTER_API_KEY",
		"compat":     "TASKWING_COMPAT_API_KEY",
	}
	for route, envKey := range envMap {
		if v := strings.TrimSpace(os.Getenv(envKey)); v != "" {
			keys[route] = v
		}
	}
	if keys["gemini"] == "" {
		if v := strings.TrimSpace(os.Getenv("GOOGLE_API_KEY")); v != "" {
			keys["gemini"] = v
		}
	}
	if base := strings.TrimSpace(os.Getenv("TASKWING_OPENAI_BASE_URL")); base != "" {
		upstreams["compat"] = strings.TrimRight(base, "/")
		if keys["compat"] == "" {
			// Local open-weight servers (Ollama, vLLM) often accept any bearer key.
			keys["compat"] = "local-compat"
		}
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
	addr := cfg.ListenAddr
	if addr == "" {
		addr = "127.0.0.1:0"
	}
	host := cfg.AdvertiseHost
	if host == "" {
		host = "127.0.0.1"
	}
	upstreams := map[string]*url.URL{}
	for name, raw := range DefaultUpstreams {
		u, err := url.Parse(raw)
		if err != nil {
			return nil, fmt.Errorf("upstream %s: %w", name, err)
		}
		upstreams[name] = u
	}
	for name, raw := range cfg.Upstreams {
		u, err := url.Parse(raw)
		if err != nil {
			return nil, fmt.Errorf("upstream %s: %w", name, err)
		}
		upstreams[name] = u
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

// HasKeys reports whether at least one API key is configured on the host.
func (p *Proxy) HasKeys() bool {
	return p != nil && len(p.keys) > 0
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
	if p.usage[cardID] == nil {
		p.usage[cardID] = &CardUsage{CardID: cardID}
	}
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
	trimmed := strings.TrimPrefix(r.URL.Path, "/")
	route, rest, _ := strings.Cut(trimmed, "/")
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

	p.recordRequest(cardID, route)

	// Build upstream reverse proxy with real credential injected on the host.
	rp := &httputil.ReverseProxy{
		Director: func(req *http.Request) {
			req.URL.Scheme = upstream.Scheme
			req.URL.Host = upstream.Host
			basePath := strings.TrimRight(upstream.Path, "/")
			if rest != "" {
				req.URL.Path = basePath + "/" + rest
			} else {
				req.URL.Path = basePath
			}
			req.Host = upstream.Host
			injectKey(req, route, realKey)
		},
		ModifyResponse: func(resp *http.Response) error {
			if resp.Body != nil && resp.StatusCode >= 200 && resp.StatusCode < 300 {
				resp.Body = &meterReader{
					rc:     resp.Body,
					cardID: cardID,
					route:  route,
					proxy:  p,
				}
			}
			return nil
		},
	}
	rp.ServeHTTP(w, r)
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

func (p *Proxy) recordRequest(cardID, route string) {
	p.mu.Lock()
	u := p.usage[cardID]
	if u == nil {
		u = &CardUsage{CardID: cardID}
		p.usage[cardID] = u
	}
	u.Requests++
	if u.Provider == "" {
		u.Provider = route
	}
	p.mu.Unlock()
}

func (p *Proxy) recordTokens(cardID, model string, inTok, outTok int64) {
	p.mu.Lock()
	u := p.usage[cardID]
	if u == nil {
		u = &CardUsage{CardID: cardID}
		p.usage[cardID] = u
	}
	if model != "" {
		u.Model = model
	}
	u.InputTokens += inTok
	u.OutputTokens += outTok
	p.mu.Unlock()
}

// meterReader passively inspects up to 256KB of response bytes to extract
// usage metadata without delaying or altering the stream.
type meterReader struct {
	rc     io.ReadCloser
	cardID string
	route  string
	proxy  *Proxy
	buf    bytes.Buffer
	done   bool
}

const maxMeterBytes = 256 * 1024

func (m *meterReader) Read(p []byte) (int, error) {
	n, err := m.rc.Read(p)
	if n > 0 && m.buf.Len() < maxMeterBytes {
		take := n
		if rem := maxMeterBytes - m.buf.Len(); take > rem {
			take = rem
		}
		m.buf.Write(p[:take])
	}
	if err == io.EOF && !m.done {
		m.parse()
	}
	return n, err
}

func (m *meterReader) Close() error {
	if !m.done {
		m.parse()
	}
	return m.rc.Close()
}

func (m *meterReader) parse() {
	m.done = true
	data := bytes.TrimSpace(m.buf.Bytes())
	if len(data) == 0 {
		return
	}
	// Try direct JSON body first (non-streaming responses).
	if bytes.HasPrefix(data, []byte("{")) {
		if model, in, out, ok := parseUsageJSON(data); ok {
			m.proxy.recordTokens(m.cardID, model, in, out)
			return
		}
	}
	// Otherwise scan SSE lines ("data: {...}") and accumulate usage events.
	var model string
	var inTok, outTok int64
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 64*1024), maxMeterBytes)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		payload, ok := strings.CutPrefix(line, "data:")
		if !ok {
			continue
		}
		payload = strings.TrimSpace(payload)
		if payload == "" || payload == "[DONE]" {
			continue
		}
		if mod, in, out, found := parseUsageJSON([]byte(payload)); found {
			if mod != "" {
				model = mod
			}
			// Anthropic sends input_tokens in message_start and final output_tokens in message_delta.
			if in > inTok {
				inTok = in
			}
			if out > outTok {
				outTok = out
			}
		}
	}
	if model != "" || inTok > 0 || outTok > 0 {
		m.proxy.recordTokens(m.cardID, model, inTok, outTok)
	}
}

func parseUsageJSON(data []byte) (model string, inTok, outTok int64, ok bool) {
	var body struct {
		Model string `json:"model"`
		Usage *struct {
			InputTokens      int64 `json:"input_tokens"`
			OutputTokens     int64 `json:"output_tokens"`
			PromptTokens     int64 `json:"prompt_tokens"`
			CompletionTokens int64 `json:"completion_tokens"`
		} `json:"usage"`
		Message *struct {
			Model string `json:"model"`
			Usage *struct {
				InputTokens  int64 `json:"input_tokens"`
				OutputTokens int64 `json:"output_tokens"`
			} `json:"usage"`
		} `json:"message"`
		UsageMetadata *struct {
			PromptTokenCount     int64 `json:"promptTokenCount"`
			CandidatesTokenCount int64 `json:"candidatesTokenCount"`
		} `json:"usageMetadata"`
	}
	if json.Unmarshal(data, &body) != nil {
		return "", 0, 0, false
	}
	model = body.Model
	if body.Usage != nil {
		inTok = max(body.Usage.InputTokens, body.Usage.PromptTokens)
		outTok = max(body.Usage.OutputTokens, body.Usage.CompletionTokens)
	}
	if body.Message != nil {
		if model == "" {
			model = body.Message.Model
		}
		if body.Message.Usage != nil {
			inTok = max(inTok, body.Message.Usage.InputTokens)
			outTok = max(outTok, body.Message.Usage.OutputTokens)
		}
	}
	if body.UsageMetadata != nil {
		inTok = max(inTok, body.UsageMetadata.PromptTokenCount)
		outTok = max(outTok, body.UsageMetadata.CandidatesTokenCount)
	}
	return model, inTok, outTok, model != "" || inTok > 0 || outTok > 0
}
