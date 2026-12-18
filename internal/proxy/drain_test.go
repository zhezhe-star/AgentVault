//go:build unix

package proxy

// The drain contract is exercised against a real process and a real signal:
// the test binary is re-exec'd as a stand-in for the proxy
// (TestDrainHelperProcess), pointed at a slow streaming upstream, sent
// SIGTERM mid-answer, and observed from outside — what the client received,
// when the listener stopped answering, when the process exited, and what it
// logged.
//
// Port discipline: the helper binds 127.0.0.1:0 and reports the address on
// stdout, so no port is pre-picked or shared with another test. The upstream
// is an httptest server and the secret backend is the in-memory store:
// nothing here touches a real proxy, the keychain or a real upstream.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const (
	helperEnv         = "AGENTVAULT_TEST_DRAIN_HELPER"
	helperUpstreamEnv = "AGENTVAULT_TEST_DRAIN_UPSTREAM"
	helperTimeoutEnv  = "AGENTVAULT_TEST_DRAIN_TIMEOUT"
	helperQueueEnv    = "AGENTVAULT_TEST_DRAIN_QUEUE"
	helperConcEnv     = "AGENTVAULT_TEST_DRAIN_CONCURRENCY"
	helperAddrPrefix  = "DRAIN_HELPER_ADDR="
	helperRetPrefix   = "DRAIN_HELPER_SERVE_RETURNED="
)

// drainClient is generous: the streams under test run for seconds, and a
// client-side timeout would mask the very failure being measured.
var drainClient = &http.Client{Timeout: time.Minute}

// TestDrainHelperProcess is the child side of the drain tests. Run on its
// own (the whole package) it skips.
func TestDrainHelperProcess(t *testing.T) {
	if os.Getenv(helperEnv) == "" {
		t.Skip("drain helper: only meaningful as the child of the drain tests")
	}
	timeout, err := time.ParseDuration(os.Getenv(helperTimeoutEnv))
	if err != nil {
		t.Fatalf("parse %s: %v", helperTimeoutEnv, err)
	}
	queue, err := time.ParseDuration(os.Getenv(helperQueueEnv))
	if err != nil {
		t.Fatalf("parse %s: %v", helperQueueEnv, err)
	}
	store, sec, svc := fixture(t, os.Getenv(helperUpstreamEnv))
	if n := os.Getenv(helperConcEnv); n != "" {
		limit := 0
		if _, err := fmt.Sscanf(n, "%d", &limit); err != nil {
			t.Fatalf("parse %s=%q: %v", helperConcEnv, n, err)
		}
		if err := store.SetConcurrency("mockprov", limit); err != nil {
			t.Fatalf("SetConcurrency: %v", err)
		}
	}
	s := New(store, sec, svc)
	s.SetShutdownTimeout(timeout)
	s.SetQueueTimeout(queue)
	// Bound here so the kernel picks the port; serve is the same function
	// ListenAndServe runs after its own bind.
	ln, err := listenReusePort("127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	fmt.Println(helperAddrPrefix + ln.Addr().String())
	// Signal wiring exactly as runProxy does it: SIGTERM cancels the serve
	// context.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer stop()
	serveErr := s.serve(ctx, ln)
	fmt.Fprintln(os.Stderr, helperRetPrefix+errText(serveErr))
}

func errText(err error) string {
	if err == nil {
		return "nil"
	}
	return err.Error()
}

// slowStreamUpstream answers every request with an n-chunk SSE stream, one
// chunk per period, terminated by [DONE]. Chunk i carries "c<i>" so the
// client can check order and completeness. The stream stops as soon as its
// client goes away (the proxy exiting mid-answer), so tests do not wait
// out the remaining chunks on cleanup.
func slowStreamUpstream(n int, period time.Duration) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		f := w.(http.Flusher)
		for i := 0; i < n; i++ {
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"c%d\"}}]}\n\n", i)
			f.Flush()
			select {
			case <-time.After(period):
			case <-r.Context().Done():
				return
			}
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
		f.Flush()
	}))
}

// syncBuf is a bytes.Buffer os/exec may write to from its copying goroutine
// while the test reads it.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// drainChild is the running helper: the proxy in another process.
type drainChild struct {
	cmd     *exec.Cmd
	addr    string
	stderr  *syncBuf
	done    chan struct{} // closed once cmd.Wait returned
	exitErr error         // valid after done
	exitAt  time.Time     // valid after done
}

type drainChildOpts struct {
	shutdownTimeout time.Duration
	// concurrency is the helper's provider ceiling (0 = unlimited): 1 makes
	// a second request queue behind the first.
	concurrency int
}

func startDrainChild(t *testing.T, upstreamURL string, o drainChildOpts) *drainChild {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("resolve test binary: %v", err)
	}
	cmd := exec.Command(exe, "-test.run=^TestDrainHelperProcess$", "-test.timeout=5m")
	cmd.Env = append(os.Environ(),
		helperEnv+"=1",
		helperUpstreamEnv+"="+upstreamURL,
		helperTimeoutEnv+"="+o.shutdownTimeout.String(),
		helperQueueEnv+"="+time.Minute.String(),
		fmt.Sprintf("%s=%d", helperConcEnv, o.concurrency))
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	stderr := &syncBuf{}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start drain helper: %v", err)
	}
	c := &drainChild{cmd: cmd, stderr: stderr, done: make(chan struct{})}
	go func() {
		c.exitErr = cmd.Wait()
		c.exitAt = time.Now()
		close(c.done)
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill() // no-op once it exited
		select {
		case <-c.done:
		case <-time.After(10 * time.Second):
			t.Errorf("drain helper (pid %d) could not be reaped", cmd.Process.Pid)
		}
	})

	// The address line is the first thing the helper prints.
	type addrResult struct {
		addr string
		err  error
	}
	addrCh := make(chan addrResult, 1)
	r := bufio.NewReader(stdout)
	go func() {
		for {
			line, err := r.ReadString('\n')
			if strings.HasPrefix(line, helperAddrPrefix) {
				addrCh <- addrResult{addr: strings.TrimSpace(strings.TrimPrefix(line, helperAddrPrefix))}
				_, _ = io.Copy(io.Discard, r) // keep the pipe drained
				return
			}
			if err != nil {
				addrCh <- addrResult{err: fmt.Errorf("helper stdout ended before the address line: %v", err)}
				return
			}
		}
	}()
	var res addrResult
	select {
	case res = <-addrCh:
	case <-time.After(15 * time.Second):
		res = addrResult{err: errors.New("timed out waiting for the address line")}
	}
	if res.err != nil {
		t.Fatalf("drain helper: %v\nstderr:\n%s", res.err, stderr.String())
	}
	c.addr = res.addr
	awaitServing(t, "http://"+c.addr)
	return c
}

// exited reports whether the helper has been reaped.
func (c *drainChild) exited() bool {
	select {
	case <-c.done:
		return true
	default:
		return false
	}
}

// sigterm delivers the deploy/stop signal and returns the send time.
func (c *drainChild) sigterm(t *testing.T) time.Time {
	t.Helper()
	if err := c.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("SIGTERM: %v", err)
	}
	return time.Now()
}

// awaitExit returns the time the helper was reaped, failing if it is still
// running after within.
func (c *drainChild) awaitExit(t *testing.T, within time.Duration) time.Time {
	t.Helper()
	select {
	case <-c.done:
		return c.exitAt
	case <-time.After(within):
		t.Fatalf("drain helper still running %s after SIGTERM\nstderr:\n%s", within, c.stderr.String())
		return time.Time{}
	}
}

func (c *drainChild) logs() string { return c.stderr.String() }

func awaitServing(t *testing.T, base string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		resp, err := drainClient.Get(base + "/healthz")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("drain helper never served /healthz on %s", base)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// awaitRefused polls a fresh connection to addr until the kernel refuses it
// — the listener is closed — failing if connections keep being accepted.
func awaitRefused(t *testing.T, addr string, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
		if err != nil {
			if !errors.Is(err, syscall.ECONNREFUSED) {
				t.Fatalf("dial %s: %v (want connection refused)", addr, err)
			}
			return
		}
		_ = conn.Close()
		if time.Now().After(deadline) {
			t.Fatalf("new connections to %s were still being accepted %s after SIGTERM", addr, within)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// streamCollector opens one streaming chat request against base and reads
// it to the end on its own goroutine, recording the SSE data lines, how it
// ended and when.
type streamCollector struct {
	mu     sync.Mutex
	chunks []string
	err    error
	endAt  time.Time
	done   chan struct{}
}

func startStream(base string) *streamCollector {
	c := &streamCollector{done: make(chan struct{})}
	go func() {
		defer close(c.done)
		resp, err := drainClient.Post(base+"/v1/chat/completions", "application/json",
			strings.NewReader(`{"model":"test-model","stream":true,"messages":[]}`))
		if err != nil {
			c.finish(err)
			return
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			c.finish(fmt.Errorf("status %d: %s", resp.StatusCode, bytes.TrimSpace(body)))
			return
		}
		r := bufio.NewReader(resp.Body)
		for {
			line, err := nextData(r)
			if err != nil {
				// A clean EOF after [DONE] is the normal end; anything else
				// (an unexpected EOF from a severed chunked body, a reset)
				// is a cut.
				if err == io.EOF {
					err = nil
				}
				c.finish(err)
				return
			}
			c.mu.Lock()
			c.chunks = append(c.chunks, line)
			c.mu.Unlock()
		}
	}()
	return c
}

func (c *streamCollector) finish(err error) {
	c.mu.Lock()
	c.err = err
	c.endAt = time.Now()
	c.mu.Unlock()
}

// snapshot returns the chunks so far and whether the stream has ended.
func (c *streamCollector) snapshot() (chunks []string, ended bool, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.chunks...), !c.endAt.IsZero(), c.err
}

// awaitChunks waits until at least n chunks arrived.
func (c *streamCollector) awaitChunks(t *testing.T, n int, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		chunks, ended, err := c.snapshot()
		if len(chunks) >= n {
			return
		}
		if ended {
			t.Fatalf("stream ended after %d chunk(s), want at least %d: %v", len(chunks), n, err)
		}
		if time.Now().After(deadline) {
			t.Fatalf("stream produced only %d chunk(s) within %s, want %d", len(chunks), within, n)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// awaitComplete waits for the stream to end and checks that it delivered
// every one of n chunks in order, then [DONE], then a clean EOF. Returns
// the end time.
func (c *streamCollector) awaitComplete(t *testing.T, n int, within time.Duration) time.Time {
	t.Helper()
	select {
	case <-c.done:
	case <-time.After(within):
		chunks, _, _ := c.snapshot()
		t.Fatalf("stream did not end within %s (%d chunk(s))", within, len(chunks))
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		t.Fatalf("stream cut after %d/%d chunks: %v", len(c.chunks), n, c.err)
	}
	if len(c.chunks) != n+1 {
		t.Fatalf("got %d data lines, want %d chunks + [DONE]: %q", len(c.chunks), n+1, c.chunks)
	}
	for i := 0; i < n; i++ {
		if want := fmt.Sprintf("\"c%d\"", i); !strings.Contains(c.chunks[i], want) {
			t.Fatalf("chunk %d = %q, want %s (order/completeness)", i, c.chunks[i], want)
		}
	}
	if !strings.Contains(c.chunks[n], "[DONE]") {
		t.Fatalf("stream did not end with [DONE]: %q", c.chunks[n])
	}
	return c.endAt
}

// awaitCut waits for the stream to end and requires that it ended with an
// error (the server went away mid-answer).
func (c *streamCollector) awaitCut(t *testing.T, within time.Duration) {
	t.Helper()
	select {
	case <-c.done:
	case <-time.After(within):
		t.Fatalf("stream was not cut within %s", within)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err == nil {
		t.Fatalf("stream completed cleanly (%d data lines), want it cut by the exit", len(c.chunks))
	}
}

// nextData reads the next SSE data line.
func nextData(r *bufio.Reader) (string, error) {
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return "", err
		}
		if strings.HasPrefix(line, "data:") {
			return strings.TrimSpace(line), nil
		}
	}
}

// awaitQueued waits until /admin/routing reports exactly one queued
// request on the (single) provider.
func awaitQueued(t *testing.T, base string, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		resp, err := drainClient.Get(base + "/admin/routing")
		if err == nil {
			var out struct {
				Providers []struct {
					Queued int `json:"queued"`
				} `json:"providers"`
			}
			err = json.NewDecoder(resp.Body).Decode(&out)
			resp.Body.Close()
			if err == nil && len(out.Providers) == 1 && out.Providers[0].Queued == 1 {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("the second request never showed up as queued on %s", base)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func requireLogs(t *testing.T, logs string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(logs, w) {
			t.Fatalf("drain log lacks %q; stderr:\n%s", w, logs)
		}
	}
	if strings.Contains(logs, testKey) {
		t.Fatal("drain log leaked the test key")
	}
}

// TestSIGTERMLetsInFlightStreamFinish is the 12-17 finding end to end: a
// streamed answer in progress when SIGTERM arrives runs through [DONE], new
// connections are refused from the signal on, and the process exits only
// once the answer finished.
func TestSIGTERMLetsInFlightStreamFinish(t *testing.T) {
	const chunks = 20
	const period = 100 * time.Millisecond // ≈2s per answer
	upstream := slowStreamUpstream(chunks, period)
	defer upstream.Close()
	child := startDrainChild(t, upstream.URL, drainChildOpts{shutdownTimeout: time.Minute})
	base := "http://" + child.addr

	stream := startStream(base)
	stream.awaitChunks(t, 1, 5*time.Second) // the answer has started
	termAt := child.sigterm(t)

	// Still serving its request: the pre-fix process exited within ~10ms
	// of SIGTERM, cutting the stream.
	time.Sleep(5 * period)
	if child.exited() {
		t.Fatalf("helper exited within %s of SIGTERM while its request was still streaming\nstderr:\n%s",
			5*period, child.logs())
	}
	// New connections are refused from now on (no second listener in this
	// test) while the in-flight answer keeps streaming.
	awaitRefused(t, child.addr, 5*time.Second)
	if _, ended, _ := stream.snapshot(); ended {
		t.Fatal("the in-flight stream ended while the listener was being closed")
	}

	endAt := stream.awaitComplete(t, chunks, 10*time.Second)
	exitAt := child.awaitExit(t, 5*time.Second)
	if exitAt.Before(endAt) {
		t.Fatalf("helper exited %s before the in-flight answer finished", endAt.Sub(exitAt).Round(time.Millisecond))
	}
	if lag := exitAt.Sub(endAt); lag > 3*time.Second {
		t.Fatalf("helper lingered %s after its last request finished (SIGTERM was %s ago)", lag.Round(time.Millisecond), exitAt.Sub(termAt).Round(time.Millisecond))
	}
	if child.exitErr != nil {
		t.Fatalf("helper exit: %v\nstderr:\n%s", child.exitErr, child.logs())
	}
	requireLogs(t, child.logs(), "proxy: drain: closing listener", "request(s) in flight", "proxy: drain: complete")
}

// TestSIGTERMLetsQueuedRequestRunToo: in-flight includes a request still
// waiting in the FIFO concurrency queue. With a provider ceiling of one,
// answer A holds the slot and request B queues; SIGTERM arrives; A
// finishes, B is admitted, forwarded and completed — and only then does
// the process exit.
func TestSIGTERMLetsQueuedRequestRunToo(t *testing.T) {
	const chunks = 10
	const period = 100 * time.Millisecond // ≈1s per answer
	upstream := slowStreamUpstream(chunks, period)
	defer upstream.Close()
	child := startDrainChild(t, upstream.URL, drainChildOpts{shutdownTimeout: time.Minute, concurrency: 1})
	base := "http://" + child.addr

	a := startStream(base)
	a.awaitChunks(t, 1, 5*time.Second) // A holds the slot
	b := startStream(base)             // B queues behind A (headers only once admitted)
	awaitQueued(t, base, 5*time.Second)
	child.sigterm(t)
	awaitRefused(t, child.addr, 5*time.Second)

	endA := a.awaitComplete(t, chunks, 5*time.Second)
	endB := b.awaitComplete(t, chunks, 15*time.Second)
	if endB.Before(endA) {
		t.Fatalf("queued request B finished %s before A, which held the only slot", endA.Sub(endB).Round(time.Millisecond))
	}
	exitAt := child.awaitExit(t, 5*time.Second)
	if exitAt.Before(endB) {
		t.Fatalf("helper exited %s before the queued request finished", endB.Sub(exitAt).Round(time.Millisecond))
	}
	if child.exitErr != nil {
		t.Fatalf("helper exit: %v\nstderr:\n%s", child.exitErr, child.logs())
	}
	requireLogs(t, child.logs(), "proxy: drain: closing listener", "2 request(s) in flight", "proxy: drain: complete")
}

// TestSIGTERMDrainTimeoutExitsAtCap: the wait is bounded. Against an
// answer that outlives the budget, the process neither exits at the signal
// nor waits for the answer: it exits when the budget is spent, and the
// answer is cut by that exit.
func TestSIGTERMDrainTimeoutExitsAtCap(t *testing.T) {
	const timeout = 500 * time.Millisecond
	upstream := slowStreamUpstream(200, 100*time.Millisecond) // 20s: never ends in time
	defer upstream.Close()
	child := startDrainChild(t, upstream.URL, drainChildOpts{shutdownTimeout: timeout})

	stream := startStream("http://" + child.addr)
	stream.awaitChunks(t, 1, 5*time.Second)
	termAt := child.sigterm(t)

	time.Sleep(timeout / 2)
	if child.exited() {
		t.Fatalf("helper exited before its %s drain budget was spent\nstderr:\n%s", timeout, child.logs())
	}
	exitAt := child.awaitExit(t, 5*time.Second)
	took := exitAt.Sub(termAt)
	if took < timeout {
		t.Fatalf("helper exited %s after SIGTERM, before the %s budget elapsed", took.Round(time.Millisecond), timeout)
	}
	if took > timeout+3*time.Second {
		t.Fatalf("helper exited %s after SIGTERM, well past its %s budget", took.Round(time.Millisecond), timeout)
	}
	stream.awaitCut(t, 5*time.Second)
	if child.exitErr != nil {
		t.Fatalf("helper exit: %v\nstderr:\n%s", child.exitErr, child.logs())
	}
	requireLogs(t, child.logs(), "proxy: drain: closing listener", "proxy: drain: timed out")
}

// TestSecondSignalAbortsDrain: a second SIGTERM during the wait is the
// operator's "stop waiting" — the process exits promptly instead of
// holding out for the budget.
func TestSecondSignalAbortsDrain(t *testing.T) {
	upstream := slowStreamUpstream(200, 100*time.Millisecond)
	defer upstream.Close()
	child := startDrainChild(t, upstream.URL, drainChildOpts{shutdownTimeout: time.Minute})

	stream := startStream("http://" + child.addr)
	stream.awaitChunks(t, 1, 5*time.Second)
	child.sigterm(t)
	time.Sleep(300 * time.Millisecond)
	if child.exited() {
		t.Fatalf("helper exited after one SIGTERM despite a 1m budget\nstderr:\n%s", child.logs())
	}
	secondAt := child.sigterm(t)
	exitAt := child.awaitExit(t, 5*time.Second)
	if took := exitAt.Sub(secondAt); took > 3*time.Second {
		t.Fatalf("helper kept draining %s after a second SIGTERM", took.Round(time.Millisecond))
	}
	stream.awaitCut(t, 5*time.Second)
	if child.exitErr != nil {
		t.Fatalf("helper exit: %v\nstderr:\n%s", child.exitErr, child.logs())
	}
	if logs := child.logs(); !strings.Contains(logs, helperRetPrefix+ErrDrainAborted.Error()) {
		t.Fatalf("serve must report the aborted drain; stderr:\n%s", logs)
	}
	requireLogs(t, child.logs(), "proxy: drain: aborted")
}
