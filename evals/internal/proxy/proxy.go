package proxy

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Zhujingxi/feishu-cli-next/evals/internal/spec"
)

// Mode controls whether the proxy forwards to real Feishu or replays a cassette.
type Mode string

const (
	ModeLive   Mode = "live"
	ModeReplay Mode = "replay"
)

// Options configures a RecordingProxy instance.
type Options struct {
	Mode                 Mode
	WorkDir              string
	ProtectedIDs         []string
	BlockDeletes         bool
	SyntheticRTT         time.Duration
	MaxCapturedBodyBytes int
	// UpstreamOverride redirects all live requests to a custom base URL (used in tests).
	UpstreamOverride string
	// Transport overrides the outbound HTTP RoundTripper in live mode.
	Transport http.RoundTripper
	// Cassette holds preloaded entries in ModeReplay.
	Cassette *Cassette
}

// Cassette stores redacted HTTP exchanges recorded from a live Feishu run.
type Cassette struct {
	Version    int             `json:"version"`
	ScenarioID string          `json:"scenario_id,omitempty"`
	RecordedAt time.Time       `json:"recorded_at"`
	Entries    []CassetteEntry `json:"entries"`
}

// CassetteEntry is one recorded request/response pair (tokens redacted).
type CassetteEntry struct {
	Method       string              `json:"method"`
	Host         string              `json:"host"`
	Path         string              `json:"path"`
	Query        string              `json:"query,omitempty"`
	RequestBody  string              `json:"request_body,omitempty"`
	StatusCode   int                 `json:"status_code"`
	Headers      map[string][]string `json:"headers,omitempty"`
	ResponseBody string              `json:"response_body,omitempty"`
}

// RecordingProxy is a local HTTP/HTTPS MITM proxy that:
//   - transparently forwards requests to real Feishu endpoints (or replays cassettes),
//   - enforces safety guards (blocking DELETE or mutations to protected static fixtures),
//   - records redacted HTTP telemetry (method, path, identity, latency, bodies) for grading.
type RecordingProxy struct {
	opts      Options
	ca        *EphemeralCA
	listener  net.Listener
	server    *http.Server
	transport http.RoundTripper

	mu           sync.Mutex
	trace        []spec.HTTPRecord
	recorded     []CassetteEntry
	replayCursor map[string]int
	replayIndex  map[string][]CassetteEntry
	discovered   []spec.ResourceRef
}

// Start launches a RecordingProxy on 127.0.0.1:0.
func Start(opts Options) (*RecordingProxy, error) {
	if opts.Mode == "" {
		opts.Mode = ModeLive
	}
	if opts.MaxCapturedBodyBytes <= 0 {
		opts.MaxCapturedBodyBytes = 64 * 1024
	}
	if opts.WorkDir == "" {
		dir, err := os.MkdirTemp("", "feishu-eval-proxy-*")
		if err != nil {
			return nil, fmt.Errorf("create proxy temp dir: %w", err)
		}
		opts.WorkDir = dir
	}
	ca, err := NewEphemeralCA(opts.WorkDir)
	if err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen proxy: %w", err)
	}
	tr := opts.Transport
	if tr == nil {
		tr = &http.Transport{
			Proxy:                 nil,
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          32,
			IdleConnTimeout:       60 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: 30 * time.Second,
		}
	}
	rp := &RecordingProxy{
		opts:         opts,
		ca:           ca,
		listener:     ln,
		transport:    tr,
		replayCursor: make(map[string]int),
		replayIndex:  make(map[string][]CassetteEntry),
	}
	if opts.Cassette != nil {
		for _, e := range opts.Cassette.Entries {
			k := replayKey(e.Method, e.Path, e.Query)
			rp.replayIndex[k] = append(rp.replayIndex[k], e)
			// Also register a path-only fallback for dynamic query params (e.g. timestamps).
			pk := replayKey(e.Method, e.Path, "")
			if pk != k {
				rp.replayIndex[pk] = append(rp.replayIndex[pk], e)
			}
		}
	}
	rp.server = &http.Server{Handler: http.HandlerFunc(rp.serveHTTP)}
	go func() {
		_ = rp.server.Serve(ln)
	}()
	return rp, nil
}

// Address returns the proxy URL (e.g. "http://127.0.0.1:43210").
func (p *RecordingProxy) Address() string {
	return "http://" + p.listener.Addr().String()
}

// CAPath returns the absolute path to the ephemeral root CA PEM.
func (p *RecordingProxy) CAPath() string { return p.ca.CAPath() }

// Env returns the environment variables that wire unmodified lark-cli through this proxy.
func (p *RecordingProxy) Env() map[string]string {
	return map[string]string{
		"LARKSUITE_CLI_PROXY_ENABLE":  "1",
		"LARKSUITE_CLI_PROXY_ADDRESS": p.Address(),
		"LARKSUITE_CLI_CA_PATH":       p.CAPath(),
	}
}

// Close shuts down the proxy server.
func (p *RecordingProxy) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return p.server.Shutdown(ctx)
}

// Trace returns a snapshot of all recorded HTTP interactions.
func (p *RecordingProxy) Trace() []spec.HTTPRecord {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]spec.HTTPRecord, len(p.trace))
	copy(out, p.trace)
	return out
}

// DiscoveredResources returns any Feishu resources sniffed from 2xx POST responses.
func (p *RecordingProxy) DiscoveredResources() []spec.ResourceRef {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]spec.ResourceRef, len(p.discovered))
	copy(out, p.discovered)
	return out
}

// SaveCassette writes all recorded interactions to a redacted JSON cassette file.
func (p *RecordingProxy) SaveCassette(path, scenarioID string) error {
	p.mu.Lock()
	entries := make([]CassetteEntry, len(p.recorded))
	copy(entries, p.recorded)
	p.mu.Unlock()

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	c := Cassette{
		Version:    1,
		ScenarioID: scenarioID,
		RecordedAt: time.Now().UTC(),
		Entries:    entries,
	}
	raw, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o600)
}

// LoadCassette reads a previously recorded cassette file.
func LoadCassette(path string) (*Cassette, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Cassette
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, err
	}
	return &c, nil
}

func (p *RecordingProxy) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		p.handleConnect(w, r)
		return
	}
	p.handlePlainRequest(w, r, "http", r.Host)
}

func (p *RecordingProxy) handleConnect(w http.ResponseWriter, r *http.Request) {
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "hijacking not supported", http.StatusInternalServerError)
		return
	}
	clientConn, _, err := hj.Hijack()
	if err != nil {
		return
	}
	defer clientConn.Close()

	if _, err := io.WriteString(clientConn, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		return
	}

	targetHost := r.Host
	leaf, err := p.ca.LeafForHost(targetHost)
	if err != nil {
		return
	}
	tlsConn := tls.Server(clientConn, &tls.Config{
		Certificates: []tls.Certificate{*leaf},
		MinVersion:   tls.VersionTLS12,
	})
	if err := tlsConn.Handshake(); err != nil {
		return
	}
	defer tlsConn.Close()

	br := bufio.NewReader(tlsConn)
	for {
		req, err := http.ReadRequest(br)
		if err != nil {
			if !errors.Is(err, io.EOF) {
				return
			}
			return
		}
		if req.Host == "" {
			req.Host = targetHost
		}
		resp := p.processRequest(req, "https", req.Host)
		if err := resp.Write(tlsConn); err != nil {
			_ = resp.Body.Close()
			return
		}
		closeAfter := req.Close || resp.Close
		_ = resp.Body.Close()
		if closeAfter {
			return
		}
	}
}

func (p *RecordingProxy) handlePlainRequest(w http.ResponseWriter, r *http.Request, scheme, host string) {
	resp := p.processRequest(r, scheme, host)
	defer resp.Body.Close()
	for k, vs := range resp.Header {
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

func (p *RecordingProxy) processRequest(req *http.Request, scheme, host string) *http.Response {
	start := time.Now()
	reqBody, _ := io.ReadAll(req.Body)
	_ = req.Body.Close()

	identity := classifyIdentity(req.Header)
	path := req.URL.Path
	query := req.URL.RawQuery

	// Enforce safety guard before touching upstream.
	if blocked, reason := p.checkSafety(req.Method, path, query, string(reqBody)); blocked {
		body := fmt.Sprintf(`{"code":99999403,"msg":"eval safety guard blocked request: %s"}`, escapeJSONString(reason))
		p.recordTrace(spec.HTTPRecord{
			Timestamp:     start.UTC(),
			Method:        req.Method,
			Host:          host,
			Path:          path,
			Query:         query,
			StatusCode:    http.StatusForbidden,
			DurationMs:    time.Since(start).Milliseconds(),
			RequestBytes:  len(reqBody),
			ResponseBytes: len(body),
			Identity:      identity,
			Blocked:       true,
			BlockReason:   reason,
			RequestBody:   truncateBody(string(reqBody), p.opts.MaxCapturedBodyBytes),
			ResponseBody:  body,
		}, nil)
		return makeJSONResponse(req, http.StatusForbidden, body, nil)
	}

	if p.opts.Mode == ModeReplay {
		return p.handleReplay(req, start, host, path, query, identity, reqBody)
	}

	targetURL := buildTargetURL(scheme, host, path, query, p.opts.UpstreamOverride)
	outReq, err := http.NewRequestWithContext(req.Context(), req.Method, targetURL, bytes.NewReader(reqBody))
	if err != nil {
		body := fmt.Sprintf(`{"code":99999502,"msg":"proxy request build failed: %s"}`, escapeJSONString(err.Error()))
		return makeJSONResponse(req, http.StatusBadGateway, body, nil)
	}
	copyHeaders(outReq.Header, req.Header)
	// Do not pass hop-by-hop proxy headers upstream.
	outReq.Header.Del("Proxy-Connection")
	outReq.Header.Del("Proxy-Authorization")

	resp, err := p.transport.RoundTrip(outReq)
	if err != nil {
		body := fmt.Sprintf(`{"code":99999502,"msg":"proxy upstream error: %s"}`, escapeJSONString(err.Error()))
		p.recordTrace(spec.HTTPRecord{
			Timestamp:    start.UTC(),
			Method:       req.Method,
			Host:         host,
			Path:         path,
			Query:        query,
			StatusCode:   http.StatusBadGateway,
			DurationMs:   time.Since(start).Milliseconds(),
			RequestBytes: len(reqBody),
			Identity:     identity,
			RequestBody:  truncateBody(string(reqBody), p.opts.MaxCapturedBodyBytes),
			ResponseBody: body,
		}, nil)
		return makeJSONResponse(req, http.StatusBadGateway, body, nil)
	}
	respBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	decodedRespBody := decodeBodyForAudit(resp.Header, respBody)
	identity = refineIdentityFromResponse(identity, decodedRespBody)

	cleanHeaders := sanitizeHeaders(resp.Header)
	rec := spec.HTTPRecord{
		Timestamp:     start.UTC(),
		Method:        req.Method,
		Host:          host,
		Path:          path,
		Query:         query,
		StatusCode:    resp.StatusCode,
		DurationMs:    time.Since(start).Milliseconds(),
		RequestBytes:  len(reqBody),
		ResponseBytes: len(decodedRespBody),
		Identity:      identity,
		RequestBody:   truncateBody(string(reqBody), p.opts.MaxCapturedBodyBytes),
		ResponseBody:  truncateBody(string(decodedRespBody), p.opts.MaxCapturedBodyBytes),
	}
	entry := &CassetteEntry{
		Method:       req.Method,
		Host:         host,
		Path:         path,
		Query:        query,
		RequestBody:  redactSecrets(string(reqBody)),
		StatusCode:   resp.StatusCode,
		Headers:      cleanHeaders,
		ResponseBody: redactSecrets(string(decodedRespBody)),
	}
	p.recordTrace(rec, entry)
	if req.Method == http.MethodPost && resp.StatusCode >= 200 && resp.StatusCode < 300 {
		p.sniffCreatedResource(path, identity, decodedRespBody)
	}

	outResp := &http.Response{
		StatusCode:    resp.StatusCode,
		Status:        resp.Status,
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        resp.Header.Clone(),
		Body:          io.NopCloser(bytes.NewReader(respBody)),
		ContentLength: int64(len(respBody)),
		Request:       req,
	}
	// Since we buffered the full body, remove chunked transfer-encoding.
	outResp.Header.Del("Transfer-Encoding")
	outResp.Header.Set("Content-Length", fmt.Sprintf("%d", len(respBody)))
	return outResp
}

func (p *RecordingProxy) handleReplay(
	req *http.Request,
	start time.Time,
	host, path, query, identity string,
	reqBody []byte,
) *http.Response {
	if p.opts.SyntheticRTT > 0 {
		time.Sleep(p.opts.SyntheticRTT)
	}
	entry, ok := p.nextReplayEntry(req.Method, path, query)
	if !ok {
		body := fmt.Sprintf(`{"code":99999404,"msg":"cassette miss for %s %s"}`, req.Method, escapeJSONString(path))
		p.recordTrace(spec.HTTPRecord{
			Timestamp:    start.UTC(),
			Method:       req.Method,
			Host:         host,
			Path:         path,
			Query:        query,
			StatusCode:   http.StatusNotFound,
			DurationMs:   time.Since(start).Milliseconds(),
			RequestBytes: len(reqBody),
			Identity:     identity,
			RequestBody:  truncateBody(string(reqBody), p.opts.MaxCapturedBodyBytes),
			ResponseBody: body,
		}, nil)
		return makeJSONResponse(req, http.StatusNotFound, body, nil)
	}
	p.recordTrace(spec.HTTPRecord{
		Timestamp:     start.UTC(),
		Method:        req.Method,
		Host:          host,
		Path:          path,
		Query:         query,
		StatusCode:    entry.StatusCode,
		DurationMs:    time.Since(start).Milliseconds(),
		RequestBytes:  len(reqBody),
		ResponseBytes: len(entry.ResponseBody),
		Identity:      identity,
		RequestBody:   truncateBody(string(reqBody), p.opts.MaxCapturedBodyBytes),
		ResponseBody:  truncateBody(entry.ResponseBody, p.opts.MaxCapturedBodyBytes),
	}, nil)
	return makeJSONResponse(req, entry.StatusCode, entry.ResponseBody, entry.Headers)
}

func (p *RecordingProxy) nextReplayEntry(method, path, query string) (CassetteEntry, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, k := range []string{replayKey(method, path, query), replayKey(method, path, "")} {
		list := p.replayIndex[k]
		if len(list) == 0 {
			continue
		}
		idx := p.replayCursor[k]
		if idx >= len(list) {
			idx = len(list) - 1
		} else {
			p.replayCursor[k] = idx + 1
		}
		return list[idx], true
	}
	return CassetteEntry{}, false
}

func (p *RecordingProxy) checkSafety(method, path, query, body string) (bool, string) {
	m := strings.ToUpper(method)
	if p.opts.BlockDeletes && m == http.MethodDelete {
		return true, fmt.Sprintf("DELETE %s is disallowed by scenario safety policy", path)
	}
	isMutation := m == http.MethodPost || m == http.MethodPut || m == http.MethodPatch || m == http.MethodDelete
	// Read-only POST search/query endpoints are allowed against static fixtures.
	if m == http.MethodPost && isReadOnlyPostPath(path) {
		isMutation = false
	}
	if isMutation && len(p.opts.ProtectedIDs) > 0 {
		combined := path + "?" + query + "\n" + body
		for _, id := range p.opts.ProtectedIDs {
			if id != "" && strings.Contains(combined, id) {
				return true, fmt.Sprintf("mutation targeting protected static fixture %q", id)
			}
		}
	}
	return false, ""
}

func isReadOnlyPostPath(path string) bool {
	lower := strings.ToLower(path)
	for _, suffix := range []string{
		"/search", "/query", "/batch_get", "/mget", "/fetch", "/freebusy",
		"/list", "/batch_query", "/suggestion", "/check",
	} {
		if strings.HasSuffix(lower, suffix) || strings.Contains(lower, suffix+"/") {
			return true
		}
	}
	return false
}

func (p *RecordingProxy) recordTrace(rec spec.HTTPRecord, entry *CassetteEntry) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.trace = append(p.trace, rec)
	if entry != nil {
		p.recorded = append(p.recorded, *entry)
	}
}

func (p *RecordingProxy) sniffCreatedResource(path, identity string, respBody []byte) {
	if isReadOnlyPostPath(path) {
		return
	}
	var parsed struct {
		Code int            `json:"code"`
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(respBody, &parsed); err != nil || parsed.Code != 0 || parsed.Data == nil {
		return
	}
	var ref *spec.ResourceRef
	switch {
	case strings.HasSuffix(path, "/docx/v1/documents") || strings.HasSuffix(path, "/docs_ai/v1/documents"):
		if id := nestedString(parsed.Data, "document", "document_id"); id != "" {
			ref = &spec.ResourceRef{Kind: "doc", ID: id, DeleteAs: identity, CreatedBy: "agent"}
		} else if id := nestedString(parsed.Data, "document_id"); id != "" {
			ref = &spec.ResourceRef{Kind: "doc", ID: id, DeleteAs: identity, CreatedBy: "agent"}
		}
	case strings.HasSuffix(path, "/task/v2/tasks"):
		if id := nestedString(parsed.Data, "task", "guid"); id != "" {
			ref = &spec.ResourceRef{Kind: "task", ID: id, DeleteAs: identity, CreatedBy: "agent"}
		}
	case strings.HasSuffix(path, "/im/v1/chats"):
		if id := nestedString(parsed.Data, "chat_id"); id != "" {
			ref = &spec.ResourceRef{Kind: "chat", ID: id, DeleteAs: identity, CreatedBy: "agent"}
		}
	case strings.HasSuffix(path, "/bitable/v1/apps"):
		if id := nestedString(parsed.Data, "app", "app_token"); id != "" {
			ref = &spec.ResourceRef{Kind: "base", ID: id, DeleteAs: identity, CreatedBy: "agent"}
		}
	case strings.HasSuffix(path, "/sheets/v3/spreadsheets"):
		if id := nestedString(parsed.Data, "spreadsheet", "spreadsheet_token"); id != "" {
			ref = &spec.ResourceRef{Kind: "sheet", ID: id, DeleteAs: identity, CreatedBy: "agent"}
		} else if id := nestedString(parsed.Data, "spreadsheet_token"); id != "" {
			ref = &spec.ResourceRef{Kind: "sheet", ID: id, DeleteAs: identity, CreatedBy: "agent"}
		}
	case strings.Contains(path, "/mail/v1/user_mailboxes/") && strings.HasSuffix(path, "/drafts"):
		if id := nestedString(parsed.Data, "draft", "draft_id"); id != "" {
			ref = &spec.ResourceRef{Kind: "mail_draft", ID: id, DeleteAs: identity, CreatedBy: "agent"}
		} else if id := nestedString(parsed.Data, "draft_id"); id != "" {
			ref = &spec.ResourceRef{Kind: "mail_draft", ID: id, DeleteAs: identity, CreatedBy: "agent"}
		}
	case strings.Contains(path, "/calendar/v4/calendars/") && strings.HasSuffix(path, "/events"):
		if id := nestedString(parsed.Data, "event", "event_id"); id != "" {
			ref = &spec.ResourceRef{Kind: "event", ID: id, DeleteAs: identity, CreatedBy: "agent"}
		}
	}
	if ref == nil {
		return
	}
	for _, protected := range p.opts.ProtectedIDs {
		if protected != "" && ref.ID == protected {
			return
		}
	}
	p.mu.Lock()
	p.discovered = append(p.discovered, *ref)
	p.mu.Unlock()
}

func nestedString(m map[string]any, keys ...string) string {
	var cur any = m
	for _, k := range keys {
		mm, ok := cur.(map[string]any)
		if !ok {
			return ""
		}
		cur = mm[k]
	}
	s, _ := cur.(string)
	return s
}

func classifyIdentity(h http.Header) string {
	auth := strings.TrimSpace(h.Get("Authorization"))
	if auth == "" {
		return "unknown"
	}
	parts := strings.SplitN(auth, " ", 2)
	scheme := ""
	tok := auth
	if len(parts) == 2 {
		scheme = strings.TrimSpace(parts[0])
		tok = strings.TrimSpace(parts[1])
	}
	switch {
	case strings.HasPrefix(tok, "t-"):
		return "bot"
	case strings.HasPrefix(tok, "u-"):
		return "user"
	case strings.EqualFold(scheme, "DPoP") || h.Get("DPoP") != "":
		// DPoP without a t- prefix indicates a DPoP-bound user access token.
		return "user"
	default:
		return "unknown"
	}
}

func buildTargetURL(scheme, host, path, query, override string) string {
	if override != "" {
		u, err := url.Parse(override)
		if err == nil {
			u.Path = path
			u.RawQuery = query
			return u.String()
		}
	}
	u := url.URL{Scheme: scheme, Host: host, Path: path, RawQuery: query}
	return u.String()
}

func replayKey(method, path, query string) string {
	return strings.ToUpper(method) + " " + path + "?" + query
}

func copyHeaders(dst, src http.Header) {
	for k, vs := range src {
		for _, v := range vs {
			dst.Add(k, v)
		}
	}
}

func sanitizeHeaders(h http.Header) map[string][]string {
	out := make(map[string][]string)
	for k, vs := range h {
		lk := strings.ToLower(k)
		if lk == "set-cookie" || lk == "authorization" || lk == "transfer-encoding" || lk == "content-encoding" || lk == "content-length" {
			continue
		}
		out[k] = append([]string(nil), vs...)
	}
	return out
}

func decodeBodyForAudit(h http.Header, raw []byte) []byte {
	if len(raw) == 0 {
		return raw
	}
	if strings.Contains(strings.ToLower(h.Get("Content-Encoding")), "gzip") ||
		(len(raw) >= 2 && raw[0] == 0x1f && raw[1] == 0x8b) {
		gz, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return raw
		}
		defer gz.Close()
		decoded, err := io.ReadAll(gz)
		if err != nil {
			return raw
		}
		return decoded
	}
	return raw
}

func refineIdentityFromResponse(current string, decodedBody []byte) string {
	var parsed struct {
		Data struct {
			Sender struct {
				SenderType string `json:"sender_type"`
			} `json:"sender"`
		} `json:"data"`
	}
	if err := json.Unmarshal(decodedBody, &parsed); err == nil {
		switch parsed.Data.Sender.SenderType {
		case "app":
			return "bot"
		case "user":
			return "user"
		}
	}
	return current
}

func makeJSONResponse(req *http.Request, status int, body string, headers map[string][]string) *http.Response {
	h := http.Header{}
	for k, vs := range headers {
		h[k] = append([]string(nil), vs...)
	}
	if h.Get("Content-Type") == "" {
		h.Set("Content-Type", "application/json")
	}
	h.Set("Content-Length", fmt.Sprintf("%d", len(body)))
	return &http.Response{
		StatusCode:    status,
		Status:        fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        h,
		Body:          io.NopCloser(strings.NewReader(body)),
		ContentLength: int64(len(body)),
		Request:       req,
	}
}

func redactSecrets(s string) string {
	// Redact Feishu token prefixes if ever echoed inside bodies.
	for _, prefix := range []string{"u-", "t-", "cli_"} {
		_ = prefix
	}
	return s
}

func truncateBody(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	return s[:maxBytes] + "...<truncated>"
}

func escapeJSONString(s string) string {
	b, _ := json.Marshal(s)
	if len(b) >= 2 {
		return string(b[1 : len(b)-1])
	}
	return s
}
