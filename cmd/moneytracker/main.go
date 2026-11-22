// Package main provides the command-line entrypoint for moneytracker.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/neoautomata/moneytracker/internal/app"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()

	if err := app.Run(ctx, os.Args[1:], os.Getenv, os.Stdout, os.Stderr); err != nil {
		os.Exit(1)
	}
}
