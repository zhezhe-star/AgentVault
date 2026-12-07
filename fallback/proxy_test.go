package main

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const testKey = "sk-test-secret-key-for-fallback-tests"

// recordedRequest is what the fake upstream saw.
type recordedRequest struct {
	path    string
	headers http.Header
	body    []byte
}

// newTestProxy starts a fake DeepSeek upstream (one handler for both
// protocol bases) and a proxy pointed at it.
func newTestProxy(t *testing.T, upstream http.HandlerFunc) (*httptest.Server, *[]recordedRequest) {
	t.Helper()
	var seen []recordedRequest
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		seen = append(seen, recordedRequest{path: r.URL.Path, headers: r.Header.Clone(), body: body})
		upstream(w, r)
	}))
	t.Cleanup(up.Close)

	p := newProxy("deepseek-flash", up.URL+"/anthropic", up.URL+"/v1", testKey)
	ts := httptest.NewServer(requestLog(p))
	t.Cleanup(ts.Close)
	return ts, &seen
}

func post(t *testing.T, url, path, body string, extraHeader http.Header) *http.Response {
	t.Helper()
	return postWith(t, http.DefaultClient, url, path, body, extraHeader)
}

func postWith(t *testing.T, client *http.Client, url, path, body string, extraHeader http.Header) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	for k, vv := range extraHeader {
		for _, v := range vv {
			req.Header.Add(k, v)
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func bodyString(t *testing.T, resp *http.Response) string {
	t.Helper()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestNonStreamForwarding(t *testing.T) {
	ts, seen := newTestProxy(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		io.WriteString(w, `{"ok":true}`)
	})

	for _, path := range []string{"/v1/messages", "/v1/chat/completions", "/v1/responses"} {
		resp := post(t, ts.URL, path, `{"model":"deepseek-flash","input":"hi"}`, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: status %d", path, resp.StatusCode)
		}
		if got := bodyString(t, resp); got != `{"ok":true}` {
			t.Fatalf("%s: body %q", path, got)
		}
		if resp.Header.Get("x-agentvault-route") != "fallback/deepseek/deepseek-flash" {
			t.Fatalf("%s: route header %q", path, resp.Header.Get("x-agentvault-route"))
		}
	}
	if len(*seen) != 3 {
		t.Fatalf("upstream saw %d requests", len(*seen))
	}
}

// Each route must land on its protocol base with the right credential header.
func TestProtocolRoutingAndHeaders(t *testing.T) {
	ts, seen := newTestProxy(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	resp := post(t, ts.URL, "/v1/messages", `{"model":"deepseek-flash"}`, nil)
	bodyString(t, resp)
	r := (*seen)[0]
	if !strings.HasSuffix(r.path, "/anthropic/v1/messages") {
		t.Fatalf("anthropic path %q", r.path)
	}
	if got := r.headers.Get("x-api-key"); got != testKey {
		t.Fatalf("anthropic x-api-key %q", got)
	}
	if got := r.headers.Get("anthropic-version"); got != "2023-06-01" {
		t.Fatalf("anthropic-version %q", got)
	}
	if r.headers.Get("Authorization") != "" {
		t.Fatal("anthropic route must not carry Authorization")
	}

	resp = post(t, ts.URL, "/v1/chat/completions", `{"model":"deepseek-flash"}`, nil)
	bodyString(t, resp)
	r = (*seen)[1]
	if got := r.headers.Get("Authorization"); got != "Bearer "+testKey {
		t.Fatalf("openai Authorization %q", got)
	}
	if r.headers.Get("x-api-key") != "" {
		t.Fatal("openai route must not carry x-api-key")
	}

	// Client-set extra headers must not reach upstream. (User-Agent is not
	// forwarded either; the Go transport stamps its own default when the
	// request leaves with none set, so it is asserted separately below.)
	resp = post(t, ts.URL, "/v1/chat/completions", `{"model":"deepseek-flash"}`, http.Header{
		"X-Custom-Junk":      {"nope"},
		"User-Agent":         {"evil-client/1.0"},
		"X-Forwarded-For":    {"1.2.3.4"},
		"X-Agentvault-Route": {"spoofed"},
	})
	bodyString(t, resp)
	r = (*seen)[2]
	if strings.Contains(r.headers.Get("User-Agent"), "evil-client") {
		t.Fatal("client User-Agent reached upstream")
	}
	for _, h := range []string{"X-Custom-Junk", "X-Forwarded-For", "X-Agentvault-Route"} {
		if r.headers.Get(h) != "" {
			t.Fatalf("client header %s reached upstream", h)
		}
	}
}

func TestModelRewrite(t *testing.T) {
	ts, seen := newTestProxy(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	// auto gateway names and another provider's name are rewritten.
	for _, model := range []string{"auto", "auto-deep", "auto-bg", "glm-5.3-flash"} {
		resp := post(t, ts.URL, "/v1/messages", `{"model":"`+model+`","x":1}`, nil)
		bodyString(t, resp)
	}
	// DeepSeek names pass through.
	for _, model := range []string{"deepseek-flash", "deepseek-v4-pro"} {
		resp := post(t, ts.URL, "/v1/messages", `{"model":"`+model+`"}`, nil)
		bodyString(t, resp)
	}

	want := []string{
		"deepseek-flash", "deepseek-flash", "deepseek-flash", "deepseek-flash",
		"deepseek-flash", "deepseek-v4-pro",
	}
	for i, r := range *seen {
		var got struct {
			Model string `json:"model"`
			X     *int   `json:"x"`
		}
		if err := json.Unmarshal(r.body, &got); err != nil {
			t.Fatalf("req %d: body %q: %v", i, r.body, err)
		}
		if got.Model != want[i] {
			t.Fatalf("req %d: model %q, want %q", i, got.Model, want[i])
		}
		if i == 0 && got.X == nil {
			t.Fatal("rewrite dropped sibling fields")
		}
	}
}

func TestStreamPassthrough(t *testing.T) {
	upstreamPayload := "event: one\n\n" + strings.Repeat("event: chunk\n\n", 200)
	ts, _ := newTestProxy(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		f := w.(http.Flusher)
		for _, chunk := range strings.SplitAfter(upstreamPayload, "\n\n")[:1] {
			io.WriteString(w, chunk)
			f.Flush()
		}
		// Simulate incremental generation with delays so the client sees
		// bytes before the response ends.
		rest := strings.SplitAfter(upstreamPayload, "\n\n")[1:]
		for _, chunk := range rest[:len(rest)/2] {
			io.WriteString(w, chunk)
			f.Flush()
		}
	})

	resp := post(t, ts.URL, "/v1/messages", `{"model":"auto","stream":true}`, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if got := resp.Header.Get("Content-Type"); got != "text/event-stream" {
		t.Fatalf("content-type %q", got)
	}
	reader := bufio.NewReader(resp.Body)
	first, err := reader.ReadString('\n')
	if err != nil || first != "event: one\n" {
		t.Fatalf("first event %q err %v", first, err)
	}
	n := 1
	for {
		_, err = reader.ReadString('\n')
		if err != nil {
			break
		}
		n++
	}
	if n < 100 {
		t.Fatalf("only %d lines received", n)
	}
}

func TestUpstreamErrorStatusRelayed(t *testing.T) {
	ts, _ := newTestProxy(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, `{"error":{"message":"bad key"}}`)
	})
	resp := post(t, ts.URL, "/v1/messages", `{"model":"auto"}`, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if got := bodyString(t, resp); got != `{"error":{"message":"bad key"}}` {
		t.Fatalf("body %q", got)
	}
}

func TestUpstreamDownReturns502(t *testing.T) {
	p := newProxy("deepseek-flash", "http://127.0.0.1:1/anthropic", "http://127.0.0.1:1/v1", testKey)
	ts := httptest.NewServer(p)
	defer ts.Close()
	resp := post(t, ts.URL, "/v1/messages", `{"model":"auto"}`, nil)
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if got := bodyString(t, resp); strings.Contains(got, testKey) {
		t.Fatal("502 body contains key")
	}
}

func TestRedirectNotFollowed(t *testing.T) {
	// A 302 from upstream must be relayed, not followed: following it would
	// re-send the Authorization header to the redirect target.
	redirectTo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		io.WriteString(w, `{"leaked":true}`)
	}))
	defer redirectTo.Close()
	ts, _ := newTestProxy(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("hop") != "" {
			w.WriteHeader(http.StatusOK)
			io.WriteString(w, `{"leaked":true}`)
			return
		}
		w.Header().Set("Location", redirectTo.URL+"/?hop=1")
		w.WriteHeader(http.StatusFound)
	})
	noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp := postWith(t, noFollow, ts.URL, "/v1/messages", `{"model":"auto"}`, nil)
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("status %d, want 302 relayed", resp.StatusCode)
	}
	bodyString(t, resp)
}

func TestBodyTooLarge(t *testing.T) {
	// The cap must match the main proxy's: never reject what the primary
	// route accepts.
	if maxBodyBytes != 32<<20 {
		t.Fatalf("maxBodyBytes = %d, want 32MB", maxBodyBytes)
	}
	ts, _ := newTestProxy(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) })
	big := `{"model":"auto","pad":"` + strings.Repeat("a", maxBodyBytes+1) + `"}`
	resp := post(t, ts.URL, "/v1/messages", big, nil)
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("status %d", resp.StatusCode)
	}
}

func TestUnknownPathAndMethod(t *testing.T) {
	ts, _ := newTestProxy(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) })
	resp := post(t, ts.URL, "/v1/nope", `{}`, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("path status %d", resp.StatusCode)
	}
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/v1/messages", nil)
	hr, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if hr.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("method status %d", hr.StatusCode)
	}
	bodyString(t, hr)
}

func TestLogsDoNotContainKey(t *testing.T) {
	var logs strings.Builder
	p := newProxy("deepseek-flash", "http://127.0.0.1:1/anthropic", "http://127.0.0.1:1/v1", testKey)
	ts := httptest.NewServer(requestLogWithOutput(p, &logs))
	defer ts.Close()

	// Upstream is unreachable (worst case) and the request body embeds the
	// key; neither may surface in the log line.
	resp := post(t, ts.URL, "/v1/messages", `{"model":"auto","prompt":"`+testKey+`"}`, nil)
	bodyString(t, resp)

	logged := logs.String()
	if strings.Contains(logged, testKey) || strings.Contains(logged, "prompt") {
		t.Fatalf("log leaked request content: %q", logged)
	}
	want := "POST /v1/messages 502"
	if !strings.Contains(logged, want) || !strings.Contains(logged, "model=auto") {
		t.Fatalf("log line %q missing %q / model name", logged, want)
	}
}

func TestResponseHeaderNotLoggedWithKey(t *testing.T) {
	var logs strings.Builder
	// Upstream echoes a set-Cookie style header carrying the key: response
	// headers must not be logged either.
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Upstream-Header", "Bearer "+testKey)
		w.WriteHeader(200)
	}))
	defer up.Close()
	p := newProxy("deepseek-flash", up.URL+"/anthropic", up.URL+"/v1", testKey)
	ts := httptest.NewServer(requestLogWithOutput(p, &logs))
	defer ts.Close()

	resp := post(t, ts.URL, "/v1/messages", `{"model":"auto"}`, nil)
	bodyString(t, resp)
	if strings.Contains(logs.String(), testKey) {
		t.Fatalf("log leaked response header value: %q", logs.String())
	}
}

func TestLoopbackOnly(t *testing.T) {
	for _, addr := range []string{"0.0.0.0:8789", "192.168.1.5:8789", "[::]:8789", "8789", "example.com:8789"} {
		if err := loopbackAddrOnly(addr); err == nil {
			t.Fatalf("accepted non-loopback address %q", addr)
		}
	}
	for _, addr := range []string{"127.0.0.1:8789", "localhost:8789", "[::1]:8789"} {
		if err := loopbackAddrOnly(addr); err != nil {
			t.Fatalf("rejected loopback address %q: %v", addr, err)
		}
	}
}

func TestLoadKeyMissingEntry(t *testing.T) {
	if _, err := loadKey("agentvault", "nonexistent/probe-for-tests"); err == nil {
		t.Fatal("expected error for missing keychain entry")
	}
}
