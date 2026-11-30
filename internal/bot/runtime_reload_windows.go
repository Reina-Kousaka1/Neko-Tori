//go:build windows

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
	// Windows has no SIGHUP equivalent; restart the process after replacing the
	// certificate files to load the new client identity.
	return runWithSignalContext(ctx, nil, run, reloadTLS)
}
