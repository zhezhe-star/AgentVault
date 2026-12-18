// Package deploy implements the zero-downtime production upgrade for the
// proxy. The invariant: the old process is only ever signalled after the
// replacement is verifiably listening (hot handoff over SO_REUSEPORT), or —
// when the handoff bind fails, e.g. the first upgrade from a pre-REUSEPORT
// binary — after the caller has accepted the stop→start fallback. Once
// signalled, the old process closes its listener at once (new connections
// are the replacement's) and finishes the requests it already accepted in
// the background, bounded by its own --shutdown-timeout; by default deploy
// returns as soon as it is signalled, and with --wait-drain it waits out
// that drain (SIGKILL past the budget as the last resort). Every failure
// path leaves the previous instance serving, or explicitly rolls it back;
// build failures never reach this code (the Makefile builds first).
package deploy

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/zhezhe-star/AgentVault/internal/proxy"
)

// Defaults for the probe loop: /healthz-style readiness at 200ms intervals,
// bounded so a deploy either lands or fails loudly within seconds.
const (
	DefaultProbeInterval = 200 * time.Millisecond
	DefaultProbeTimeout  = 10 * time.Second
	// DrainSlack is how much longer --wait-drain waits past the retiring
	// proxy's own drain budget before resorting to SIGKILL: the proxy needs
	// a moment after its deadline to close its stores and exit, and the
	// poll below notices at ProbeInterval granularity.
	DrainSlack = time.Minute
	// DefaultDrainTimeout is the drain budget --wait-drain gives the
	// retiring instance(s): the proxy's own shutdown timeout plus slack.
	// The two are one number seen from two sides — a budget shorter than
	// the proxy's wait would SIGKILL it mid-drain and cut the very requests
	// the drain exists to protect
	// (TestDrainBudgetCoversProxyShutdownTimeout pins the relation). A
	// --shutdown-timeout in the serve args raises the budget accordingly
	// (DrainBudget). SIGKILL at the end of the budget is the last resort
	// for a process that stopped draining, never the normal end of a
	// handoff. The default path does not use it at all: there the old
	// process's own --shutdown-timeout is the only timeout floor.
	DefaultDrainTimeout = proxy.DefaultShutdownTimeout + DrainSlack
	// drainProgressInterval is how often a --wait-drain drain reports that
	// the old instance is still finishing requests.
	drainProgressInterval = 30 * time.Second
)

// DrainBudget returns deploy's drain budget for a proxy whose own drain
// budget (serve --shutdown-timeout) is proxyShutdownTimeout: never below
// DefaultDrainTimeout, and always at least the proxy's budget plus slack
// when that is larger. 0 (the flag absent) selects the default.
func DrainBudget(proxyShutdownTimeout time.Duration) time.Duration {
	if proxyShutdownTimeout <= 0 {
		return DefaultDrainTimeout
	}
	if b := proxyShutdownTimeout + DrainSlack; b > DefaultDrainTimeout {
		return b
	}
	return DefaultDrainTimeout
}

// ServeShutdownTimeout reads the serve args' "--shutdown-timeout D" value
// (0 when the flag is absent), so deploy can size its drain budget after
// the configuration the retiring instance runs with.
func ServeShutdownTimeout(args []string) (time.Duration, error) {
	for i := 0; i+1 < len(args); i++ {
		if args[i] != "--shutdown-timeout" {
			continue
		}
		d, err := time.ParseDuration(args[i+1])
		if err != nil || d <= 0 {
			return 0, fmt.Errorf("deploy: serve args carry an invalid --shutdown-timeout %q", args[i+1])
		}
		return d, nil
	}
	return 0, nil
}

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
	// WaitDrain keeps deploy running until the retired instance(s) have
	// exited: progress every 30s, SIGKILL only past DrainTimeout, as the
	// last resort. Default false: deploy returns once they are signalled
	// and their listeners are closed, leaving them to finish in-flight
	// requests in the background — the proxy bounds that itself
	// (--shutdown-timeout), so `make deploy` is never held up for the
	// length of an answer.
	WaitDrain bool
	// DrainTimeout is the --wait-drain budget (DefaultDrainTimeout;
	// DrainBudget sizes it after a serve-args --shutdown-timeout). Unused
	// on the default path.
	DrainTimeout time.Duration
	// ServeArgs are the production serve arguments forwarded to every start
	// (replacement and rollback alike) after "serve" — the single source in
	// scripts/serve.args, see LoadServeArgs. nil = the addr alone (the
	// historical behaviour). "--daemon"/"--takeover" are always appended.
	ServeArgs []string

	// Hooks (nil = real implementation).
	ReadPID    func() int
	Alive      func(pid int) bool
	Signal     func(pid int, sig syscall.Signal) error
	StartNew   func(takeover bool) (int, error) // serve --daemon [--takeover]; returns the new pid
	StartPrev  func() error                     // rollback start from PrevBin
	PIDListens func(pid int) bool               // does this pid hold a LISTEN socket on Port?
	PortFree   func() bool                      // no LISTEN socket on Port?
	// ListenerPIDs reports the proxy processes holding a LISTEN socket on
	// Port (sorted). Consulted only when the pid file records nothing
	// alive, to adopt a proxy whose pid file was lost.
	ListenerPIDs func() []int
}

// Run performs the upgrade and returns only when the replacement is
// verifiably listening or every fallback is exhausted.
func Run(o Options) error {
	o.fillDefaults()
	stage := func(name string) {
		if os.Getenv("AGENTVAULT_DEPLOY_DEBUG") != "" {
			fmt.Fprintf(os.Stderr, "[deploy %s] %s\n", time.Now().Format("15:04:05.000"), name)
		}
	}
	if o.Bin == "" {
		return fmt.Errorf("deploy: no binary given")
	}

	old := o.ReadPID()
	stage("read old pid=" + itoa(old))
	var olds []int
	if old > 0 && o.Alive(old) {
		olds = []int{old}
	} else {
		// The pid file is missing or stale. Before starting fresh, look at
		// the port: a live listener there is an unrecorded proxy (12-15: the
		// pid file vanished while the proxy kept serving since 12-03). A
		// plain start beside it would leave two proxies sharing the port
		// under SO_REUSEPORT with the old one never drained, so the listener
		// is adopted as the instance to retire.
		olds = o.ListenerPIDs()
		stage("unrecorded listeners=" + joinInts(olds))
	}
	if len(olds) == 0 {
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
	stage("handoff start")
	pid, err := o.StartNew(true)
	stage("handoff started pid=" + itoa(pid) + " err=" + errStr(err))
	if err != nil {
		return fmt.Errorf("deploy: handoff start failed (old pids %s untouched): %w", joinInts(olds), err)
	}
	stage("probing handoff listen pid=" + itoa(pid))
	if awaitPIDListens(o, pid) {
		stage("handoff ok, draining old")
		return drainOld(o, olds)
	}
	stage("handoff never listened, fallback")

	// The replacement never bound — expected exactly once, upgrading from a
	// binary whose listener lacks SO_REUSEPORT. Fall back to stop→start.
	o.Signal(pid, syscall.SIGKILL)
	for _, old := range olds {
		o.Signal(old, syscall.SIGTERM)
	}
	stage("fallback: awaiting port free")
	awaitPortFree(o)
	stage("port free")
	pid, err = o.StartNew(false)
	stage("fallback started pid=" + itoa(pid) + " err=" + errStr(err))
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

// drainOld signals the superseded instance(s). By default that is the end
// of deploy's involvement: the old process closes its listener the moment
// SIGTERM lands (so the handover of new connections to the replacement is
// complete) and finishes its in-flight requests in the background, exiting
// on its own by its --shutdown-timeout — the proxy's floor, not deploy's —
// so `make deploy` returns in seconds even with a long answer in flight,
// and the steps after it (refresh agentvault.prev, status) run at once.
// One line names the pid(s) and that cap so the operator knows what is
// still running and for how long it can be.
//
// --wait-drain keeps deploy in front of the drain for operators who want
// to see it through: wait for every old process to exit within the drain
// budget (DefaultDrainTimeout, never less than the proxy's cap plus
// slack), report progress every 30s, and SIGKILL only past the budget, as
// the last resort for a process that stopped draining.
func drainOld(o Options, olds []int) error {
	for _, old := range olds {
		if err := o.Signal(old, syscall.SIGTERM); err != nil {
			return fmt.Errorf("deploy: signal old pid %d: %w", old, err)
		}
	}
	if !o.WaitDrain {
		// The handover is complete only once the old listeners are gone:
		// under SO_REUSEPORT a listener left open would keep taking new
		// connections. The proxy closes its listener as SIGTERM arrives,
		// so this is normally a single probe; a listener still open after
		// the probe budget means a wedged old process, which is worth
		// saying loudly rather than leaving to share the port unnoticed.
		if stuck := awaitListenersClosed(o, olds); len(stuck) > 0 {
			note("WARNING: old proxy %s still holds a LISTEN socket %s after SIGTERM and will keep taking new connections — inspect or kill it", joinInts(stuck), o.ProbeTimeout)
		}
		note("old proxy %s signalled: still draining in-flight requests in the background, exits on its own within %s (its --shutdown-timeout); deploy is not waiting — pass --wait-drain to wait, or watch proxy.log",
			joinInts(olds), retiringDrainCap(o))
		return nil
	}
	note("old proxy %s signalled; --wait-drain: waiting up to %s for it to finish its in-flight requests and exit", joinInts(olds), o.DrainTimeout)
	start := time.Now()
	deadline := start.Add(o.DrainTimeout)
	progress := start.Add(drainProgressInterval)
	for time.Now().Before(deadline) {
		if !anyAlive(o, olds) {
			note("old proxy %s exited after %s; its in-flight requests finished", joinInts(olds), round(time.Since(start)))
			return nil
		}
		if time.Now().After(progress) {
			note("old proxy %s still draining after %s (budget %s)", joinInts(olds), round(time.Since(start)), o.DrainTimeout)
			progress = progress.Add(drainProgressInterval)
		}
		time.Sleep(o.ProbeInterval)
	}
	stuck := alivePIDs(o, olds)
	for _, old := range stuck {
		_ = o.Signal(old, syscall.SIGKILL)
	}
	if len(stuck) == 0 {
		note("old proxy %s exited as the %s drain budget ran out", joinInts(olds), o.DrainTimeout)
		return nil
	}
	note("WARNING: drain budget %s exhausted; SIGKILL sent to old proxy %s as a last resort — any request still in flight there was cut", o.DrainTimeout, joinInts(stuck))
	return nil
}

// retiringDrainCap is the drain cap of the instance(s) being retired, as
// far as deploy can know it: the --shutdown-timeout in the serve args they
// run with, else the proxy default. Informational — the old process
// enforces it itself; deploy never relies on it on the default path.
func retiringDrainCap(o Options) time.Duration {
	if d, err := ServeShutdownTimeout(o.ServeArgs); err == nil && d > 0 {
		return d
	}
	return proxy.DefaultShutdownTimeout
}

// awaitListenersClosed polls until no old pid holds a LISTEN socket on the
// port, within the probe budget, and returns the pids that still do.
func awaitListenersClosed(o Options, olds []int) []int {
	deadline := time.Now().Add(o.ProbeTimeout)
	for {
		var stuck []int
		for _, old := range olds {
			if o.PIDListens(old) {
				stuck = append(stuck, old)
			}
		}
		if len(stuck) == 0 || time.Now().After(deadline) {
			return stuck
		}
		time.Sleep(o.ProbeInterval)
	}
}

// note prints one operator-facing deploy line to stderr. Unlike the stage
// trace it is unconditional: the drain can run for minutes, and what
// happened to the old instance — finished, still going, or killed — is
// exactly what the operator needs to see. Counts and pids only.
func note(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "[deploy %s] %s\n", time.Now().Format("15:04:05"), fmt.Sprintf(format, args...))
}

func round(d time.Duration) time.Duration { return d.Round(time.Millisecond) }

func alivePIDs(o Options, pids []int) []int {
	var alive []int
	for _, pid := range pids {
		if o.Alive(pid) {
			alive = append(alive, pid)
		}
	}
	return alive
}

func anyAlive(o Options, pids []int) bool {
	for _, pid := range pids {
		if o.Alive(pid) {
			return true
		}
	}
	return false
}

func joinInts(pids []int) string {
	parts := make([]string, len(pids))
	for i, p := range pids {
		parts[i] = strconv.Itoa(p)
	}
	return "[" + strings.Join(parts, ",") + "]"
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

func itoa(n int) string { return strconv.Itoa(n) }

func errStr(err error) string {
	if err != nil {
		return err.Error()
	}
	return "nil"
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
	if o.ListenerPIDs == nil {
		o.ListenerPIDs = func() []int { return ProxyListenerPIDs(o.Port) }
	}
	// Without a serve-args file the start carries the addr alone (the
	// historical behaviour); with one, the file is the whole configuration.
	serveArgs := o.ServeArgs
	if len(serveArgs) == 0 {
		serveArgs = []string{"--addr", o.Addr}
	}
	if o.StartNew == nil {
		o.StartNew = func(takeover bool) (int, error) {
			if err := startDaemon(o.Bin, serveArgs, takeover); err != nil {
				return 0, err
			}
			// The serve parent writes the pid file before exiting, so the
			// record is fresh once startDaemon returns.
			return o.ReadPID(), nil
		}
	}
	if o.StartPrev == nil && o.PrevBin != "" {
		o.StartPrev = func() error { return startDaemon(o.PrevBin, serveArgs, false) }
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

// lsofListens runs an lsof probe; ok=true means at least one LISTEN socket
// matched. The -i selectors are OR'd by lsof, so each query passes exactly
// one -i argument — a bare -iTCP would widen the match to every TCP socket
// on the machine and silently invert the port-free check.
func lsofListens(args ...string) bool {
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
	return lsofListens("-a", "-p", strconv.Itoa(pid),
		"-iTCP:"+strconv.Itoa(port), "-sTCP:LISTEN", "-P", "-n")
}

func portFree(port int) bool {
	return !lsofListens("-iTCP:"+strconv.Itoa(port), "-sTCP:LISTEN", "-P", "-n")
}

// startDaemon launches bin as a detached proxy with the given serve
// arguments (everything after "serve"; "--addr host:port" at minimum). The
// serve parent writes the pid file before exiting, which is how callers
// learn the new pid.
func startDaemon(bin string, serveArgs []string, takeover bool) error {
	args := append([]string{"serve"}, serveArgs...)
	args = append(args, "--daemon")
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

// ---- unrecorded-listener discovery (pid file lost while the proxy lives) ----

// ListenerCommands reports, per pid, the command name of every process
// holding a LISTEN socket on port (lsof, -F pc). nil when lsof is
// unavailable or nothing matches. One -i argument only: lsof ORs the -i
// selectors (see lsofListens).
func ListenerCommands(port int) map[int]string {
	if _, err := exec.LookPath("lsof"); err != nil {
		return nil
	}
	out, err := exec.Command("lsof", "-nP", "-iTCP:"+strconv.Itoa(port), "-sTCP:LISTEN", "-F", "pc").Output()
	if err != nil && len(bytes.TrimSpace(out)) == 0 {
		return nil
	}
	m := map[int]string{}
	pid := 0
	for _, line := range strings.Split(string(out), "\n") {
		if len(line) < 2 {
			continue
		}
		switch line[0] {
		case 'p':
			if n, err := strconv.Atoi(line[1:]); err == nil {
				pid = n
			} else {
				pid = 0
			}
		case 'c':
			if pid > 0 {
				m[pid] = line[1:]
			}
		}
	}
	return m
}

// IsProxyCommand reports whether a lsof command name is the proxy binary
// (agentvault, bin/agentvault, the agentvault.test test binary, ...). A
// listener under any other name is never adopted or signalled.
func IsProxyCommand(cmd string) bool {
	return strings.Contains(strings.ToLower(cmd), "agentvault")
}

// ProxyListenerPIDs returns the sorted pids of proxy processes holding a
// LISTEN socket on port.
func ProxyListenerPIDs(port int) []int {
	var pids []int
	for pid, cmd := range ListenerCommands(port) {
		if IsProxyCommand(cmd) {
			pids = append(pids, pid)
		}
	}
	sort.Ints(pids)
	return pids
}

// ---- production serve arguments: scripts/serve.args ----

// LoadServeArgs reads the production serve-arguments file — the single
// source shared by `agentvault deploy --serve-args` and the watchdog rescue
// (scripts/watchdog.sh via scripts/serve-args.sh). Format: one argv token
// per line; blank lines and '#' comments are ignored; a bare ” is the
// empty-string argument; $HOME / ${HOME} expand. "--daemon" and
// "--takeover" belong to the starter, never to the file. Both readers must
// parse identically — TestServeArgsBashParity pins it.
func LoadServeArgs(path string) ([]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("deploy: read serve args %s: %w", path, err)
	}
	var args []string
	for _, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimRight(raw, "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if trimmed == "''" || trimmed == `""` {
			args = append(args, "")
			continue
		}
		home := os.Getenv("HOME")
		line = strings.ReplaceAll(line, "${HOME}", home)
		line = strings.ReplaceAll(line, "$HOME", home)
		if line == "--daemon" || line == "--takeover" {
			return nil, fmt.Errorf("deploy: serve args file %s must not carry %s (the starter adds it)", path, line)
		}
		args = append(args, line)
	}
	if len(args) == 0 {
		return nil, fmt.Errorf("deploy: serve args file %s has no arguments", path)
	}
	return args, nil
}

// ServeAddr returns the "--addr host:port" value carried by serve args.
func ServeAddr(args []string) (string, error) {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--addr" && args[i+1] != "" {
			return args[i+1], nil
		}
	}
	return "", fmt.Errorf("deploy: serve args carry no --addr host:port")
}
