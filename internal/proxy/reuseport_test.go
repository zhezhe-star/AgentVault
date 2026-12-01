//go:build unix

package proxy

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"sync"
	"syscall"
	"testing"
	"time"
)

// TestReusePortHandoverNoRefusal pins the deploy hot-handoff primitive: a
// replacement listener with SO_REUSEPORT binds the port while the old one is
// still serving, and every request during the overlap window — and across
// the old server's graceful drain — is answered, never refused.
func TestReusePortHandoverNoRefusal(t *testing.T) {
	// Old-style listener: this is what the replacement must coexist with.
	ln1, err := listenReusePort("127.0.0.1:0")
	if err != nil {
		t.Fatalf("old listen: %v", err)
	}
	defer ln1.Close()
	addr := ln1.Addr().String()

	slow := make(chan struct{})
	mux1 := http.NewServeMux()
	mux1.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		<-slow // one in-flight request is still being served
		w.WriteHeader(http.StatusOK)
	})
	srv1 := &http.Server{Handler: mux1}
	go func() { _ = srv1.Serve(ln1) }()

	// Replacement binds the same port beside the live old listener.
	ln2, err := listenReusePort(addr)
	if err != nil {
		t.Fatalf("replacement listen on %s: %v (SO_REUSEPORT overlap failed)", addr, err)
	}
	defer ln2.Close()
	mux2 := http.NewServeMux()
	mux2.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	srv2 := &http.Server{Handler: mux2}
	go func() { _ = srv2.Serve(ln2) }()

	client := &http.Client{Timeout: 5 * time.Second}

	// Hammer the port across the handoff: while both listeners are up and
	// while the old server drains (one slow request in flight).
	var wg sync.WaitGroup
	total, failures := 200, 0
	var mu sync.Mutex
	for i := 0; i < total; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := client.Get("http://" + addr + "/healthz")
			if err != nil {
				mu.Lock()
				failures++
				mu.Unlock()
				return
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				mu.Lock()
				failures++
				mu.Unlock()
			}
		}()
	}
	time.Sleep(20 * time.Millisecond) // some requests land in the overlap window
	close(slow)                       // release the in-flight request, drain old
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv1.Shutdown(shutdownCtx) // graceful: closes listener, waits in-flight
	wg.Wait()

	if failures != 0 {
		t.Fatalf("%d/%d requests failed across the handover (want 0)", failures, total)
	}

	// Post-handover sanity: only the replacement is listening.
	resp, err := client.Get("http://" + addr + "/healthz")
	if err != nil {
		t.Fatalf("post-handover request: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("post-handover status %d", resp.StatusCode)
	}
}

// TestReusePortDoubleBindDetected documents the fallback trigger: a plain
// (non-REUSEPORT) socket on the port blocks the overlap bind, which is
// exactly when deploy.Run falls back to stop→start (first upgrade from a
// pre-REUSEPORT binary).
func TestReusePortDoubleBindDetected(t *testing.T) {
	plain, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("plain listen: %v", err)
	}
	defer plain.Close()
	if _, err := listenReusePort(plain.Addr().String()); err == nil {
		t.Fatal("expected EADDRINUSE against a plain-bind socket")
	} else {
		t.Logf("overlap bind rejected as expected: %v", err)
	}
	_ = fmt.Sprint(syscall.SOL_SOCKET) // keep the syscall import on all unixes
}
