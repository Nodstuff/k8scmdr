package main

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"
)

func TestConfirm(t *testing.T) {
	if !confirm(context.Background(), strings.NewReader("yes\n"), io.Discard, "go?") {
		t.Error("yes was not taken as yes")
	}
	if confirm(context.Background(), strings.NewReader("\n"), io.Discard, "go?") {
		t.Error("an empty answer was taken as yes")
	}

	// A terminal read does not return on Ctrl-C; only the context says so.
	stdin, _ := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	done := make(chan bool, 1)
	go func() { done <- confirm(ctx, stdin, io.Discard, "go?") }()
	select {
	case yes := <-done:
		if yes {
			t.Error("a cancelled prompt was taken as yes")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("confirm still waits for an answer after its context was cancelled")
	}
}
