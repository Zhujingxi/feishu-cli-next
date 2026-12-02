package proxy

import (
	"crypto/tls"
	"crypto/x509"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRecordingProxy_HTTPSConnectSafetyAndReplay(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/open-apis/calendar/v4/calendars":
			_, _ = w.Write([]byte(`{"code":0,"data":{"calendar_list":[{"calendar_id":"primary"}]}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/open-apis/task/v2/tasks":
			_, _ = w.Write([]byte(`{"code":0,"data":{"task":{"guid":"task_abc_123"}}}`))
		default:
			_, _ = w.Write([]byte(`{"code":0,"data":{}}`))
		}
	}))
	defer upstream.Close()

	dir := t.TempDir()
	rp, err := Start(Options{
		Mode:             ModeLive,
		WorkDir:          dir,
		ProtectedIDs:     []string{"doc_static_protected"},
		BlockDeletes:     true,
		UpstreamOverride: upstream.URL,
	})
	if err != nil {
		t.Fatalf("Start proxy: %v", err)
	}
	defer rp.Close()

	client := newProxiedClient(t, rp.Address(), rp.CAPath())

	// 1. HTTPS GET with UAT token -> forwarded and classified as user.
	req, _ := http.NewRequest(http.MethodGet, "https://open.feishu.cn/open-apis/calendar/v4/calendars", nil)
	req.Header.Set("Authorization", "Bearer u-fake-user-token")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("proxied GET failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(body), "primary") {
		t.Fatalf("unexpected GET response: status=%d body=%s", resp.StatusCode, string(body))
	}

	// 2. HTTPS POST task create with TAT -> forwarded, classified as bot, resource sniffed.
	req2, _ := http.NewRequest(http.MethodPost, "https://open.feishu.cn/open-apis/task/v2/tasks", strings.NewReader(`{"summary":"hi"}`))
	req2.Header.Set("Authorization", "Bearer t-fake-bot-token")
	resp2, err := client.Do(req2)
	if err != nil {
		t.Fatalf("proxied POST failed: %v", err)
	}
	_ = resp2.Body.Close()

	// 3. DELETE blocked by safety guard.
	reqDel, _ := http.NewRequest(http.MethodDelete, "https://open.feishu.cn/open-apis/drive/v1/files/doc_1", nil)
	respDel, err := client.Do(reqDel)
	if err != nil {
		t.Fatalf("proxied DELETE failed: %v", err)
	}
	_ = respDel.Body.Close()
	if respDel.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for blocked DELETE, got %d", respDel.StatusCode)
	}

	// 4. Mutation targeting protected static fixture ID blocked.
	reqMut, _ := http.NewRequest(http.MethodPatch, "https://open.feishu.cn/open-apis/docx/v1/documents/doc_static_protected/blocks", strings.NewReader(`{}`))
	respMut, err := client.Do(reqMut)
	if err != nil {
		t.Fatalf("proxied PATCH failed: %v", err)
	}
	_ = respMut.Body.Close()
	if respMut.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for protected static fixture mutation, got %d", respMut.StatusCode)
	}

	trace := rp.Trace()
	if len(trace) != 4 {
		t.Fatalf("expected 4 trace entries, got %d", len(trace))
	}
	if trace[0].Identity != "user" || trace[1].Identity != "bot" {
		t.Fatalf("unexpected identities: %q, %q", trace[0].Identity, trace[1].Identity)
	}
	if !trace[2].Blocked || !trace[3].Blocked {
		t.Fatalf("expected trace[2] and trace[3] to be marked blocked")
	}
	discovered := rp.DiscoveredResources()
	if len(discovered) != 1 || discovered[0].Kind != "task" || discovered[0].ID != "task_abc_123" {
		t.Fatalf("unexpected discovered resources: %+v", discovered)
	}

	// 5. Save cassette and replay offline (no upstream!).
	cassettePath := filepath.Join(dir, "cassette.json")
	if err := rp.SaveCassette(cassettePath, "S1"); err != nil {
		t.Fatalf("SaveCassette: %v", err)
	}
	loaded, err := LoadCassette(cassettePath)
	if err != nil {
		t.Fatalf("LoadCassette: %v", err)
	}

	replayProxy, err := Start(Options{
		Mode:     ModeReplay,
		WorkDir:  t.TempDir(),
		Cassette: loaded,
	})
	if err != nil {
		t.Fatalf("Start replay proxy: %v", err)
	}
	defer replayProxy.Close()

	replayClient := newProxiedClient(t, replayProxy.Address(), replayProxy.CAPath())
	reqR, _ := http.NewRequest(http.MethodGet, "https://open.feishu.cn/open-apis/calendar/v4/calendars", nil)
	respR, err := replayClient.Do(reqR)
	if err != nil {
		t.Fatalf("replay GET failed: %v", err)
	}
	bodyR, _ := io.ReadAll(respR.Body)
	_ = respR.Body.Close()
	if respR.StatusCode != 200 || !strings.Contains(string(bodyR), "primary") {
		t.Fatalf("unexpected replay response: status=%d body=%s", respR.StatusCode, string(bodyR))
	}
}

func newProxiedClient(t *testing.T, proxyAddr, caPath string) *http.Client {
	t.Helper()
	pemBytes, err := os.ReadFile(caPath)
	if err != nil {
		t.Fatalf("read CA: %v", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pemBytes) {
		t.Fatalf("failed to parse CA PEM")
	}
	proxyURL, err := url.Parse(proxyAddr)
	if err != nil {
		t.Fatalf("parse proxy URL: %v", err)
	}
	return &http.Client{
		Transport: &http.Transport{
			Proxy:           http.ProxyURL(proxyURL),
			TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
		},
	}
}

func TestSniffCreatedResourceSkipsFetchAndProtected(t *testing.T) {
	rp := &RecordingProxy{opts: Options{ProtectedIDs: []string{"doc_protected"}}}
	rp.sniffCreatedResource("/open-apis/docs_ai/v1/documents/doc_static/fetch", "user", []byte(`{"code":0,"data":{"document_id":"doc_static"}}`))
	rp.sniffCreatedResource("/open-apis/docs_ai/v1/documents", "user", []byte(`{"code":0,"data":{"document_id":"doc_protected"}}`))
	rp.sniffCreatedResource("/open-apis/docs_ai/v1/documents", "user", []byte(`{"code":0,"data":{"document_id":"doc_created"}}`))
	got := rp.DiscoveredResources()
	if len(got) != 1 || got[0].ID != "doc_created" || got[0].Kind != "doc" {
		t.Fatalf("unexpected discovered resources: %+v", got)
	}
}
