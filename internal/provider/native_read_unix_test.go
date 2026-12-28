//go:build unix

package provider

import (
	"context"
	"errors"
	"path/filepath"
	"syscall"
	"testing"
)

// TestNativeReadFileGivesUp: opening a pipe nobody writes to blocks, like a file
// behind an unanswered consent prompt.
func TestNativeReadFileGivesUp(t *testing.T) {
	pipe := filepath.Join(t.TempDir(), "pipe")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := (NativeHost{}).ReadFile(ctx, pipe, 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want the read given up with its context", err)
	}
}
