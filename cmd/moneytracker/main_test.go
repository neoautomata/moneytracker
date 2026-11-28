package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func emptyLookupEnv(string) (string, bool) {
	return "", false
}

func TestRunHelp(t *testing.T) {
	var stdout, stderr bytes.Buffer

	code := run(context.Background(), []string{"--help"}, emptyLookupEnv, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("run(--help) exit code = %d, want 0 (stderr=%s)", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "Usage: moneytracker [flags]") {
		t.Fatalf("stdout missing usage text: %s", stdout.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("expected empty stderr on --help, got: %s", stderr.String())
	}
}

func TestRunInvalidConfig(t *testing.T) {
	var stdout, stderr bytes.Buffer

	code := run(context.Background(), nil, emptyLookupEnv, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("run() without db_path exit code = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "The server detected a configuration error:") {
		t.Fatalf("stderr missing configuration error: %s", stderr.String())
	}
}

func TestRunUsesLookupEnvAndStopsOnContextCancel(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "main_test.db")
	lookupEnv := func(key string) (string, bool) {
		if key == "MONEYTRACKER_DB_PATH" {
			return dbPath, true
		}
		return "", false
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var stdout syncBuffer
	var stderr syncBuffer
	codeCh := make(chan int, 1)
	go func() {
		codeCh <- run(ctx, []string{"--listen_addr", "127.0.0.1:0", "--v", "2"}, lookupEnv, &stdout, &stderr)
	}()

	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(stderr.String(), "The server listens on ") {
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("timed out waiting for server to start; stderr=%s", stderr.String())
		}
		time.Sleep(10 * time.Millisecond)
	}

	cancel()

	select {
	case code := <-codeCh:
		if code != 0 {
			t.Fatalf("run exit code = %d, want 0; stderr=%s", code, stderr.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for run to stop")
	}
}

func TestRunRestoresDefaultSignalHandlingBeforeAppExits(t *testing.T) {
	var stopCalls atomic.Int32
	stopCalled := make(chan struct{})
	var stopOnce sync.Once

	sigCtx, triggerSignal := context.WithCancel(context.Background())
	fakeNotify := func(parent context.Context, signals ...os.Signal) (context.Context, context.CancelFunc) {
		return sigCtx, func() {
			stopCalls.Add(1)
			triggerSignal()
			stopOnce.Do(func() { close(stopCalled) })
		}
	}

	started := make(chan struct{})
	fakeRunApp := func(ctx context.Context, args []string, lookupEnv func(string) (string, bool), stdout, stderr io.Writer) error {
		close(started)
		<-ctx.Done()
		select {
		case <-stopCalled:
			return nil
		case <-time.After(3 * time.Second):
			t.Error("stop() was not called immediately after first signal")
			return context.DeadlineExceeded
		}
	}

	var stdout, stderr bytes.Buffer
	codeCh := make(chan int, 1)
	go func() {
		codeCh <- runWithDeps(context.Background(), nil, emptyLookupEnv, &stdout, &stderr, fakeNotify, fakeRunApp)
	}()

	<-started
	triggerSignal()

	select {
	case code := <-codeCh:
		if code != 0 {
			t.Fatalf("runWithDeps exit code = %d, want 0", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for runWithDeps to exit")
	}
	if stopCalls.Load() < 1 {
		t.Fatalf("expected stop to be called at least once, got %d", stopCalls.Load())
	}
}

func TestRunCancelsOnOSSignal(t *testing.T) {
	started := make(chan struct{})
	causeCh := make(chan error, 1)

	fakeRunApp := func(ctx context.Context, args []string, lookupEnv func(string) (string, bool), stdout, stderr io.Writer) error {
		close(started)
		<-ctx.Done()
		causeCh <- context.Cause(ctx)
		return nil
	}

	var stdout, stderr bytes.Buffer
	signalCodeCh := make(chan int, 1)
	go func() {
		signalCodeCh <- runWithDeps(context.Background(), nil, emptyLookupEnv, &stdout, &stderr, signal.NotifyContext, fakeRunApp)
	}()

	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for app runner to start")
	}

	if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
		t.Fatalf("syscall.Kill(SIGHUP) failed: %v", err)
	}

	select {
	case cause := <-causeCh:
		if cause == nil || !strings.Contains(cause.Error(), "hangup") {
			t.Fatalf("unexpected context cause = %v, want hangup signal", cause)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for context cancellation cause")
	}

	select {
	case code := <-signalCodeCh:
		if code != 0 {
			t.Fatalf("runWithDeps exit code = %d, want 0", code)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for runWithDeps to exit")
	}
}
