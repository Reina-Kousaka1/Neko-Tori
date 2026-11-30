//go:build !windows

package bot

import (
	"context"
	"os"
	"syscall"
	"testing"
	"time"
)

func TestRunWithTLSReloadHandlesSIGHUP(t *testing.T) {
	started := make(chan struct{})
	stop := make(chan struct{})
	reloaded := make(chan struct{}, 1)
	runDone := make(chan error, 1)
	go func() {
		runDone <- runWithTLSReload(func(ctx context.Context) error {
			close(started)
			select {
			case <-stop:
				return nil
			case <-ctx.Done():
				return nil
			}
		}, func() error {
			reloaded <- struct{}{}
			return nil
		})
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("runtime did not start")
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
		t.Fatalf("send SIGHUP: %v", err)
	}
	select {
	case <-reloaded:
	case <-time.After(2 * time.Second):
		t.Fatal("SIGHUP did not invoke the TLS reload callback")
	}
	close(stop)
	select {
	case err := <-runDone:
		if err != nil {
			t.Fatalf("runtime result: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("runtime did not stop after its callback returned")
	}
}
