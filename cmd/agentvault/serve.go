package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/zhezhe-star/AgentVault/internal/app"
	"github.com/zhezhe-star/AgentVault/internal/auto"
	"github.com/zhezhe-star/AgentVault/internal/deploy"
	"github.com/zhezhe-star/AgentVault/internal/provider"
	"github.com/zhezhe-star/AgentVault/internal/proxy"
	"github.com/zhezhe-star/AgentVault/internal/usage"
)

// registerServeCommands attaches serve/stop/status/deploy to the root.
func registerServeCommands(root *cobra.Command) {
	root.AddCommand(serveCmd(), stopCmd(), statusCmd(), deployCmd())
}

// decodeJSON reads and decodes a JSON body.
func decodeJSON(r io.Reader, v any) error {
	return json.NewDecoder(r).Decode(v)
}

// pidFilePath is where serve records the running proxy pid.
func pidFilePath(cfg app.Config) string { return filepath.Join(cfg.DataDir, "proxy.pid") }

// defaultListenAddr is the loopback bind address for the proxy.
const defaultListenAddr = "127.0.0.1:8787"

func serveCmd() *cobra.Command {
	var addr string
	var daemon bool
	var takeover bool
	var queueTimeout time.Duration
	var shutdownTimeout time.Duration
	var quotaPoll bool
	var quotaProvider string
	var deepseekProvider string
	var affinityTTL time.Duration
	var eventsPath string
	var offpeakConfig string
	var offpeakFactor float64
	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Start the local proxy and control-plane console (loopback only)",
		RunE: func(_ *cobra.Command, _ []string) error {
			if queueTimeout < 0 {
				return fmt.Errorf("--queue-timeout must be non-negative")
			}
			if shutdownTimeout <= 0 {
				return fmt.Errorf("--shutdown-timeout must be positive (the drain is always bounded)")
			}
			if offpeakFactor < 1 {
				return fmt.Errorf("--offpeak-concurrency-factor must be >= 1")
			}
			cfg, err := app.Resolve()
			if err != nil {
				return err
			}
			if eventsPath == "" {
				eventsPath = auto.DefaultEventPath(cfg.DataDir)
			}
			opts := serveOptions{
				QueueTimeout:     queueTimeout,
				ShutdownTimeout:  shutdownTimeout,
				QuotaPoll:        quotaPoll,
				QuotaProvider:    quotaProvider,
				DeepSeekProvider: deepseekProvider,
				AffinityTTL:      affinityTTL,
				EventsPath:       eventsPath,
				OffPeakConfig:    offpeakConfig,
				OffPeakFactor:    offpeakFactor,
			}
			if daemon {
				return spawnDaemon(cfg, addr, opts, takeover)
			}
			return runProxy(cfg, addr, opts, takeover)
		},
	}
	cmd.Flags().StringVar(&addr, "addr", defaultListenAddr, "loopback address to bind")
	cmd.Flags().BoolVar(&daemon, "daemon", false, "fork into background and return")
	// takeover skips the already-running guard: deploy's hot handoff starts
	// the replacement while the old instance is still serving, so a live
	// pid file is expected, not an error.
	cmd.Flags().BoolVar(&takeover, "takeover", false,
		"allow starting alongside a running proxy (deploy hot handoff)")
	cmd.Flags().DurationVar(&queueTimeout, "queue-timeout", proxy.DefaultQueueTimeout,
		"max wait in the concurrency queue before answering 429 (e.g. 120s)")
	cmd.Flags().DurationVar(&shutdownTimeout, "shutdown-timeout", proxy.DefaultShutdownTimeout,
		"on SIGTERM/SIGINT: how long to let in-flight requests (forwarding or queued) finish before exiting (e.g. 15m0s; a second signal stops waiting)")
	cmd.Flags().BoolVar(&quotaPoll, "quota-poll", true,
		"poll the GLM hidden quota endpoint into plans (disable for offline/dev smoke)")
	cmd.Flags().StringVar(&quotaProvider, "quota-provider", "bigmodel",
		"provider id whose first active key authenticates the quota endpoint")
	cmd.Flags().StringVar(&deepseekProvider, "deepseek-provider", "deepseek",
		"provider id whose first active key authenticates the DeepSeek balance probe")
	cmd.Flags().DurationVar(&affinityTTL, "affinity-ttl", proxy.DefaultAffinityTTL,
		"session cache-affinity binding TTL (e.g. 2h); 0 resets to the default")
	cmd.Flags().StringVar(&eventsPath, "events-path", "",
		"owner-decision event file (JSONL, metadata only); default <data-dir>/auto-events.jsonl")
	cmd.Flags().StringVar(&offpeakConfig, "offpeak-config", "",
		"off-peak window config JSON ({\"glm\":…,\"deepseek\":…}); default built-in §9 windows")
	cmd.Flags().Float64Var(&offpeakFactor, "offpeak-concurrency-factor", 1.5,
		"GLM gate limit multiplier inside the GLM off-peak window (>=1, 1 disables)")
	return cmd
}

// serveOptions carries the serve flag values through the daemon re-exec.
type serveOptions struct {
	QueueTimeout time.Duration
	// ShutdownTimeout is the drain budget (serve --shutdown-timeout). The
	// zero value means the proxy default, so a caller that builds the
	// options by hand still re-execs a valid command line.
	ShutdownTimeout  time.Duration
	QuotaPoll        bool
	QuotaProvider    string
	DeepSeekProvider string
	AffinityTTL      time.Duration
	EventsPath       string
	OffPeakConfig    string
	OffPeakFactor    float64
	// Takeover marks the deploy hot-handoff start: the re-exec'd child is
	// designated to take the pid file over from the instance being retired.
	Takeover bool
}

func (o serveOptions) execArgs(addr string) []string {
	shutdownTimeout := o.ShutdownTimeout
	if shutdownTimeout <= 0 {
		shutdownTimeout = proxy.DefaultShutdownTimeout
	}
	args := []string{"serve", "--addr", addr,
		"--queue-timeout", o.QueueTimeout.String(),
		"--shutdown-timeout", shutdownTimeout.String(),
		"--quota-poll=" + strconv.FormatBool(o.QuotaPoll),
		"--quota-provider", o.QuotaProvider,
		"--deepseek-provider", o.DeepSeekProvider,
		"--affinity-ttl", o.AffinityTTL.String(),
		"--events-path", o.EventsPath,
		"--offpeak-config", o.OffPeakConfig,
		"--offpeak-concurrency-factor", strconv.FormatFloat(o.OffPeakFactor, 'f', -1, 64)}
	if o.Takeover {
		args = append(args, "--takeover")
	}
	return args
}

// writePid records pid in the pid file atomically (temp file + rename), so
// a concurrent reader (status/stop/deploy) never sees a half-written pid.
func writePid(cfg app.Config, pid int) error {
	path := pidFilePath(cfg)
	if err := os.WriteFile(path+".tmp", []byte(strconv.Itoa(pid)), 0o600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

// ownsPidFile reports whether the calling serve process may record itself
// in the pid file. The file is one slot per data dir, shared by every serve
// that uses it, so it needs an owner: the daemon parent already wrote this
// process (recorded == pid), a fresh start may claim a file that records
// nobody alive, and a deploy handoff (--takeover) is designated to take it
// over. A transient serve sharing the data dir while another proxy is live
// must NOT claim the slot: it would overwrite the live daemon's record and
// — on its own exit — delete it, leaving the daemon unrecorded (status
// "running=false", stop/deploy blind) while it keeps serving.
func ownsPidFile(cfg app.Config, pid int, takeover bool) bool {
	recorded := readPid(cfg)
	return recorded == pid || recorded == 0 || !pidAlive(recorded) || takeover
}

// spawnDaemon re-executes this binary with --daemon detached, writing the
// child's pid file, then returns immediately. takeover=true skips the
// already-running guard (deploy hot handoff starts beside the old instance).
func spawnDaemon(cfg app.Config, addr string, opts serveOptions, takeover bool) error {
	if !takeover {
		// Refuse only when a live proxy is recorded. A stale pid file (its
		// process gone) is not a running proxy: the start proceeds and
		// replaces the record, instead of refusing with "already running"
		// until someone clears the file by hand. A draining instance is not
		// recorded either (runProxy releases the record when its drain
		// starts), so this guard never trips on a process that no longer
		// serves.
		if running := readPid(cfg); running > 0 && pidAlive(running) {
			return fmt.Errorf("proxy already running (pid %d)", running)
		}
	}
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve executable: %w", err)
	}
	opts.Takeover = takeover
	cmd := exec.Command(exe, opts.execArgs(addr)...)
	cmd.Stdout, cmd.Stderr = daemonLog(cfg)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("fork proxy: %w", err)
	}
	if f, ok := cmd.Stdout.(*os.File); ok {
		_ = f.Close() // the child holds its own descriptor now
	}
	pid := cmd.Process.Pid
	if err := writePid(cfg, pid); err != nil {
		return fmt.Errorf("write pid file: %w", err)
	}
	fmt.Printf("proxy starting in background (pid %d, %s)\n", pid, addr)
	return nil
}

// daemonLogFile is where the detached proxy's stdout/stderr land.
func daemonLogFile(cfg app.Config) string { return filepath.Join(cfg.DataDir, "proxy.log") }

// daemonLog wires the detached proxy's stdout/stderr to <data dir>/proxy.log
// (0600, appended) instead of /dev/null: the drain lines — start, finished,
// timed out — and any panic trace were previously written into the void, so
// the production proxy left no trace of what happened to it. The file is
// metadata only, like every other log here: the proxy's logging discipline
// excludes request data and keys by construction. A log that cannot be
// opened never blocks a start; output is then discarded as before.
func daemonLog(cfg app.Config) (*os.File, *os.File) {
	f, err := os.OpenFile(daemonLogFile(cfg), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, nil
	}
	return f, f
}

// runProxy runs the server in the foreground until interrupted.
func runProxy(cfg app.Config, addr string, opts serveOptions, takeover bool) error {
	store, err := cfg.OpenStore()
	if err != nil {
		return err
	}
	defer store.Close()

	// The proxy reads keys from the configured secret backend and records
	// per-call usage into the same database file (WAL allows both).
	usageStore, err := usage.Open(cfg.DBPath)
	if err != nil {
		return err
	}
	defer usageStore.Close()

	proxySrv := proxy.New(store, cfg.Secret, cfg.Service)
	proxySrv.SetQueueTimeout(opts.QueueTimeout)
	proxySrv.SetShutdownTimeout(opts.ShutdownTimeout)
	if opts.AffinityTTL > 0 {
		proxySrv.SetAffinityTTL(opts.AffinityTTL)
	}
	// Owner decision channel (M6-6 §7): event file for the notification
	// face, overflow provider for availability gating. A bad off-peak
	// config fail-safes to standard-tier (no relaxation, no marking) —
	// startup continues, the reason lands in the decision annotation only
	// where it matters: nowhere. Log-free per the no-secret discipline.
	proxySrv.SetEventLog(auto.NewEventLog(opts.EventsPath))
	proxySrv.SetDeepSeekProvider(opts.DeepSeekProvider)
	glmPeak, dsPeak, err := auto.LoadOffPeakConfig(opts.OffPeakConfig)
	if err != nil {
		glmPeak, dsPeak = auto.PeakWindows{}, auto.PeakWindows{}
	}
	proxySrv.SetOffPeakWindows(glmPeak, dsPeak)
	glmProvider := opts.QuotaProvider
	if opts.OffPeakFactor > 1 {
		proxySrv.SetOffPeakBoost(func(providerID string, limit int) int {
			if limit <= 0 || providerID != glmProvider || !proxySrv.GLMOffPeak() {
				return limit
			}
			return int(float64(limit) * opts.OffPeakFactor)
		})
	}
	proxySrv.EnableUsage(usageStore)
	proxySrv.EnableQuotas(store, usageStore)
	proxySrv.SetUsageSink(func(r usage.Record) {
		if err := usageStore.Insert(r); err != nil {
			// Usage recording must never take the request down; log-free
			// drop is acceptable (structural no-secret logging).
			_ = err
		}
	})
	// The quota band always reads the local plans table — no network. The
	// poller (below) is what refreshes it; without it the rows are only
	// what `agentvault plans set` wrote, and an empty table reads as
	// "unknown" (band annotation skipped).
	proxySrv.SetQuotaSource(proxySrv.PlanUsedPct)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if opts.QuotaPoll {
		startQuotaMonitor(ctx, store, cfg, opts, proxySrv)
	}

	// Pid file (see ownsPidFile): claim it only when this process is its
	// owner, and remove it — only while it still names us — twice over:
	// when the drain starts, and on exit. The record names the serving
	// instance; once SIGTERM closes the listener this process no longer
	// serves, yet it may keep draining requests for many minutes, and a
	// record pointing at it would make a fallback start, a rollback or the
	// watchdog's rescue refuse with "already running" while nothing on the
	// port answers. During a deploy hot handoff the replacement has already
	// rewritten the file by then, so the release is a no-op — and blindly
	// removing it would orphan the running proxy. A process that never
	// owned it leaves it alone entirely.
	pid := os.Getpid()
	if ownsPidFile(cfg, pid, takeover) {
		if err := writePid(cfg, pid); err == nil {
			releasePid := func() { removePidIf(cfg, pid) }
			defer releasePid()
			go func() {
				<-ctx.Done()
				releasePid()
			}()
		}
	}

	fmt.Printf("agentvault proxy listening on http://%s (pid %d; SIGTERM drains in-flight requests for up to %s)\n",
		addr, pid, opts.ShutdownTimeout)
	return proxySrv.ListenAndServe(ctx, addr)
}

// startQuotaMonitor launches the M6-3 background pollers on the serve
// signal context: the GLM quota poller (hidden endpoint, file fallback)
// writing the plans table, and the DeepSeek availability probe feeding the
// /admin/routing status bit. It is only called when --quota-poll is on —
// the offline/dev-smoke path never touches the external endpoints.
func startQuotaMonitor(ctx context.Context, store *provider.Store, cfg app.Config, opts serveOptions, proxySrv *proxy.Server) {
	keyFor := func(providerID string) func() (string, error) {
		return func() (string, error) {
			keys, err := store.ListKeys(providerID)
			if err != nil {
				return "", err
			}
			for _, k := range keys {
				if k.Status == provider.KeyActive {
					// Same lookup the proxy keycache uses: service +
					// provider/key-id. The value stays in this process.
					return cfg.Secret.Get(cfg.Service, providerID+"/"+k.ID)
				}
			}
			return "", fmt.Errorf("no active key for provider %s", providerID)
		}
	}

	poller := &auto.QuotaPoller{
		Client: &auto.GLMQuotaClient{Key: keyFor(opts.QuotaProvider)},
		Apply: func(snap auto.QuotaSnapshot) error {
			return applyQuotaSnapshot(store, opts.QuotaProvider, snap)
		},
	}
	go func() { _ = poller.Run(ctx) }()

	dsHolder := &deepSeekHolder{}
	proxySrv.SetDeepSeekStatus(dsHolder.get)
	go func() {
		client := &auto.DeepSeekClient{Key: keyFor(opts.DeepSeekProvider)}
		for {
			if st, err := client.IsAvailable(ctx); err == nil {
				dsHolder.set(st)
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(auto.DefaultQuotaInterval):
			}
		}
	}()
}

// applyQuotaSnapshot writes one snapshot into the plans table: the window
// length selects the row (300 min = 5h window, 7d = weekly credits).
func applyQuotaSnapshot(store *provider.Store, providerID string, snap auto.QuotaSnapshot) error {
	window := "5h"
	switch snap.WindowMinutes {
	case 7 * 24 * 60:
		window = "weekly"
	case 0:
		window = "default"
	}
	return store.SetPlan(provider.Plan{
		Provider:   providerID,
		PlanTier:   "coding",
		WindowType: window,
		Limit:      100,
		Remaining:  100 - snap.UsedPct,
		RefreshedAt: func() time.Time {
			if snap.NextReset.IsZero() {
				return time.Now()
			}
			return snap.NextReset
		}(),
		VerifiedAt: time.Now(),
	})
}

// deepSeekHolder caches the latest DeepSeek availability probe for the
// routing status endpoint (mutex-guarded; writer and HTTP handler run on
// different goroutines).
type deepSeekHolder struct {
	mu sync.Mutex
	st auto.DeepSeekStatus
}

func (h *deepSeekHolder) set(st auto.DeepSeekStatus) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.st = st
}

func (h *deepSeekHolder) get() (auto.DeepSeekStatus, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.st, !h.st.CheckedAt.IsZero()
}

// readPid returns the recorded pid, or 0 when absent.
func readPid(cfg app.Config) int {
	data, err := os.ReadFile(pidFilePath(cfg))
	if err != nil {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		return 0
	}
	return pid
}

// pidAlive reports whether the process is still running.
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

func stopCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "stop",
		Short: "Stop the running proxy",
		RunE: func(_ *cobra.Command, _ []string) error {
			cfg, err := app.Resolve()
			if err != nil {
				return err
			}
			pid := readPid(cfg)
			if pid == 0 || !pidAlive(pid) {
				fmt.Println("proxy not running")
				_ = os.Remove(pidFilePath(cfg))
				return nil
			}
			p, err := os.FindProcess(pid)
			if err != nil {
				return fmt.Errorf("find pid %d: %w", pid, err)
			}
			if err := p.Signal(syscall.SIGTERM); err != nil {
				return fmt.Errorf("signal pid %d: %w", pid, err)
			}
			// SIGTERM is the graceful stop: the listener closes at once and
			// the process exits once its in-flight requests finish (bounded
			// by the server's --shutdown-timeout, 15m by default), which
			// may be minutes after this command returns. The record goes
			// now: from here on nothing on the port is this process.
			fmt.Printf("proxy stopped (pid %d): no new connections are accepted; in-flight requests finish in the background\n", pid)
			removePidIf(cfg, pid)
			return nil
		},
	}
}

// removePidIf deletes the pid file only while it still names pid: a
// concurrent start (watchdog rescue, deploy) may already have rewritten it
// after the signal, and deleting that record would orphan the new proxy.
func removePidIf(cfg app.Config, pid int) {
	if readPid(cfg) == pid {
		_ = os.Remove(pidFilePath(cfg))
	}
}

// adoptLiveProxy is the status fallback for a missing or stale pid file:
// before reporting the proxy down, ask the port. A healthy /healthz means
// the record was lost, not the process (12-15: proxy.pid gone while the
// proxy had been serving since 12-03). It returns the pid of the proxy
// listener on addr and restores the record so stop/deploy see the proxy
// again. 0 when nothing answers or no proxy listener can be identified
// (said so). Several listeners are reported and the first returned, but the
// file is left alone: `make deploy` is what retires the extras.
func adoptLiveProxy(cfg app.Config, addr string) int {
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get("http://" + addr + "/healthz")
	if err != nil {
		return 0
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0
	}
	_, portRaw, err := net.SplitHostPort(addr)
	if err != nil {
		return 0
	}
	port, err := strconv.Atoi(portRaw)
	if err != nil {
		return 0
	}
	pids := deploy.ProxyListenerPIDs(port)
	if len(pids) == 0 {
		fmt.Printf("note: %s answers /healthz but no proxy listener was identified on the port (lsof unavailable, or the binary is not named agentvault); record its pid manually\n", addr)
		return 0
	}
	if len(pids) > 1 {
		fmt.Printf("warning: %d proxy listeners on %s (pids %v); run make deploy to retire the extras\n",
			len(pids), addr, pids)
		return pids[0]
	}
	if err := writePid(cfg, pids[0]); err != nil {
		fmt.Printf("warning: could not restore %s: %v\n", pidFilePath(cfg), err)
	}
	return pids[0]
}

func statusCmd() *cobra.Command {
	var addr string
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show proxy health, providers and cooldown state",
		RunE: func(_ *cobra.Command, _ []string) error {
			cfg, err := app.Resolve()
			if err != nil {
				return err
			}
			pid := readPid(cfg)
			alive := pidAlive(pid)
			if !alive {
				// The pid file is missing or stale: the port decides.
				if adopted := adoptLiveProxy(cfg, addr); adopted > 0 {
					fmt.Printf("pid file missing or stale; adopted live listener pid %d\n", adopted)
					pid, alive = adopted, true
				}
			}
			fmt.Printf("pid: %d (running=%v)\n", pid, alive)
			if !alive {
				return nil
			}
			// Ask the proxy itself for routing observation.
			client := &http.Client{Timeout: 2 * time.Second}
			resp, err := client.Get("http://" + addr + "/admin/routing")
			if err != nil {
				fmt.Println("routing status: unreachable", err)
				return nil
			}
			defer resp.Body.Close()
			var out struct {
				CoolingKeys int `json:"cooling_keys"`
				BreakerKeys int `json:"breaker_keys"`
				Providers   []struct {
					ID       string `json:"id"`
					Name     string `json:"name"`
					Keys     int    `json:"keys_active"`
					Models   int    `json:"models"`
					InFlight int    `json:"in_flight"`
					Queued   int    `json:"queued"`
				} `json:"providers"`
			}
			if err := decodeJSON(resp.Body, &out); err != nil {
				return fmt.Errorf("decode routing status: %w", err)
			}
			fmt.Printf("cooling keys: %d\nbreaker keys: %d\n", out.CoolingKeys, out.BreakerKeys)
			for _, p := range out.Providers {
				fmt.Printf("provider %s (%s): %d active keys, %d models, in-flight %d, queued %d\n",
					p.ID, p.Name, p.Keys, p.Models, p.InFlight, p.Queued)
			}
			return nil
		},
	}
	// The addr status probes; the production default. A dev instance on its
	// own port passes its own (e.g. make serve-dev's :8788).
	cmd.Flags().StringVar(&addr, "addr", defaultListenAddr, "loopback address the proxy serves")
	return cmd
}
