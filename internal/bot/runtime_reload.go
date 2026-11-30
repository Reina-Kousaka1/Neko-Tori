package bot

import (
	"context"
	"log/slog"
	"os"
)

func runWithSignalContext(ctx context.Context, reloadSignals <-chan os.Signal, run func(context.Context) error, reloadTLS func() error) error {
	runDone := make(chan error, 1)
	go func() { runDone <- run(ctx) }()
	for {
		select {
		case err := <-runDone:
			return err
		case <-ctx.Done():
			return <-runDone
		case _, ok := <-reloadSignals:
			if !ok {
				reloadSignals = nil
				continue
			}
			if reloadTLS == nil {
				continue
			}
			if err := reloadTLS(); err != nil {
				slog.Error("NekoDB TLS identity reload failed; the previous identity remains active")
				continue
			}
			slog.Info("NekoDB TLS identity reloaded")
		}
	}
}
