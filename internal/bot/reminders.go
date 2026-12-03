package bot

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/Reina-Kousaka1/Neko-Tori/internal/database"
	"github.com/Reina-Kousaka1/Neko-Tori/internal/reminders"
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
				stage, code := reminderErrorDetails(err)
				slog.Warn("durable reminder processing did not complete", "stage", stage, "error_code", code)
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
			stage, code := reminderErrorDetails(err)
			slog.Warn("reminder retention maintenance did not complete", "stage", stage, "error_code", code)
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

func reminderErrorDetails(err error) (string, string) {
	stage := "unknown"
	var processingErr *reminders.ProcessingError
	if errors.As(err, &processingErr) && processingErr.Stage != "" {
		stage = processingErr.Stage
	}
	var remoteErr *database.RemoteError
	if errors.As(err, &remoteErr) {
		return stage, remoteErr.ErrorCode()
	}
	switch {
	case errors.Is(err, database.ErrInvalidResponse):
		return stage, "INVALID_RESPONSE"
	case errors.Is(err, context.DeadlineExceeded):
		return stage, "TIMEOUT"
	case errors.Is(err, reminders.ErrUnavailable):
		return stage, "REMINDER_UNAVAILABLE"
	default:
		return stage, "DELIVERY_FAILED"
	}
}
