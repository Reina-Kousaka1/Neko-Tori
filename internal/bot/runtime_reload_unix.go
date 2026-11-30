//go:build !windows

package bot

import (
	"context"
	"os"
	"os/signal"
	"syscall"
)

func runWithTLSReload(run func(context.Context) error, reloadTLS func() error) error {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	var reloadSignals chan os.Signal
	if reloadTLS != nil {
		reloadSignals = make(chan os.Signal, 1)
		signal.Notify(reloadSignals, syscall.SIGHUP)
		defer signal.Stop(reloadSignals)
	}
	return runWithSignalContext(ctx, reloadSignals, run, reloadTLS)
}
