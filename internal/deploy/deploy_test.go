package deploy

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/zhezhe-star/AgentVault/internal/proxy"
)

// fakeHarness scripts process starts/signals for Run. alive/listening track
// per-pid state; events records the ordering of every observable action so
// tests can assert the invariant "old is only signalled after the
// replacement listens".
type fakeHarness struct {
	events    []string
	alive     map[int]bool
	listening map[int]bool
	nextPID   int
	// listenOnStart makes StartNew mark the new pid as listening (the
	// happy handoff); false simulates a bind that never lands.
	listenOnStart bool
	// startErrs are consumed by successive StartNew calls; nil entries
	// mean the start itself succeeded.
	startErrs   []error
	rollbackErr error
	// unrecorded is what the ListenerPIDs hook reports (set via
	// withUnrecorded, which also marks those pids alive and listening).
	unrecorded []int
	o          Options
}

func newHarness(t *testing.T, oldPID int, oldAlive, oldListening bool) *fakeHarness {
	t.Helper()
	h := &fakeHarness{
		alive:     map[int]bool{},
		listening: map[int]bool{},
		nextPID:   99,
	}
	if oldPID > 0 {
		h.alive[oldPID] = oldAlive
		h.listening[oldPID] = oldListening
	}
	h.o = Options{
		Addr:          "127.0.0.1:8787",
		Port:          8787,
		PIDFile:       filepath.Join(t.TempDir(), "proxy.pid"),
		Bin:           "bin/agentvault",
		PrevBin:       "bin/agentvault.prev",
		ProbeInterval: time.Millisecond,
		ProbeTimeout:  50 * time.Millisecond,
		DrainTimeout:  100 * time.Millisecond,
		ReadPID:       func() int { return oldPID },
		Alive:         func(pid int) bool { return h.alive[pid] },
		Signal: func(pid int, sig syscall.Signal) error {
			h.events = append(h.events, "signal:"+strconv.Itoa(pid)+":"+sig.String())
			switch sig {
			case syscall.SIGKILL:
				h.alive[pid] = false
			case syscall.SIGTERM:
				if h.listening[pid] {
					// graceful drain releases the port, then exits
					h.listening[pid] = false
					h.alive[pid] = false
				}
			}
			return nil
		},
		StartNew: func(bool) (int, error) {
			h.events = append(h.events, "start")
			if len(h.startErrs) > 0 {
				err := h.startErrs[0]
				h.startErrs = h.startErrs[1:]
				if err != nil {
					return 0, err
				}
			}
			h.nextPID++
			h.alive[h.nextPID] = true
			if h.listenOnStart {
				h.listening[h.nextPID] = true
			}
			return h.nextPID, nil
		},
		StartPrev: func() error {
			h.events = append(h.events, "rollback")
			return h.rollbackErr
		},
		PIDListens: func(pid int) bool { return h.listening[pid] },
		PortFree:   func() bool { return true },
		// Never the lsof default: tests must not discover — let alone
		// signal — a real proxy on the host. Tests that need an unrecorded
		// listener call h.withUnrecorded(...).
		ListenerPIDs: func() []int { return h.unrecorded },
	}
	return h
}

// withUnrecorded registers live, listening proxy pids that the pid file
// does not account for (discovered on the port when the file is missing or
// stale).
func (h *fakeHarness) withUnrecorded(pids ...int) {
	h.unrecorded = append([]int(nil), pids...)
	for _, pid := range pids {
		h.alive[pid] = true
		h.listening[pid] = true
	}
}

func has(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func TestRunFreshStartProbesBeforeSuccess(t *testing.T) {
	h := newHarness(t, 0, false, false)
	h.listenOnStart = true
	if err := Run(h.o); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(h.events) != 1 || h.events[0] != "start" {
		t.Fatalf("fresh start should only start, got %v", h.events)
	}
}

func TestRunFreshStartNeverListeningRollsBack(t *testing.T) {
	h := newHarness(t, 0, false, false) // listenOnStart=false: never binds
	if err := Run(h.o); err == nil {
		t.Fatal("expected error when start never listens")
	}
	if !has(h.events, "rollback") {
		t.Fatalf("expected rollback, got %v", h.events)
	}
}

func TestRunHandoffOldOnlySignalledAfterNewListens(t *testing.T) {
	h := newHarness(t, 42, true, true)
	h.listenOnStart = true
	if err := Run(h.o); err != nil {
		t.Fatalf("Run: %v", err)
	}
	// Ordering invariant: the old pid is signalled only after the new start.
	startIdx, oldIdx := -1, -1
	for i, e := range h.events {
		if e == "start" && startIdx == -1 {
			startIdx = i
		}
		if strings.HasPrefix(e, "signal:42:") && oldIdx == -1 {
			oldIdx = i
		}
	}
	if startIdx == -1 || oldIdx == -1 || oldIdx < startIdx {
		t.Fatalf("old must be signalled after the replacement starts: %v", h.events)
	}
	if has(h.events, "rollback") {
		t.Fatalf("handoff success must not roll back: %v", h.events)
	}
	if !has(h.events, "signal:42:terminated") {
		t.Fatalf("old pid must be drained with SIGTERM: %v", h.events)
	}
	if has(h.events, "signal:42:killed") {
		t.Fatalf("graceful drain must not need SIGKILL: %v", h.events)
	}
}

func TestRunHandoffBindFailFallsBackToStopStart(t *testing.T) {
	h := newHarness(t, 42, true, true)
	calls := 0
	h.o.StartNew = func(bool) (int, error) {
		calls++
		h.events = append(h.events, "start")
		h.nextPID++
		h.alive[h.nextPID] = true
		if calls == 2 {
			h.listening[h.nextPID] = true // fallback start binds fine
		}
		return h.nextPID, nil // handoff attempt (calls==1) never binds
	}
	if err := Run(h.o); err != nil {
		t.Fatalf("Run: %v", err)
	}
	// First new pid is 100: the failed replacement must be killed and the
	// old pid drained, then the fallback start lands.
	if !has(h.events, "signal:100:killed") {
		t.Fatalf("failed replacement must be killed: %v", h.events)
	}
	if !has(h.events, "signal:42:terminated") {
		t.Fatalf("old pid must be drained during fallback: %v", h.events)
	}
	if has(h.events, "rollback") {
		t.Fatalf("fallback start succeeded, no rollback expected: %v", h.events)
	}
}

func TestRunStartFailsOldUntouched(t *testing.T) {
	h := newHarness(t, 42, true, true)
	h.startErrs = []error{errors.New("bind: address already in use")}
	if err := Run(h.o); err == nil {
		t.Fatal("expected error")
	}
	for _, e := range h.events {
		if strings.HasPrefix(e, "signal:42:") {
			t.Fatalf("old must never be signalled when the replacement fails to start: %v", h.events)
		}
	}
	if has(h.events, "rollback") {
		t.Fatalf("old still serving, no rollback needed: %v", h.events)
	}
}

func TestRunFallbackStartFailureRollsBack(t *testing.T) {
	h := newHarness(t, 42, true, true)
	calls := 0
	h.o.StartNew = func(bool) (int, error) {
		calls++
		h.events = append(h.events, "start")
		if calls == 1 {
			h.nextPID++
			h.alive[h.nextPID] = true
			return h.nextPID, nil // handoff attempt, never listens
		}
		return 0, errors.New("exec format error") // fallback start fails too
	}
	if err := Run(h.o); err == nil {
		t.Fatal("expected error")
	}
	if !has(h.events, "rollback") {
		t.Fatalf("must roll back to previous binary: %v", h.events)
	}
}

// TestRunAdoptsUnrecordedListener: the pid file is gone but a proxy is
// still listening (12-15: proxy serving since 12-03, proxy.pid missing).
// Deploy must hand off against that listener and drain it — a plain start
// beside it would leave two proxies on the port under SO_REUSEPORT.
func TestRunAdoptsUnrecordedListener(t *testing.T) {
	h := newHarness(t, 0, false, false) // pid file: nothing recorded
	h.withUnrecorded(77)
	h.listenOnStart = true
	if err := Run(h.o); err != nil {
		t.Fatalf("Run: %v", err)
	}
	startIdx, oldIdx := -1, -1
	for i, e := range h.events {
		if e == "start" && startIdx == -1 {
			startIdx = i
		}
		if strings.HasPrefix(e, "signal:77:") && oldIdx == -1 {
			oldIdx = i
		}
	}
	if startIdx == -1 || oldIdx == -1 || oldIdx < startIdx {
		t.Fatalf("adopted listener must be signalled after the replacement starts: %v", h.events)
	}
	if !has(h.events, "signal:77:terminated") || has(h.events, "rollback") {
		t.Fatalf("adopted listener must be drained with SIGTERM, no rollback: %v", h.events)
	}
	if h.alive[77] {
		t.Fatal("adopted listener still alive after the handoff")
	}
}

// TestRunAdoptsWhenPidFileStale: same adoption when the pid file names a
// process that is gone while an unrecorded listener serves the port.
func TestRunAdoptsWhenPidFileStale(t *testing.T) {
	h := newHarness(t, 42, false, false) // recorded pid 42 is dead
	h.withUnrecorded(77)
	h.listenOnStart = true
	if err := Run(h.o); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !has(h.events, "signal:77:terminated") {
		t.Fatalf("stale pid file must not hide the live listener: %v", h.events)
	}
	if has(h.events, "signal:42:terminated") {
		t.Fatalf("a dead pid needs no signal: %v", h.events)
	}
}

// TestRunAdoptsEveryUnrecordedListener: several unrecorded proxies (an
// earlier orphan plus the current one) are all retired after the
// replacement listens.
func TestRunAdoptsEveryUnrecordedListener(t *testing.T) {
	h := newHarness(t, 0, false, false)
	h.withUnrecorded(70, 77)
	h.listenOnStart = true
	if err := Run(h.o); err != nil {
		t.Fatalf("Run: %v", err)
	}
	for _, pid := range []int{70, 77} {
		if !has(h.events, "signal:"+strconv.Itoa(pid)+":terminated") {
			t.Fatalf("listener %d not drained: %v", pid, h.events)
		}
	}
	if h.alive[70] || h.alive[77] {
		t.Fatal("an adopted listener survived the handoff")
	}
}

// TestRunAdoptedHandoffBindFailFallsBack: with an adopted listener whose
// socket lacks SO_REUSEPORT the replacement never binds; the fallback
// kills the failed replacement, stops the adopted listener, waits for the
// port and starts fresh.
func TestRunAdoptedHandoffBindFailFallsBack(t *testing.T) {
	h := newHarness(t, 0, false, false)
	h.withUnrecorded(77)
	calls := 0
	h.o.StartNew = func(bool) (int, error) {
		calls++
		h.events = append(h.events, "start")
		h.nextPID++
		h.alive[h.nextPID] = true
		if calls == 2 {
			h.listening[h.nextPID] = true // fallback start binds fine
		}
		return h.nextPID, nil // handoff attempt never binds
	}
	if err := Run(h.o); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !has(h.events, "signal:100:killed") || !has(h.events, "signal:77:terminated") {
		t.Fatalf("fallback must kill the failed replacement and stop the adopted listener: %v", h.events)
	}
	if has(h.events, "rollback") {
		t.Fatalf("fallback start succeeded, no rollback expected: %v", h.events)
	}
}

// TestRunDefaultReturnsWhileOldStillDraining: the default path. The real
// proxy does not die on SIGTERM — it closes its listener and keeps draining
// in-flight requests, possibly for minutes — and deploy must not be held
// up by that: it returns success as soon as the old instance is signalled
// (and its listener is gone), leaving the old process to finish and exit
// on its own, and says so with the pid and the drain cap.
func TestRunDefaultReturnsWhileOldStillDraining(t *testing.T) {
	h := newHarness(t, 42, true, true)
	h.listenOnStart = true
	h.o.Signal = func(pid int, sig syscall.Signal) error {
		h.events = append(h.events, "signal:"+strconv.Itoa(pid)+":"+sig.String())
		if sig == syscall.SIGTERM {
			h.listening[pid] = false // listener closed at once; the drain begins
			h.alive[pid] = true      // ...and the process stays up, draining
		}
		return nil
	}
	h.o.DrainTimeout = time.Hour // irrelevant on this path: must not be waited
	start := time.Now()
	var out string
	var err error
	out = captureStderr(t, func() { err = Run(h.o) })
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("default deploy took %s with the old instance still draining; it must return right after SIGTERM", elapsed)
	}
	if !h.alive[42] {
		t.Fatal("the test's old instance must still be draining after deploy returns")
	}
	if has(h.events, "signal:42:killed") || has(h.events, "rollback") {
		t.Fatalf("the default path neither kills nor rolls back: %v", h.events)
	}
	for _, want := range []string{"[42]", proxy.DefaultShutdownTimeout.String(), "draining", "--wait-drain"} {
		if !strings.Contains(out, want) {
			t.Fatalf("hand-off note lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "WARNING") {
		t.Fatalf("a clean hand-off must not warn:\n%s", out)
	}
}

// TestRunDefaultNoteNamesServeArgsCap: with a --shutdown-timeout in the
// serve args, the hand-off note names that cap, not the proxy default.
func TestRunDefaultNoteNamesServeArgsCap(t *testing.T) {
	h := newHarness(t, 42, true, true)
	h.listenOnStart = true
	h.o.ServeArgs = []string{"--addr", h.o.Addr, "--shutdown-timeout", "20m0s"}
	var err error
	out := captureStderr(t, func() { err = Run(h.o) })
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !strings.Contains(out, "within 20m0s") || strings.Contains(out, proxy.DefaultShutdownTimeout.String()) {
		t.Fatalf("note must name the serve-args cap 20m0s:\n%s", out)
	}
}

// TestRunDefaultWarnsWhenOldListenerStaysOpen: a wedged old process that
// keeps its listener would keep taking new connections under SO_REUSEPORT;
// the default path still returns (the replacement is serving) but says so
// loudly instead of leaving it to share the port unnoticed.
func TestRunDefaultWarnsWhenOldListenerStaysOpen(t *testing.T) {
	h := newHarness(t, 42, true, true)
	h.listenOnStart = true
	h.o.Signal = func(pid int, sig syscall.Signal) error {
		h.events = append(h.events, "signal:"+strconv.Itoa(pid)+":"+sig.String())
		return nil // ignores SIGTERM entirely: listener stays open
	}
	var err error
	out := captureStderr(t, func() { err = Run(h.o) })
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if h.listening[42] != true || h.alive[42] != true {
		t.Fatal("test setup: the old instance must still be listening")
	}
	if !strings.Contains(out, "WARNING") || !strings.Contains(out, "still holds a LISTEN socket") || !strings.Contains(out, "[42]") {
		t.Fatalf("a wedged old listener must be reported:\n%s", out)
	}
	if has(h.events, "signal:42:killed") {
		t.Fatalf("the default path does not kill; it reports: %v", h.events)
	}
}

// TestRunWaitDrainWaitsForOldToFinish: --wait-drain. The old process stays
// up draining for a while; deploy waits that out without ever reaching for
// SIGKILL, and only returns once the old process is gone.
func TestRunWaitDrainWaitsForOldToFinish(t *testing.T) {
	h := newHarness(t, 42, true, true)
	h.listenOnStart = true
	aliveChecks := 0
	h.o.Signal = func(pid int, sig syscall.Signal) error {
		h.events = append(h.events, "signal:"+strconv.Itoa(pid)+":"+sig.String())
		if sig == syscall.SIGKILL {
			h.alive[pid] = false
		}
		if sig == syscall.SIGTERM {
			h.listening[pid] = false // listener closed at once; the drain begins
		}
		return nil
	}
	h.o.Alive = func(pid int) bool {
		h.alive[pid] = h.alive[pid] && aliveChecks < 5 // exits after five polls of draining
		aliveChecks++
		return h.alive[pid]
	}
	h.o.WaitDrain = true
	h.o.DrainTimeout = time.Second // room for the drain; must not be needed
	var err error
	out := captureStderr(t, func() { err = Run(h.o) })
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if aliveChecks < 5 {
		t.Fatalf("--wait-drain did not wait for the draining old process: %d alive check(s)", aliveChecks)
	}
	if h.alive[42] {
		t.Fatal("--wait-drain returned while the old process was still alive")
	}
	if has(h.events, "signal:42:killed") {
		t.Fatalf("a draining old process must never be SIGKILLed inside its budget: %v", h.events)
	}
	if has(h.events, "rollback") {
		t.Fatalf("a completed drain needs no rollback: %v", h.events)
	}
	if !strings.Contains(out, "exited after") {
		t.Fatalf("--wait-drain must report the exit:\n%s", out)
	}
}

// TestRunWaitDrainBudgetExhaustedSIGKILLLastResort: under --wait-drain an
// old process that never stops draining is SIGKILLed — once, after the
// whole budget, as the last thing deploy does — and the deploy itself
// still counts as done.
func TestRunDrainBudgetExhaustedSIGKILLLastResort(t *testing.T) {
	h := newHarness(t, 42, true, true)
	h.listenOnStart = true
	h.o.Signal = func(pid int, sig syscall.Signal) error {
		h.events = append(h.events, "signal:"+strconv.Itoa(pid)+":"+sig.String())
		if sig == syscall.SIGKILL {
			h.alive[pid] = false
		}
		return nil // SIGTERM changes nothing: wedged
	}
	h.o.WaitDrain = true
	h.o.DrainTimeout = 100 * time.Millisecond
	start := time.Now()
	var err error
	out := captureStderr(t, func() { err = Run(h.o) })
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if elapsed := time.Since(start); elapsed < h.o.DrainTimeout {
		t.Fatalf("deploy SIGKILLed %s in, before the %s budget was spent", elapsed, h.o.DrainTimeout)
	}
	if h.events[len(h.events)-1] != "signal:42:killed" || strings.Count(strings.Join(h.events, ","), "signal:42:killed") != 1 {
		t.Fatalf("SIGKILL must be the single, final act: %v", h.events)
	}
	if has(h.events, "rollback") {
		t.Fatalf("the replacement is serving; no rollback: %v", h.events)
	}
	if !strings.Contains(out, "WARNING") || !strings.Contains(out, "last resort") {
		t.Fatalf("the SIGKILL fallback must be reported as such:\n%s", out)
	}
}

// captureStderr runs fn with os.Stderr redirected into a pipe and returns
// what was written (deploy's hand-off notes go to process stderr).
func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	saved := os.Stderr
	os.Stderr = w
	done := make(chan string, 1)
	go func() {
		b, _ := io.ReadAll(r)
		done <- string(b)
	}()
	fn()
	os.Stderr = saved
	_ = w.Close()
	out := <-done
	_ = r.Close()
	return out
}

// TestDrainBudgetCoversProxyShutdownTimeout pins the relation --wait-drain
// rests on: deploy's budget is the proxy's own wait plus slack, so the
// proxy is never killed while it is still, legitimately, draining. Either
// constant moving alone breaks this test. (The default path never kills,
// so it needs no budget.)
func TestDrainBudgetCoversProxyShutdownTimeout(t *testing.T) {
	if DefaultDrainTimeout < proxy.DefaultShutdownTimeout+DrainSlack {
		t.Fatalf("DefaultDrainTimeout %s is below the proxy's drain %s + %s slack: the proxy would be SIGKILLed mid-drain",
			DefaultDrainTimeout, proxy.DefaultShutdownTimeout, DrainSlack)
	}
	if proxy.DefaultShutdownTimeout < 10*time.Minute {
		t.Fatalf("proxy.DefaultShutdownTimeout %s: a long answer plus the %s queue budget does not fit under 10m",
			proxy.DefaultShutdownTimeout, proxy.DefaultQueueTimeout)
	}
	// The default is derived, not guessed: queue wait + one whole upstream
	// request (UpstreamTimeout also bounds streamed answers) must fit.
	if proxy.DefaultShutdownTimeout < proxy.DefaultQueueTimeout+proxy.UpstreamTimeout {
		t.Fatalf("proxy.DefaultShutdownTimeout %s does not cover queue (%s) + upstream client (%s) worst case",
			proxy.DefaultShutdownTimeout, proxy.DefaultQueueTimeout, proxy.UpstreamTimeout)
	}
	for _, tc := range []struct {
		name     string
		shutdown time.Duration
	}{
		{"flag absent: the default", 0},
		{"flag at the proxy default", proxy.DefaultShutdownTimeout},
		{"an operator override above the default", proxy.DefaultShutdownTimeout + 15*time.Minute},
		{"an override far above", time.Hour},
	} {
		got := DrainBudget(tc.shutdown)
		if got < DefaultDrainTimeout || got < tc.shutdown+DrainSlack {
			t.Fatalf("%s: DrainBudget(%s) = %s, want >= max(%s, %s + %s)", tc.name, tc.shutdown, got, DefaultDrainTimeout, tc.shutdown, DrainSlack)
		}
	}
	// The committed production configuration carries no override, so the
	// default pair governs a real deploy.
	args, err := LoadServeArgs("../../scripts/serve.args")
	if err != nil {
		t.Skipf("serve.args not reachable from this checkout: %v", err)
	}
	d, err := ServeShutdownTimeout(args)
	if err != nil {
		t.Fatalf("committed serve.args: %v", err)
	}
	if d != 0 || DrainBudget(d) != DefaultDrainTimeout {
		t.Fatalf("committed serve.args sets --shutdown-timeout %s; the deploy budget for it is %s", d, DrainBudget(d))
	}
}

// TestServeShutdownTimeoutFromArgs: deploy sizes the drain budget after the
// retiring instance's --shutdown-timeout when the serve args carry one.
func TestServeShutdownTimeoutFromArgs(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want time.Duration
	}{
		{[]string{"--addr", "127.0.0.1:8787"}, 0},
		{[]string{"--shutdown-timeout", "30m", "--addr", "127.0.0.1:8787"}, 30 * time.Minute},
		{[]string{"--addr", "127.0.0.1:8787", "--shutdown-timeout", "45s"}, 45 * time.Second},
	} {
		got, err := ServeShutdownTimeout(tc.args)
		if err != nil || got != tc.want {
			t.Fatalf("ServeShutdownTimeout(%q) = %s, %v; want %s", tc.args, got, err, tc.want)
		}
		if got > 0 && DrainBudget(got) < got+DrainSlack {
			t.Fatalf("DrainBudget(%s) does not cover %s + slack", got, got)
		}
	}
	for _, bad := range []string{"0s", "-1m", "abc"} {
		if _, err := ServeShutdownTimeout([]string{"--shutdown-timeout", bad}); err == nil {
			t.Fatalf("--shutdown-timeout %q must be rejected", bad)
		}
	}
}

func TestLoadServeArgs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "serve.args")
	src := "# production proxy serve arguments\n" +
		"\n--addr\n127.0.0.1:8787\n--quota-poll=true\n--offpeak-config\n''\n" +
		"--events-path\n$HOME/.config/agentvault/auto-events.jsonl\n--affinity-ttl\n${HOME}x\r\n"
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", "/home/owner")
	args, err := LoadServeArgs(path)
	if err != nil {
		t.Fatalf("LoadServeArgs: %v", err)
	}
	want := []string{"--addr", "127.0.0.1:8787", "--quota-poll=true", "--offpeak-config", "",
		"--events-path", "/home/owner/.config/agentvault/auto-events.jsonl", "--affinity-ttl", "/home/ownerx"}
	if strings.Join(args, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("args:\n got %q\nwant %q", args, want)
	}
	addr, err := ServeAddr(args)
	if err != nil || addr != "127.0.0.1:8787" {
		t.Fatalf("ServeAddr = %q, %v", addr, err)
	}
	if _, err := ServeAddr([]string{"--quota-poll=true"}); err == nil {
		t.Fatal("ServeAddr must require --addr")
	}

	for bad, want := range map[string]string{"serve\n--daemon": "--daemon", "serve\n--takeover": "--takeover"} {
		if err := os.WriteFile(path, []byte(bad), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadServeArgs(path); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%q must be rejected naming %s, got %v", bad, want, err)
		}
	}
	if err := os.WriteFile(path, []byte("# only comments\n\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadServeArgs(path); err == nil {
		t.Fatal("an empty args file must be rejected")
	}
}

// TestServeArgsBashParity pins the single-source contract: the Go reader
// (deploy) and the bash reader (scripts/serve-args.sh, used by the watchdog
// rescue) must produce the same argv from the committed scripts/serve.args.
func TestServeArgsBashParity(t *testing.T) {
	const file = "../../scripts/serve.args"
	if _, err := os.Stat(file); err != nil {
		t.Skipf("serve.args not reachable from this checkout: %v", err)
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skipf("bash unavailable: %v", err)
	}
	// A fixed HOME so both readers expand $HOME the same way regardless of
	// the machine running the test.
	t.Setenv("HOME", "/home/parity")
	goArgs, err := LoadServeArgs(file)
	if err != nil {
		t.Fatalf("LoadServeArgs: %v", err)
	}
	script := `source ../../scripts/serve-args.sh && load_serve_args ../../scripts/serve.args && printf '%s\x00' "${SERVE_ARGS[@]}"`
	out, err := exec.Command(bash, "-c", script).Output()
	if err != nil {
		t.Fatalf("bash reader: %v\n%s", err, out)
	}
	bashArgs := strings.Split(strings.TrimRight(string(out), "\x00"), "\x00")
	if strings.Join(bashArgs, "\x00") != strings.Join(goArgs, "\x00") {
		t.Fatalf("bash and Go readers disagree on %s:\n bash %q\n go   %q", file, bashArgs, goArgs)
	}
	addr, err := ServeAddr(goArgs)
	if err != nil {
		t.Fatalf("committed serve.args: %v", err)
	}
	// The committed file is the production configuration (README §3): the
	// loopback addr, and the auto-mode arguments the 12-03 process ran with.
	for _, want := range []string{"--addr", "127.0.0.1:8787", "--queue-timeout", "2m0s", "--quota-poll=true",
		"--quota-provider", "bigmodel", "--deepseek-provider", "deepseek", "--affinity-ttl", "2h0m0s",
		"--events-path", "/home/parity/.config/agentvault/auto-events.jsonl", "--offpeak-config", "",
		"--offpeak-concurrency-factor", "1.5"} {
		if !contains(goArgs, want) {
			t.Fatalf("committed serve.args lacks %q: %q", want, goArgs)
		}
	}
	if addr != "127.0.0.1:8787" {
		t.Fatalf("committed serve.args addr = %q", addr)
	}
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// TestMakefileDeployOrder pins the structural invariant: build is a
// prerequisite of deploy (so a build failure never reaches the stop path),
// and the deploy body never invokes the bare stop command — the handoff
// logic owns the lifecycle now. It also pins the serve-argument single
// source: deploy starts the proxy from scripts/serve.args, the very file
// the watchdog rescue reads.
func TestMakefileDeployOrder(t *testing.T) {
	data, err := os.ReadFile("../../Makefile")
	if err != nil {
		t.Skipf("Makefile not reachable from this checkout: %v", err)
	}
	src := string(data)
	if !strings.Contains(src, "deploy: build") {
		t.Fatal("deploy target must declare build as its first prerequisite")
	}
	body := deployBodyOf(src)
	if strings.Contains(body, "agentvault stop") {
		t.Fatalf("deploy body must not stop the proxy directly: %q", body)
	}
	if !strings.Contains(body, "agentvault deploy") {
		t.Fatal("deploy body must call the CLI deploy command")
	}
	if !strings.Contains(src, "SERVE_ARGS := scripts/serve.args") {
		t.Fatal("Makefile must point SERVE_ARGS at scripts/serve.args")
	}
	if !strings.Contains(body, "--serve-args $(SERVE_ARGS)") {
		t.Fatalf("deploy must start the proxy from scripts/serve.args: %q", body)
	}
	// The production path is the fast one: deploy returns right after the
	// old instance is signalled (it drains in the background), so the two
	// steps after it — refreshing the rollback binary and printing status —
	// run at once instead of after a drain. --wait-drain is the opt-in.
	if strings.Contains(body, "--wait-drain") {
		t.Fatalf("make deploy must use the default, non-waiting deploy: %q", body)
	}
	deployIdx, refreshIdx, statusIdx := -1, -1, -1
	for i, l := range strings.Split(body, "\n") {
		switch {
		case strings.Contains(l, "agentvault deploy"):
			deployIdx = i
		case strings.HasPrefix(l, "\t@cp bin/agentvault bin/agentvault.prev"):
			refreshIdx = i
		case strings.Contains(l, "agentvault status"):
			statusIdx = i
		}
	}
	if deployIdx == -1 || refreshIdx == -1 || statusIdx == -1 || !(deployIdx < refreshIdx && refreshIdx < statusIdx) {
		t.Fatalf("deploy → refresh agentvault.prev → status must follow each other in that order:\n%s", body)
	}
	wd, err := os.ReadFile("../../scripts/watchdog.sh")
	if err != nil {
		t.Skipf("watchdog.sh not reachable from this checkout: %v", err)
	}
	if !strings.Contains(string(wd), "serve.args") {
		t.Fatal("watchdog rescue must read its arguments from scripts/serve.args")
	}
	if strings.Contains(string(wd), `serve --addr "$ADDR" --daemon`) {
		t.Fatal("watchdog rescue must not start the proxy with the addr alone")
	}
}

// deployBodyOf extracts the deploy target's recipe lines (up to the next
// non-recipe line).
func deployBodyOf(src string) string {
	lines := strings.Split(src, "\n")
	start := -1
	for i, l := range lines {
		if strings.HasPrefix(l, "deploy:") {
			start = i
			break
		}
	}
	if start == -1 {
		return ""
	}
	var body []string
	for _, l := range lines[start+1:] {
		if strings.HasPrefix(l, "\t") {
			body = append(body, l)
			continue
		}
		break
	}
	return strings.Join(body, "\n")
}
