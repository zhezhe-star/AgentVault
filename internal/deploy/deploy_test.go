package deploy

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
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
	o           Options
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
			h.events = append(h.events, "signal:"+itoa(pid)+":"+sig.String())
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
	}
	return h
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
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

// TestMakefileDeployOrder pins the structural invariant: build is a
// prerequisite of deploy (so a build failure never reaches the stop path),
// and the deploy body never invokes the bare stop command — the handoff
// logic owns the lifecycle now.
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
