package bot

import (
	"context"
	"log/slog"
	"time"
)

func (b *Bot) runReminderWorker(ctx context.Context, done chan<- struct{}) {
	defer close(done)
	if b == nil || b.reminderService == nil {
		<-ctx.Done()
		return
	}
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	maintenanceTicker := time.NewTicker(24 * time.Hour)
	defer maintenanceTicker.Stop()
	process := func() {
		if !b.ready.Load() || b.session == nil || b.session.State == nil {
			return
		}
		for count := 0; count < 8; count++ {
			requestCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			processed, err := b.reminderService.ProcessOne(requestCtx)
			cancel()
			if err != nil {
				slog.Warn("durable reminder processing did not complete")
				return
			}
			if !processed {
				return
			}
		}
	}
	maintain := func() {
		if !b.ready.Load() {
			return
		}
		requestCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		if err := b.reminderService.Maintain(requestCtx); err != nil {
			slog.Warn("reminder retention maintenance did not complete")
		}
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-b.reminderReady:
			maintain()
			process()
		case <-ticker.C:
			process()
		case <-maintenanceTicker.C:
			maintain()
		}
	}
}
