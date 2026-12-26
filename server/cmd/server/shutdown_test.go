package main

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestServeGracefullyWaitsForPendingPublishes(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var published atomic.Bool
	releasePublish := make(chan struct{})
	waitStarted := make(chan struct{})
	waitPending := func() {
		close(waitStarted)
		<-releasePublish
		published.Store(true)
	}

	srv := &http.Server{
		Addr:    "127.0.0.1:0",
		Handler: http.NewServeMux(),
	}
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))

	doneErr := make(chan error, 1)
	go func() {
		doneErr <- serveGracefullyWithDrain(ctx, srv, logger, waitPending, 2*time.Second)
	}()

	// Give server goroutine a moment to enter ListenAndServe before triggering shutdown.
	time.Sleep(30 * time.Millisecond)
	cancel()

	select {
	case <-waitStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("shutdown did not invoke waitPendingPublishes")
	}

	// Shutdown must stay blocked until pending publishes finish.
	select {
	case err := <-doneErr:
		t.Fatalf("serveGracefullyWithDrain returned before pending publishes finished (err=%v, published=%v)", err, published.Load())
	case <-time.After(80 * time.Millisecond):
	}

	close(releasePublish)
	select {
	case err := <-doneErr:
		if err != nil {
			t.Fatalf("serveGracefullyWithDrain returned error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("serveGracefullyWithDrain did not return after pending publishes finished")
	}
	if !published.Load() {
		t.Fatal("expected pending publishes to complete before shutdown returned")
	}
}

func TestWaitPendingPublishesRespectsBoundedTimeout(t *testing.T) {
	t.Parallel()

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	blockForever := make(chan struct{})
	t.Cleanup(func() { close(blockForever) })

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()

	start := time.Now()
	err := waitPendingPublishesWithTimeout(ctx, func() { <-blockForever }, logger)
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("expected context deadline error when publish drain times out")
	}
	if elapsed > time.Second {
		t.Fatalf("waitPendingPublishesWithTimeout took too long: %v", elapsed)
	}
	if !strings.Contains(logBuf.String(), "realtime_publish_drain_timeout") {
		t.Fatalf("expected realtime_publish_drain_timeout warning in logs, got: %s", logBuf.String())
	}
}
