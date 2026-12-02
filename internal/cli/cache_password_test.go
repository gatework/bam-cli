//go:build darwin || linux

package cli

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"
)

func TestPasswordPromptCancellation(t *testing.T) {
	t.Parallel()
	input, feed, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	defer feed.Close()
	prompt, output, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer prompt.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		defer output.Close()
		_, err := readPasswordLine(ctx, input, output)
		done <- err
	}()
	if _, err := prompt.Read(make([]byte, 128)); err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("password read returned %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("password read still waits for input after cancellation")
	}
}
