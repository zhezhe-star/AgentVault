//go:build unix

package main

// The serve command's half of the drain (12-18): runProxy runs the real
// proxy in this process, a streamed answer is in flight, SIGTERM arrives —
// and the pid record, which names the serving instance, is released the
// moment the drain starts rather than at exit. Otherwise a process that no
// longer serves could keep "proxy already running" (a fallback start, a
// rollback, the watchdog's rescue) at bay for the whole drain, with
// nothing answering on the port.

import (
	"bufio"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/zhezhe-star/AgentVault/internal/app"
	"github.com/zhezhe-star/AgentVault/internal/provider"
)

func TestRunProxyReleasesPidRecordWhenDrainStarts(t *testing.T) {
	cfg := sandboxConfig(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		f := w.(http.Flusher)
		for i := 0; i < 20; i++ { // ≈2s per answer
			fmt.Fprintf(w, "data: {\"i\":%d}\n\n", i)
			f.Flush()
			select {
			case <-time.After(100 * time.Millisecond):
			case <-r.Context().Done():
				return
			}
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
		f.Flush()
	}))
	defer upstream.Close()
	seedProxyStore(t, cfg, upstream.URL)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	opts := serveOptions{ShutdownTimeout: time.Minute, QuotaProvider: "bigmodel", DeepSeekProvider: "deepseek",
		AffinityTTL: time.Hour, EventsPath: filepath.Join(cfg.DataDir, "events.jsonl"), OffPeakFactor: 1.5}
	done := make(chan error, 1)
	go func() { done <- runProxy(cfg, addr, opts, false) }()

	base := "http://" + addr
	deadline := time.Now().Add(10 * time.Second)
	for {
		resp, err := http.Get(base + "/healthz")
		if err == nil {
			resp.Body.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("proxy never served /healthz on %s", base)
		}
		time.Sleep(20 * time.Millisecond)
	}
	self := os.Getpid()
	if readPid(cfg) != self {
		t.Fatalf("pid record = %d, want this serve process %d", readPid(cfg), self)
	}

	// One answer in flight, then the signal — to this process, which is
	// what runProxy's NotifyContext listens to.
	chunks := make(chan string, 64)
	streamErr := make(chan error, 1)
	go func() {
		resp, err := http.Post(base+"/v1/chat/completions", "application/json",
			strings.NewReader(`{"model":"test-model","stream":true,"messages":[]}`))
		if err != nil {
			streamErr <- err
			return
		}
		defer resp.Body.Close()
		r := bufio.NewReader(resp.Body)
		for {
			line, err := r.ReadString('\n')
			if strings.HasPrefix(line, "data:") {
				chunks <- strings.TrimSpace(line)
			}
			if err != nil {
				streamErr <- err
				return
			}
		}
	}()
	var got []string
	select {
	case c := <-chunks:
		if !strings.Contains(c, "\"i\":0") {
			t.Fatalf("first chunk = %q", c)
		}
		got = append(got, c)
	case err := <-streamErr:
		t.Fatalf("stream before the signal: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("no first chunk")
	}
	if err := syscall.Kill(self, syscall.SIGTERM); err != nil {
		t.Fatalf("SIGTERM: %v", err)
	}

	// The record is gone while the answer is still streaming and runProxy
	// has not returned: from here on, nothing on the port is this process.
	deadline = time.Now().Add(3 * time.Second)
	for readPid(cfg) != 0 {
		select {
		case err := <-done:
			t.Fatalf("runProxy returned (%v) while its answer was still streaming", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("pid record still names pid %d after the drain started", self)
		}
		time.Sleep(10 * time.Millisecond)
	}
	// The answer itself is untouched by all this.
readLoop:
	for {
		select {
		case c := <-chunks:
			got = append(got, c)
			if strings.Contains(c, "[DONE]") {
				break readLoop
			}
		case err := <-streamErr:
			t.Fatalf("stream cut after %d chunk(s): %v", len(got), err)
		case <-time.After(10 * time.Second):
			t.Fatalf("stream stalled at %d chunk(s)", len(got))
		}
	}
	if len(got) != 21 {
		t.Fatalf("got %d data lines, want 20 + [DONE]", len(got))
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("runProxy: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("runProxy did not return after its last request finished")
	}
}

// seedProxyStore registers one provider/key/model whose upstream is
// upstreamURL, the key in the (memory) secret backend.
func seedProxyStore(t *testing.T, cfg app.Config, upstreamURL string) {
	t.Helper()
	store, err := cfg.OpenStore()
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()
	if err := store.CreateProvider(provider.Provider{ID: "mockprov", Name: "Mock", BaseURL: upstreamURL}); err != nil {
		t.Fatalf("CreateProvider: %v", err)
	}
	if err := store.CreateKey(provider.Key{ID: "k1", ProviderID: "mockprov", SecretID: "ref", Status: provider.KeyActive, Weight: 1}); err != nil {
		t.Fatalf("CreateKey: %v", err)
	}
	if err := cfg.Secret.Set(cfg.Service, "mockprov/k1", "drain-test-key"); err != nil {
		t.Fatalf("secret set: %v", err)
	}
	if err := store.CreateModel(provider.Model{ID: "m1", ProviderID: "mockprov", KeyID: "k1", Name: "test-model", Upstream: "test-model"}); err != nil {
		t.Fatalf("CreateModel: %v", err)
	}
}
