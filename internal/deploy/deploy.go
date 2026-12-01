// Package deploy implements the zero-downtime production upgrade for the
// proxy. The invariant: the old process is only ever signalled after the
// replacement is verifiably listening (hot handoff over SO_REUSEPORT), or —
// when the handoff bind fails, e.g. the first upgrade from a pre-REUSEPORT
// binary — after the caller has accepted the stop→start fallback. Every
// failure path leaves the previous instance serving, or explicitly rolls it
// back; build failures never reach this code (the Makefile builds first).
package deploy

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Defaults for the probe loop: /healthz-style readiness at 200ms intervals,
// bounded so a deploy either lands or fails loudly within seconds.
const (
	DefaultProbeInterval = 200 * time.Millisecond
	DefaultProbeTimeout  = 10 * time.Second
	// Old-process drain budget: graceful shutdown waits at most 5s for
	// in-flight requests, then the process exits; 15s covers it with slack
	// before escalating to SIGKILL.
	DefaultDrainTimeout = 15 * time.Second
)

// Options parameterizes Run. The function hooks exist so tests can script
// process starts/signals without spawning real binaries; zero-value hooks
// fall back to the exec/lsof implementations.
type Options struct {
	Addr          string // loopback listen address, e.g. 127.0.0.1:8787
	Port          int    // numeric port of Addr
	PIDFile       string // proxy.pid path
	Bin           string // replacement binary (already built)
	PrevBin       string // rollback binary; "" disables rollback
	ProbeInterval time.Duration
	ProbeTimeout  time.Duration
	DrainTimeout  time.Duration

	// Hooks (nil = real implementation).
	ReadPID    func() int
	Alive      func(pid int) bool
	Signal     func(pid int, sig syscall.Signal) error
	StartNew   func(takeover bool) (int, error) // serve --daemon [--takeover]; returns the new pid
	StartPrev  func() error                     // rollback start from PrevBin
	PIDListens func(pid int) bool               // does this pid hold a LISTEN socket on Port?
	PortFree   func() bool                      // no LISTEN socket on Port?
}

// Run performs the upgrade and returns only when the replacement is
// verifiably listening or every fallback is exhausted.
func Run(o Options) error {
	o.fillDefaults()
	if o.Bin == "" {
		return fmt.Errorf("deploy: no binary given")
	}

	old := o.ReadPID()
	if old <= 0 || !o.Alive(old) {
		// Nothing to protect: plain start, still probed before success.
		pid, err := o.StartNew(false)
		if err != nil {
			return fmt.Errorf("deploy: start failed: %w", err)
		}
		if !awaitPIDListens(o, pid) {
			o.Signal(pid, syscall.SIGKILL)
			if err := rollback(o); err != nil {
				return fmt.Errorf("deploy: new pid %d never listened; rollback failed: %v", pid, err)
			}
			return fmt.Errorf("deploy: new pid %d never listened; rolled back", pid)
		}
		return nil
	}

	// Hot handoff: bind the replacement beside the live instance. Failure
	// here must never touch the old process.
	pid, err := o.StartNew(true)
	if err != nil {
		return fmt.Errorf("deploy: handoff start failed (old pid %d untouched): %w", old, err)
	}
	if awaitPIDListens(o, pid) {
		return drainOld(o, old)
	}

	// The replacement never bound — expected exactly once, upgrading from a
	// binary whose listener lacks SO_REUSEPORT. Fall back to stop→start.
	o.Signal(pid, syscall.SIGKILL)
	o.Signal(old, syscall.SIGTERM)
	awaitPortFree(o)
	pid, err = o.StartNew(false)
	if err != nil {
		// The old instance is already down at this point, so a failed
		// fallback start must bring the previous binary back up.
		if rberr := rollback(o); rberr != nil {
			return fmt.Errorf("deploy: fallback start failed (%v) and rollback failed: %v", err, rberr)
		}
		return fmt.Errorf("deploy: fallback start failed; rolled back to %s: %v", o.PrevBin, err)
	}
	if !awaitPIDListens(o, pid) {
		o.Signal(pid, syscall.SIGKILL)
		if err := rollback(o); err != nil {
			return fmt.Errorf("deploy: fallback start never listened; rollback failed: %v", err)
		}
		return fmt.Errorf("deploy: fallback start never listened; rolled back")
	}
	return nil
}

// drainOld signals the superseded instance and waits for it to exit,
// escalating to SIGKILL past the drain budget.
func drainOld(o Options, old int) error {
	if err := o.Signal(old, syscall.SIGTERM); err != nil {
		return fmt.Errorf("deploy: signal old pid %d: %w", old, err)
	}
	deadline := time.Now().Add(o.DrainTimeout)
	for time.Now().Before(deadline) {
		if !o.Alive(old) {
			return nil
		}
		time.Sleep(o.ProbeInterval)
	}
	_ = o.Signal(old, syscall.SIGKILL)
	return nil
}

// awaitPIDListens polls until the given pid holds a LISTEN socket on the
// port (readiness) or the probe budget is spent.
func awaitPIDListens(o Options, pid int) bool {
	deadline := time.Now().Add(o.ProbeTimeout)
	for {
		if o.PIDListens(pid) {
			return true
		}
		if !o.Alive(pid) || time.Now().After(deadline) {
			return false
		}
		time.Sleep(o.ProbeInterval)
	}
}

// awaitPortFree waits for the old listener to release the port after SIGTERM
// (best effort — the subsequent bind reports the port if it never frees).
func awaitPortFree(o Options) {
	deadline := time.Now().Add(o.ProbeTimeout)
	for time.Now().Before(deadline) {
		if o.PortFree() {
			return
		}
		time.Sleep(o.ProbeInterval)
	}
}

// rollback restarts the previous binary; best effort, error reported up.
func rollback(o Options) error {
	if o.StartPrev == nil {
		return fmt.Errorf("no rollback binary configured")
	}
	if err := o.StartPrev(); err != nil {
		return err
	}
	pid := o.ReadPID()
	if pid > 0 && awaitPIDListens(o, pid) {
		return nil
	}
	return fmt.Errorf("rollback start did not reach listening state")
}

func (o *Options) fillDefaults() {
	if o.ProbeInterval <= 0 {
		o.ProbeInterval = DefaultProbeInterval
	}
	if o.ProbeTimeout <= 0 {
		o.ProbeTimeout = DefaultProbeTimeout
	}
	if o.DrainTimeout <= 0 {
		o.DrainTimeout = DefaultDrainTimeout
	}
	if o.ReadPID == nil {
		o.ReadPID = func() int { return readPIDFile(o.PIDFile) }
	}
	if o.Alive == nil {
		o.Alive = pidAlive
	}
	if o.Signal == nil {
		o.Signal = signalPID
	}
	if o.PIDListens == nil {
		o.PIDListens = func(pid int) bool { return pidListensOnPort(pid, o.Port) }
	}
	if o.PortFree == nil {
		o.PortFree = func() bool { return portFree(o.Port) }
	}
	if o.StartNew == nil {
		o.StartNew = func(takeover bool) (int, error) {
			if err := startDaemon(o.Bin, o.Addr, takeover); err != nil {
				return 0, err
			}
			// The serve parent writes the pid file before exiting, so the
			// record is fresh once startDaemon returns.
			return o.ReadPID(), nil
		}
	}
	if o.StartPrev == nil && o.PrevBin != "" {
		o.StartPrev = func() error { return startDaemon(o.PrevBin, o.Addr, false) }
	}
}

// ---- exec-backed default implementations ----

func readPIDFile(path string) int {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		return 0
	}
	return pid
}

func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	return p.Signal(syscall.Signal(0)) == nil
}

func signalPID(pid int, sig syscall.Signal) error {
	p, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return p.Signal(sig)
}

// lsofListens runs the shared lsof probe; ok=true means at least one LISTEN
// socket matched the filter.
func lsofListens(filter []string) bool {
	args := append([]string{"-iTCP", "-sTCP:LISTEN", "-P", "-n"}, filter...)
	out, err := exec.Command("lsof", args...).Output()
	if err != nil {
		// lsof exits 1 when nothing matches — that is a valid "no".
		if len(bytes.TrimSpace(out)) == 0 {
			return false
		}
	}
	return len(bytes.TrimSpace(out)) > 0
}

func pidListensOnPort(pid, port int) bool {
	return lsofListens([]string{"-a", "-p", strconv.Itoa(pid), "-iTCP:" + strconv.Itoa(port)})
}

func portFree(port int) bool { return !lsofListens([]string{"-iTCP:" + strconv.Itoa(port)}) }

// startDaemon launches bin as a detached proxy on addr. The serve parent
// writes the pid file before exiting, which is how callers learn the new pid.
func startDaemon(bin, addr string, takeover bool) error {
	args := []string{"serve", "--addr", addr, "--daemon"}
	if takeover {
		args = append(args, "--takeover")
	}
	cmd := exec.Command(bin, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("start %s: %v: %s", bin, err, strings.TrimSpace(stderr.String()))
	}
	return nil
}
