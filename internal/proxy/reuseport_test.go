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
//
// Determinism notes (the first revision slept 20ms and fired 200 dials at
// once, which failed 2–70/200 under load — on a plain single listener too,
// so it never was a handoff property):
//   - macOS resets connections that overflow a listener's accept backlog
//     (kern.ipc.somaxconn, 128). The hammer therefore runs with bounded
//     parallelism, below the backlog, so it measures the handoff and not the
//     listen queue.
//   - One request is opened against the old server before the replacement
//     binds, so at least one request is genuinely in flight on the old
//     server across the drain (observed on macOS: every new connection goes
//     to the most recently bound listener, so without it the old server
//     would serve nothing here; Linux splits by 4-tuple hash).
//   - The old server is only shut down once every request has been picked
//     up by a handler: a connection still queued when the listener closes
//     is reset by the kernel — it was never accepted, so no server code
//     can drain it, and it is outside what this primitive can promise.
func TestReusePortHandoverNoRefusal(t *testing.T) {
	// Old-style listener: this is what the replacement must coexist with.
	ln1, err := listenReusePort("127.0.0.1:0")
	if err != nil {
		t.Fatalf("old listen: %v", err)
	}
	defer ln1.Close()
	addr := ln1.Addr().String()

	const hammer = 200
	slow := make(chan struct{})
	var mu sync.Mutex
	accepted := 0                    // requests picked up by either server's handler
	failures := 0                    // client-side errors or non-200 answers
	failureKinds := map[string]int{} // distinct client errors, for the report
	acceptedAll := make(chan struct{})
	noteAccepted := func() {
		mu.Lock()
		accepted++
		if accepted == hammer+1 { // +1: the request opened on the old server
			close(acceptedAll)
		}
		mu.Unlock()
	}
	noteFailure := func(kind string) {
		mu.Lock()
		failures++
		failureKinds[kind]++
		mu.Unlock()
	}
	oldEntered := make(chan struct{}, 1)
	mux1 := http.NewServeMux()
	mux1.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		noteAccepted()
		select {
		case oldEntered <- struct{}{}:
		default:
		}
		<-slow // every request the old server took is still in flight
		w.WriteHeader(http.StatusOK)
	})
	srv1 := &http.Server{Handler: mux1}
	go func() { _ = srv1.Serve(ln1) }()

	client := &http.Client{Timeout: 10 * time.Second}

	// One request is in flight on the old server before the handoff starts.
	inFlightDone := make(chan error, 1)
	go func() {
		resp, err := client.Get("http://" + addr + "/healthz")
		if err != nil {
			inFlightDone <- err
			return
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			inFlightDone <- fmt.Errorf("in-flight old-server request answered %d", resp.StatusCode)
			return
		}
		inFlightDone <- nil
	}()
	select {
	case <-oldEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("the request opened before the handoff never reached the old server")
	}

	// Replacement binds the same port beside the live old listener.
	ln2, err := listenReusePort(addr)
	if err != nil {
		t.Fatalf("replacement listen on %s: %v (SO_REUSEPORT overlap failed)", addr, err)
	}
	defer ln2.Close()
	mux2 := http.NewServeMux()
	mux2.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		noteAccepted()
		w.WriteHeader(http.StatusOK)
	})
	srv2 := &http.Server{Handler: mux2}
	go func() { _ = srv2.Serve(ln2) }()
	t.Cleanup(func() { _ = srv2.Close() })

	// Hammer the port across the handoff with bounded parallelism: while
	// both listeners are up, and while the old server drains its in-flight
	// requests.
	var wg sync.WaitGroup
	jobs := make(chan int)
	for w := 0; w < 64; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range jobs {
				resp, err := client.Get("http://" + addr + "/healthz")
				if err != nil {
					noteFailure(err.Error())
					continue
				}
				resp.Body.Close()
				if resp.StatusCode != http.StatusOK {
					noteFailure(fmt.Sprintf("status %d", resp.StatusCode))
				}
			}
		}()
	}
	for i := 0; i < hammer; i++ {
		jobs <- i
	}
	close(jobs)
	// Every request is now either served by the replacement or in flight on
	// the old server: release the old server's requests and drain it.
	select {
	case <-acceptedAll:
	case <-time.After(10 * time.Second):
		mu.Lock()
		got := accepted
		mu.Unlock()
		t.Fatalf("only %d/%d requests were accepted before the deadline", got, hammer+1)
	}
	close(slow)
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv1.Shutdown(shutdownCtx) // graceful: closes listener, waits in-flight
	wg.Wait()

	if failures != 0 {
		t.Fatalf("%d/%d requests failed across the handover (want 0): %v", failures, hammer, failureKinds)
	}
	// The request that was in flight on the old server completed across the
	// drain.
	if err := <-inFlightDone; err != nil {
		t.Fatalf("old-server in-flight request: %v", err)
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
