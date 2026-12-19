package main

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
	"github.com/Nodstuff/k8scmdr/internal/state"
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

func TestClusterRowsNameUnreadableRecords(t *testing.T) {
	ok := &v1alpha1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "dev"}}
	bad := &state.UnreadableError{Errs: map[string]error{"clusters/old/cluster.yaml": errors.New("bad yaml")}}
	rows, err := clusterRows(context.Background(), []*v1alpha1.Cluster{ok}, bad)
	if len(rows) != 1 || rows[0].Name != "dev" {
		t.Errorf("rows = %+v, want dev's", rows)
	}
	if err == nil || !strings.Contains(err.Error(), "clusters/old/cluster.yaml") {
		t.Errorf("err = %v, want it to name the unreadable record", err)
	}
	if _, err := clusterRows(context.Background(), nil, errors.New("access denied")); err == nil {
		t.Error("a failed List was not reported")
	}
}
