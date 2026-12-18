package main

import (
	"fmt"
	"net"
	"os"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/zhezhe-star/AgentVault/internal/app"
	"github.com/zhezhe-star/AgentVault/internal/deploy"
)

// deployCmd upgrades the running proxy to this checkout's binary. The
// Makefile builds first (a build failure never reaches this command), then
// calls it; the ordering invariant lives there, the handoff logic here.
//
// --serve-args names the production start-arguments file (scripts/serve.args
// in the Makefile): the replacement and any rollback start with exactly the
// arguments in it, the same file the watchdog rescue reads. The addr comes
// from the file in that mode; without a file, --addr alone is used (the
// historical behaviour). A --shutdown-timeout in the file also sizes the
// drain budget for the instance being retired (deploy.DrainBudget).
func deployCmd() *cobra.Command {
	var addr string
	var prevBin string
	var serveArgsPath string
	cmd := &cobra.Command{
		Use:   "deploy",
		Short: "Zero-downtime upgrade: start the replacement beside the running proxy, then retire it",
		RunE: func(_ *cobra.Command, _ []string) error {
			cfg, err := app.Resolve()
			if err != nil {
				return err
			}
			exe, err := os.Executable()
			if err != nil {
				return fmt.Errorf("resolve binary: %w", err)
			}
			var serveArgs []string
			// The drain budget follows the retiring instance's own wait: a
			// --shutdown-timeout in the serve args raises it (DrainBudget),
			// otherwise the default derived from the proxy's applies.
			drainTimeout := deploy.DrainBudget(0)
			if serveArgsPath != "" {
				if serveArgs, err = deploy.LoadServeArgs(serveArgsPath); err != nil {
					return err
				}
				if addr, err = deploy.ServeAddr(serveArgs); err != nil {
					return err
				}
				shutdownTimeout, err := deploy.ServeShutdownTimeout(serveArgs)
				if err != nil {
					return err
				}
				drainTimeout = deploy.DrainBudget(shutdownTimeout)
			}
			_, portRaw, err := net.SplitHostPort(addr)
			if err != nil {
				return fmt.Errorf("deploy: --addr must be host:port, got %q: %w", addr, err)
			}
			port, err := strconv.Atoi(portRaw)
			if err != nil {
				return fmt.Errorf("parse port in --addr %q: %w", addr, err)
			}
			opts := deploy.Options{
				Addr:         addr,
				Port:         port,
				PIDFile:      pidFilePath(cfg),
				Bin:          exe,
				PrevBin:      prevBin,
				ServeArgs:    serveArgs,
				DrainTimeout: drainTimeout,
			}
			return deploy.Run(opts)
		},
	}
	cmd.Flags().StringVar(&addr, "addr", defaultListenAddr, "loopback address the proxy serves (ignored when --serve-args is given: the file's --addr wins)")
	cmd.Flags().StringVar(&prevBin, "prev-bin", "", "previous binary to roll back to on failure (empty disables rollback)")
	cmd.Flags().StringVar(&serveArgsPath, "serve-args", "",
		"production serve-arguments file (one argv token per line, e.g. scripts/serve.args); the replacement and rollback start with these arguments")
	return cmd
}
