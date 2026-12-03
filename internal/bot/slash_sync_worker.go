package bot

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/bwmarrin/discordgo"
)

type slashCommandSyncError struct {
	stage   string
	command string
	cause   error
}

func (e *slashCommandSyncError) Error() string {
	if e == nil {
		return "slash command sync failed"
	}
	if e.command != "" {
		return "slash command sync " + e.stage + " failed for " + e.command
	}
	return "slash command sync " + e.stage + " failed"
}

func (e *slashCommandSyncError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.cause
}

func runSlashCommandSync(ctx context.Context, done chan<- struct{}, ready <-chan struct{}, isReady func() bool, syncCommands func() error) {
	runSlashCommandSyncWithBackoff(ctx, done, ready, isReady, syncCommands, 15*time.Second, 15*time.Minute)
}

func runSlashCommandSyncWithBackoff(ctx context.Context, done chan<- struct{}, ready <-chan struct{}, isReady func() bool,
	syncCommands func() error, initialBackoff, maximumBackoff time.Duration) {
	defer close(done)
	if ctx == nil || ready == nil || isReady == nil || syncCommands == nil || initialBackoff <= 0 || maximumBackoff < initialBackoff {
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-ready:
		}
		if !isReady() {
			continue
		}
		backoff := initialBackoff
		for {
			if ctx.Err() != nil || !isReady() {
				break
			}
			slog.Info("Discord slash command synchronization started")
			if err := syncCommands(); err == nil {
				slog.Info("Discord slash command synchronization completed")
				break
			} else {
				attrs := []any{"failure", err.Error()}
				var syncErr *slashCommandSyncError
				if errors.As(err, &syncErr) {
					attrs = append(attrs, "stage", syncErr.stage)
					if syncErr.command != "" {
						attrs = append(attrs, "command", syncErr.command)
					}
				}
				var restErr *discordgo.RESTError
				if errors.As(err, &restErr) && restErr.Response != nil {
					attrs = append(attrs, "http_status", restErr.Response.StatusCode)
					if restErr.Message != nil {
						attrs = append(attrs, "discord_error_code", restErr.Message.Code)
					}
				}
				slog.Warn("Discord slash command synchronization failed; retry scheduled", attrs...)
			}
			timer := time.NewTimer(backoff)
			select {
			case <-ctx.Done():
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				return
			case <-ready:
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				backoff = initialBackoff
			case <-timer.C:
				if backoff < maximumBackoff {
					backoff *= 2
					if backoff > maximumBackoff {
						backoff = maximumBackoff
					}
				}
			}
		}
	}
}
