// Package main provides the command-line entrypoint for moneytracker.
package main

import (
	"context"
	"io"
	"os"
	"os/signal"
	"syscall"
	_ "time/tzdata"

	"github.com/neoautomata/moneytracker/internal/app"
)

type notifyContextFunc func(parent context.Context, signals ...os.Signal) (context.Context, context.CancelFunc)
type appRunnerFunc func(ctx context.Context, args []string, lookupEnv func(string) (string, bool), stdout io.Writer, stderr io.Writer) error

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.LookupEnv, os.Stdout, os.Stderr))
}

func run(parent context.Context, args []string, lookupEnv func(string) (string, bool), stdout, stderr io.Writer) int {
	return runWithDeps(parent, args, lookupEnv, stdout, stderr, signal.NotifyContext, app.Run)
}

func runWithDeps(
	parent context.Context,
	args []string,
	lookupEnv func(string) (string, bool),
	stdout, stderr io.Writer,
	notify notifyContextFunc,
	runApp appRunnerFunc,
) int {
	ctx, stop := notify(parent, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	done := make(chan struct{})
	// Restore default signal handling on the first stop signal so a second signal exits immediately.
	go func() {
		defer close(done)
		<-ctx.Done()
		stop()
	}()
	defer func() {
		stop()
		<-done
	}()

	if err := runApp(ctx, args, lookupEnv, stdout, stderr); err != nil {
		return 1
	}
	return 0
}
