package presence

import (
	"context"
	"errors"
	"time"
)

type WorkerOptions struct {
	Schedule       Schedule
	Role           Role
	Ready          func() bool
	ExtraMessages  []Message
	ResolveExtras  func(context.Context) ([]Message, error)
	MusicTracks    func() []MusicTrack
	Update         func(Activity) error
	OnError        func(error)
	Clock          func() time.Time
	MonotonicClock func() time.Duration
	PollInterval   time.Duration
	MinimumGap     time.Duration
	RetryInitial   time.Duration
	RetryMax       time.Duration
	ResolveTimeout time.Duration
}

// Run owns one presence worker. Every wake computes from the newest clock and
// music snapshot, so queued stale states are never applied after a slow retry.
func Run(ctx context.Context, ready <-chan struct{}, options WorkerOptions, done chan<- struct{}) {
	if done != nil {
		defer close(done)
	}
	report := func(err error) {
		if err != nil && options.OnError != nil {
			func() {
				defer func() { _ = recover() }()
				options.OnError(err)
			}()
		}
	}
	catalog, err := LoadCatalog()
	if err != nil {
		report(err)
		return
	}
	if ctx == nil || ready == nil || options.Update == nil || !validRole(options.Role) {
		report(errors.New("presence worker configuration is incomplete"))
		return
	}
	if options.Clock == nil {
		options.Clock = time.Now
	}
	if options.MonotonicClock == nil {
		monotonicStart := time.Now()
		options.MonotonicClock = func() time.Duration { return time.Since(monotonicStart) }
	}
	if options.PollInterval <= 0 {
		options.PollInterval = 2 * time.Second
	}
	if options.MinimumGap <= 0 {
		options.MinimumGap = MinimumGatewayUpdateGap
	} else if options.MinimumGap < MinimumGatewayUpdateGap {
		options.MinimumGap = MinimumGatewayUpdateGap
	}
	if options.ResolveTimeout <= 0 {
		options.ResolveTimeout = 5 * time.Second
	}
	if options.RetryInitial <= 0 {
		options.RetryInitial = time.Second
	}
	if options.RetryMax < options.RetryInitial {
		options.RetryMax = 30 * time.Second
	}
	ticker := time.NewTicker(options.PollInterval)
	defer ticker.Stop()
	var readyState, force bool
	readySignal := ready
	var lastText string
	var lastAppliedAt, nextRetry time.Duration
	var hasApplied bool
	backoff := options.RetryInitial
	var retryText string
	var retryCount int
	const maxRetries = 5
	var lastWindow int64
	var haveWindow bool
	extras := append([]Message(nil), options.ExtraMessages...)
	for {
		if ctx.Err() != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case _, ok := <-readySignal:
			if !ok {
				readySignal = nil
				continue
			}
			readyState, force = true, true
			retryCount, nextRetry = 0, 0
		case <-ticker.C:
		}
		if !readyState || options.Ready != nil && !options.Ready() {
			continue
		}
		now, clockErr := callClock(options.Clock)
		if clockErr != nil {
			report(clockErr)
			continue
		}
		window := options.Schedule.WindowID(now)
		if !haveWindow || lastWindow != window {
			extras = append([]Message(nil), options.ExtraMessages...)
			if options.ResolveExtras != nil {
				resolveCtx, cancel := context.WithTimeout(ctx, options.ResolveTimeout)
				resolved, resolveErr := callResolve(options.ResolveExtras, resolveCtx)
				cancel()
				if resolveErr != nil {
					report(resolveErr)
				} else {
					extras = append(extras, resolved...)
				}
			}
			lastWindow, haveWindow = window, true
		}
		var tracks []MusicTrack
		if options.MusicTracks != nil {
			var tracksErr error
			tracks, tracksErr = callMusicTracks(options.MusicTracks)
			if tracksErr != nil {
				report(tracksErr)
			}
		}
		selection, selectErr := catalog.Select(options.Schedule, options.Role, now, tracks, extras)
		if selectErr != nil {
			report(selectErr)
			continue
		}
		if !force && selection.Activity.Text == lastText {
			continue
		}
		if selection.Activity.Text != retryText {
			retryText, retryCount, nextRetry = selection.Activity.Text, 0, 0
			backoff = options.RetryInitial
		}
		monotonicNow := options.MonotonicClock()
		if retryCount >= maxRetries || monotonicNow < nextRetry ||
			hasApplied && monotonicNow-lastAppliedAt < options.MinimumGap {
			continue
		}
		if ctx.Err() != nil {
			return
		}
		if updateErr := callUpdate(options.Update, selection.Activity); updateErr != nil {
			report(updateErr)
			retryCount++
			nextRetry = monotonicNow + backoff
			backoff = min(backoff*2, options.RetryMax)
			force = retryCount < maxRetries
			continue
		}
		lastText, lastAppliedAt = selection.Activity.Text, monotonicNow
		hasApplied = true
		nextRetry, backoff, force = 0, options.RetryInitial, false
	}
}

func callClock(clock func() time.Time) (now time.Time, err error) {
	defer func() {
		if recover() != nil {
			err = errors.New("presence clock callback failed")
		}
	}()
	return clock(), nil
}

func callResolve(resolve func(context.Context) ([]Message, error), ctx context.Context) (messages []Message, err error) {
	defer func() {
		if recover() != nil {
			err = errors.New("presence context callback failed")
		}
	}()
	return resolve(ctx)
}

func callMusicTracks(snapshot func() []MusicTrack) (tracks []MusicTrack, err error) {
	defer func() {
		if recover() != nil {
			err = errors.New("presence music snapshot failed")
		}
	}()
	return snapshot(), nil
}

func callUpdate(update func(Activity) error, activity Activity) (err error) {
	defer func() {
		if recover() != nil {
			err = errors.New("presence update callback failed")
		}
	}()
	return update(activity)
}
