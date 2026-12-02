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
func deployCmd() *cobra.Command {
	var addr string
	var prevBin string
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
			_, portRaw, err := net.SplitHostPort(addr)
			if err != nil {
				return fmt.Errorf("deploy: --addr must be host:port, got %q: %w", addr, err)
			}
			port, err := strconv.Atoi(portRaw)
			if err != nil {
				return fmt.Errorf("parse port in --addr %q: %w", addr, err)
			}
			opts := deploy.Options{
				Addr:    addr,
				Port:    port,
				PIDFile: pidFilePath(cfg),
				Bin:     exe,
				PrevBin: prevBin,
			}
			return deploy.Run(opts)
		},
	}
	cmd.Flags().StringVar(&addr, "addr", defaultListenAddr, "loopback address the proxy serves")
	cmd.Flags().StringVar(&prevBin, "prev-bin", "", "previous binary to roll back to on failure (empty disables rollback)")
	return cmd
}
