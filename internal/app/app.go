// Package app wires configuration, storage, web routing, background tasks, and network listeners.
package app

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"sync"
	"time"

	"tailscale.com/tsnet"

	"github.com/neoautomata/moneytracker/internal/config"
	"github.com/neoautomata/moneytracker/internal/fx"
	"github.com/neoautomata/moneytracker/internal/store"
	"github.com/neoautomata/moneytracker/internal/web"
)

// listenerFactory creates network listeners and supports test injection.
type listenerFactory interface {
	Listen(ctx context.Context, cfg config.Config) (net.Listener, io.Closer, error)
}

type defaultListenerFactory struct{}

func (f defaultListenerFactory) Listen(ctx context.Context, cfg config.Config) (net.Listener, io.Closer, error) {
	if cfg.ListenMode == "tsnet" {
		ts := &tsnet.Server{
			Hostname: cfg.TailscaleHostname,
			Dir:      cfg.TailscaleDir,
		}
		if err := ts.Start(); err != nil {
			return nil, nil, fmt.Errorf("the tsnet listener failed: %w", err)
		}
		ln, err := ts.Listen("tcp", cfg.ListenAddr)
		if err != nil {
			_ = ts.Close()
			return nil, nil, fmt.Errorf("the tsnet listener failed: %w", err)
		}
		return ln, ts, nil
	}

	ln, err := net.Listen("tcp", cfg.ListenAddr)
	if err != nil {
		return nil, nil, fmt.Errorf("the tcp listener failed: %w", err)
	}
	return ln, nil, nil
}

// Run starts the application with default dependencies.
func Run(ctx context.Context, args []string, getenv func(string) string, stdout io.Writer, stderr io.Writer) error {
	return runWithDeps(ctx, args, getenv, stdout, stderr, defaultListenerFactory{}, time.Now)
}

func runWithDeps(ctx context.Context, args []string, getenv func(string) string, stdout io.Writer, stderr io.Writer, factory listenerFactory, nowFunc func() time.Time) error {
	if factory == nil {
		factory = defaultListenerFactory{}
	}
	if nowFunc == nil {
		nowFunc = time.Now
	}

	cfg, err := config.Parse(args, getenv)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, _ = io.WriteString(stdout, config.Usage())
			return nil
		}
		_, _ = fmt.Fprintf(stderr, "The application detected a configuration error: %v\n", err)
		return err
	}

	logger := log.New(stderr, "", log.LstdFlags)
	if err := runServer(ctx, cfg, logger, factory, nowFunc); err != nil {
		logger.Printf("The application stopped with an error: %v", err)
		return err
	}
	return nil
}

// runServer opens the store, runs allowance tasks, and serves HTTP requests until the context ends.
func runServer(ctx context.Context, cfg config.Config, logger *log.Logger, factory listenerFactory, nowFunc func() time.Time) error {
	if cfg.Verbose > 0 {
		logger.Printf("The application starts moneytracker with listen mode %s.", cfg.ListenMode)
	}

	st, err := store.Open(ctx, cfg.DBPath, cfg.DefaultSettings())
	if err != nil {
		return fmt.Errorf("the application failed to open the store: %w", err)
	}
	defer st.Close()

	if _, err := st.Settings(ctx); err != nil {
		return fmt.Errorf("the application failed to load database settings: %w", err)
	}

	if cfg.AddUser != "" {
		if _, err := st.CreateUser(ctx, cfg.AddUser, false); err != nil {
			logger.Printf("The application failed to add user account %q: %v", cfg.AddUser, err)
		} else {
			logger.Printf("The application added user account %q.", cfg.AddUser)
		}
	}

	if cfg.AddAdmin != "" {
		if err := st.PromoteOrEnsureAdmin(ctx, cfg.AddAdmin); err != nil {
			logger.Printf("The application failed to configure administrator account %q: %v", cfg.AddAdmin, err)
		} else {
			logger.Printf("The application configured administrator account %q.", cfg.AddAdmin)
		}
	}

	if err := st.ApplyAllowance(ctx, nowFunc()); err != nil {
		logger.Printf("The server failed the initial allowance check: %v", err)
	}

	// Start the background ticker for allowance checks.
	tickerCtx, cancelTicker := context.WithCancel(context.Background())
	var tickerWg sync.WaitGroup
	tickerWg.Add(1)
	go func() {
		defer tickerWg.Done()
		ticker := time.NewTicker(1 * time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-tickerCtx.Done():
				return
			case <-ticker.C:
				if err := st.ApplyAllowance(tickerCtx, nowFunc()); err != nil {
					logger.Printf("The server failed the periodic allowance check: %v", err)
				}
			}
		}
	}()

	fxClient := fx.NewClient(cfg.FXAPIURL, cfg.FXCacheTTL, nil, nowFunc)
	handler := web.NewHandler(st, cfg.AuthHeader, cfg.TrustedProxies, nowFunc, logger, fxClient)
	srv := &http.Server{
		Handler:      handler,
		ReadTimeout:  cfg.ReadTimeout,
		WriteTimeout: cfg.WriteTimeout,
	}

	ln, closer, err := factory.Listen(ctx, cfg)
	if err != nil {
		cancelTicker()
		tickerWg.Wait()
		return fmt.Errorf("the server failed to create a listener: %w", err)
	}
	defer func() {
		if closer != nil {
			_ = closer.Close()
		}
	}()

	serverErrCh := make(chan error, 1)
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serverErrCh <- err
			return
		}
		serverErrCh <- nil
	}()

	select {
	case <-ctx.Done():
		if cfg.Verbose > 0 {
			logger.Print("The application received a stop signal. The application stops the server.")
		}
	case err := <-serverErrCh:
		cancelTicker()
		tickerWg.Wait()
		if err != nil {
			return fmt.Errorf("the server failed: %w", err)
		}
		return nil
	}

	// Stop the background ticker before closing the store.
	cancelTicker()
	tickerWg.Wait()

	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancelShutdown()

	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("the server failed to stop: %w", err)
	}

	return nil
}
