package main

// Pid-file ownership and status adoption (M6-9 fix, 12-15 finding): the pid
// file is one slot per data dir shared by every serve that uses it, so it
// must have an owner — a transient serve sharing the data dir must neither
// clobber a live daemon's record nor delete it on exit — and status must
// not report a healthy proxy as down when the record was lost.

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zhezhe-star/AgentVault/internal/app"
	"github.com/zhezhe-star/AgentVault/internal/proxy"
)

// sandboxConfig resolves a throwaway AGENTVAULT_HOME.
func sandboxConfig(t *testing.T) app.Config {
	t.Helper()
	t.Setenv("AGENTVAULT_HOME", t.TempDir())
	t.Setenv("AGENTVAULT_SECRET_BACKEND", "memory")
	cfg, err := app.Resolve()
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	return cfg
}

// exitDeadPID returns a pid that has just exited (so pidAlive is false).
func exitDeadPID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("sleep", "0")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	pid := cmd.Process.Pid
	_ = cmd.Wait()
	return pid
}

func TestPidFileWriteReadRoundTrip(t *testing.T) {
	cfg := sandboxConfig(t)
	if err := writePid(cfg, 4242); err != nil {
		t.Fatalf("writePid: %v", err)
	}
	if got := readPid(cfg); got != 4242 {
		t.Fatalf("readPid = %d, want 4242", got)
	}
	// Atomic write: no temp file left behind, owner-only permissions.
	if _, err := os.Stat(pidFilePath(cfg) + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("temp pid file left behind: %v", err)
	}
	info, err := os.Stat(pidFilePath(cfg))
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("pid file mode = %o, want 600", perm)
	}
	// Re-write replaces the record in place.
	if err := writePid(cfg, 4343); err != nil {
		t.Fatalf("writePid again: %v", err)
	}
	if got := readPid(cfg); got != 4343 {
		t.Fatalf("readPid = %d, want 4343", got)
	}
}

// TestOwnsPidFile: who may write the shared pid-file slot.
func TestOwnsPidFile(t *testing.T) {
	cfg := sandboxConfig(t)
	self := os.Getpid()
	dead := exitDeadPID(t)
	if pidAlive(dead) {
		t.Skipf("pid %d was reused immediately; cannot test the stale case", dead)
	}
	other := os.Getppid() // the go test runner: alive and not us

	cases := []struct {
		name     string
		recorded int // 0 = no file
		takeover bool
		want     bool
	}{
		{"no record: a fresh start claims the slot", 0, false, true},
		{"stale record (process gone): claimed, the file is replaced", dead, false, true},
		{"live daemon recorded, transient serve: must not claim", other, false, false},
		{"live daemon recorded, deploy handoff: designated to take over", other, true, true},
		{"the daemon child finds its own pid (parent wrote it)", self, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_ = os.Remove(pidFilePath(cfg))
			if tc.recorded != 0 {
				if err := writePid(cfg, tc.recorded); err != nil {
					t.Fatal(err)
				}
			}
			if got := ownsPidFile(cfg, self, tc.takeover); got != tc.want {
				t.Fatalf("ownsPidFile = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestRemovePidIfOnlyItsOwnRecord: stop must not delete a record that a
// concurrent start already rewrote.
func TestRemovePidIfOnlyItsOwnRecord(t *testing.T) {
	cfg := sandboxConfig(t)
	if err := writePid(cfg, 111); err != nil {
		t.Fatal(err)
	}
	removePidIf(cfg, 222) // file names 111, not the process we signalled
	if readPid(cfg) != 111 {
		t.Fatal("a record naming another process must be kept")
	}
	removePidIf(cfg, 111)
	if readPid(cfg) != 0 {
		t.Fatal("the record naming the stopped process must be removed")
	}
}

// TestStopTerminatesRecordedProcess: end to end against a throwaway child
// standing in for the proxy: SIGTERM, record removed.
func TestStopTerminatesRecordedProcess(t *testing.T) {
	cfg := sandboxConfig(t)
	standIn := exec.Command("sleep", "30")
	if err := standIn.Start(); err != nil {
		t.Fatalf("start stand-in: %v", err)
	}
	t.Cleanup(func() { _ = standIn.Process.Kill() })
	if err := writePid(cfg, standIn.Process.Pid); err != nil {
		t.Fatal(err)
	}
	out, err := captureStdout(t, func() error { return runRoot("stop") })
	if err != nil {
		t.Fatalf("stop: %v\n%s", err, out)
	}
	if !strings.Contains(out, "proxy stopped") {
		t.Fatalf("stop output: %q", out)
	}
	if readPid(cfg) != 0 {
		t.Fatal("stop must remove the record of the process it signalled")
	}
	done := make(chan struct{})
	go func() { _ = standIn.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("stand-in was not terminated")
	}
	// Stale-record semantics are unchanged: a second stop reports "not
	// running" and clears a stale file.
	if err := writePid(cfg, exitDeadPID(t)); err != nil {
		t.Fatal(err)
	}
	out, err = captureStdout(t, func() error { return runRoot("stop") })
	if err != nil {
		t.Fatalf("second stop: %v\n%s", err, out)
	}
	if !strings.Contains(out, "proxy not running") || readPid(cfg) != 0 {
		t.Fatalf("stale record must be reported and cleared: %q", out)
	}
}

// startStatusStandIn serves /healthz and /admin/routing from this test
// process on a loopback port — lsof then reports the test binary
// (agentvault.test) as the listener, which IsProxyCommand accepts.
func startStatusStandIn(t *testing.T) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	mux.HandleFunc("/admin/routing", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"cooling_keys":0,"breaker_keys":0,"providers":[]}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

// runRoot executes the CLI with the given arguments.
func runRoot(args ...string) error {
	root := newRootCmd(os.Stderr)
	root.SetErr(os.Stderr)
	root.SetArgs(args)
	return root.Execute()
}

// captureStdout runs fn with os.Stdout redirected into a pipe and returns
// what was printed. serve/stop/status print with fmt.Printf (process
// stdout), not through cobra's out, so SetOut alone captures nothing.
func captureStdout(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	saved := os.Stdout
	os.Stdout = w
	done := make(chan string)
	go func() {
		b, _ := io.ReadAll(r)
		done <- string(b)
	}()
	runErr := fn()
	os.Stdout = saved
	_ = w.Close()
	out := <-done
	_ = r.Close()
	return out, runErr
}

func statusCLI(t *testing.T, args ...string) string {
	t.Helper()
	out, err := captureStdout(t, func() error { return runRoot(append([]string{"status"}, args...)...) })
	if err != nil {
		t.Fatalf("status: %v\n%s", err, out)
	}
	return out
}

// TestStatusAdoptsLiveListener reproduces the 12-15 state — pid file gone,
// proxy healthy — and pins the recovery: status reports running=true with
// the listener's pid and restores the record.
func TestStatusAdoptsLiveListener(t *testing.T) {
	cfg := sandboxConfig(t)
	if _, err := exec.LookPath("lsof"); err != nil {
		t.Skipf("lsof unavailable: %v", err)
	}
	base := startStatusStandIn(t)
	_, port, err := net.SplitHostPort(strings.TrimPrefix(base, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	// Sanity: discovery sees this process on that port under a proxy-like
	// command name (the test binary). Otherwise the test proves nothing.
	probe, _ := exec.Command("lsof", "-nP", "-iTCP:"+port, "-sTCP:LISTEN", "-F", "pc").Output()
	if !strings.Contains(string(probe), "p"+strconv.Itoa(os.Getpid())) || !strings.Contains(string(probe), "cagentvault") {
		t.Skipf("lsof does not report this test process (agentvault.test) on the stand-in port:\n%s", probe)
	}

	out := statusCLI(t, "--addr", "127.0.0.1:"+port)
	if !strings.Contains(out, "pid file missing or stale; adopted live listener pid "+strconv.Itoa(os.Getpid())) {
		t.Fatalf("status must adopt the unrecorded listener: %q", out)
	}
	if !strings.Contains(out, "pid: "+strconv.Itoa(os.Getpid())+" (running=true)") {
		t.Fatalf("status must report the proxy running: %q", out)
	}
	if !strings.Contains(out, "cooling keys: 0") {
		t.Fatalf("status must still print the routing panel: %q", out)
	}
	if readPid(cfg) != os.Getpid() {
		t.Fatalf("status must restore the record (got pid %d)", readPid(cfg))
	}
	// With the record back, status takes the normal path.
	out = statusCLI(t, "--addr", "127.0.0.1:"+port)
	if strings.Contains(out, "adopted") || !strings.Contains(out, "(running=true)") {
		t.Fatalf("restored record must be used as-is: %q", out)
	}
}

// TestStatusNothingListening: no record and nothing on the port stays
// running=false — adoption never invents a proxy.
func TestStatusNothingListening(t *testing.T) {
	sandboxConfig(t)
	// A loopback port nobody listens on.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	out := statusCLI(t, "--addr", addr)
	if !strings.Contains(out, "pid: 0 (running=false)") || strings.Contains(out, "adopted") {
		t.Fatalf("status with nothing listening: %q", out)
	}
	if _, err := os.Stat(filepath.Join(os.Getenv("AGENTVAULT_HOME"), "proxy.pid")); !os.IsNotExist(err) {
		t.Fatal("nothing must be recorded when nothing is listening")
	}
}

// TestServeTakeoverFlagThroughDaemonReexec: the --takeover marker reaches
// the re-exec'd child so it knows it owns the pid slot.
func TestServeTakeoverFlagThroughDaemonReexec(t *testing.T) {
	opts := serveOptions{QueueTimeout: time.Minute, QuotaProvider: "bigmodel", DeepSeekProvider: "deepseek",
		AffinityTTL: time.Hour, EventsPath: "/tmp/events.jsonl", OffPeakFactor: 1.5}
	plain := opts.execArgs("127.0.0.1:8787")
	if contains(plain, "--takeover") {
		t.Fatalf("plain daemon start must not carry --takeover: %q", plain)
	}
	opts.Takeover = true
	with := opts.execArgs("127.0.0.1:8787")
	if !contains(with, "--takeover") || with[len(with)-1] != "--takeover" {
		t.Fatalf("handoff daemon start must end with --takeover: %q", with)
	}
	// The production argument set is carried whole (the 12-03 process).
	for _, want := range []string{"serve", "--addr", "127.0.0.1:8787", "--queue-timeout", "1m0s", "--quota-poll=false",
		"--quota-provider", "bigmodel", "--deepseek-provider", "deepseek", "--affinity-ttl", "1h0m0s",
		"--events-path", "/tmp/events.jsonl", "--offpeak-config", "", "--offpeak-concurrency-factor", "1.5"} {
		if !contains(with, want) {
			t.Fatalf("daemon re-exec args lack %q: %q", want, with)
		}
	}
	// The drain budget rides along: a zero value (options built by hand)
	// re-execs the proxy default rather than an invalid "0s".
	if i := indexOf(with, "--shutdown-timeout"); i < 0 || with[i+1] != proxy.DefaultShutdownTimeout.String() {
		t.Fatalf("daemon re-exec must carry --shutdown-timeout %s: %q", proxy.DefaultShutdownTimeout, with)
	}
	opts.ShutdownTimeout = 30 * time.Minute
	if with := opts.execArgs("127.0.0.1:8787"); !contains(with, "30m0s") || with[len(with)-1] != "--takeover" {
		t.Fatalf("an explicit --shutdown-timeout must be carried, --takeover still last: %q", with)
	}
}

// TestServeShutdownTimeoutFlagValidation: the drain is always bounded — the
// flag rejects anything that would make the wait zero or negative.
func TestServeShutdownTimeoutFlagValidation(t *testing.T) {
	sandboxConfig(t)
	for _, bad := range []string{"0s", "-5m"} {
		err := runRoot("serve", "--addr", "127.0.0.1:0", "--shutdown-timeout", bad)
		if err == nil || !strings.Contains(err.Error(), "--shutdown-timeout") {
			t.Fatalf("serve --shutdown-timeout %s must be rejected naming the flag, got %v", bad, err)
		}
	}
	// The default is the proxy's, so a bare serve re-execs the same budget
	// deploy sizes its drain after.
	cmd := serveCmd()
	f := cmd.Flags().Lookup("shutdown-timeout")
	if f == nil || f.DefValue != proxy.DefaultShutdownTimeout.String() {
		t.Fatalf("--shutdown-timeout default = %v, want %s", f, proxy.DefaultShutdownTimeout)
	}
}

func indexOf(list []string, s string) int {
	for i, v := range list {
		if v == s {
			return i
		}
	}
	return -1
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
