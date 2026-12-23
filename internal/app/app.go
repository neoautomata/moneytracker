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
	"net/netip"
	"strings"
	"sync"
	"time"

	"tailscale.com/client/tailscale/apitype"
	"tailscale.com/tsnet"

	"github.com/neoautomata/moneytracker/internal/auth"
	"github.com/neoautomata/moneytracker/internal/config"
	"github.com/neoautomata/moneytracker/internal/fx"
	"github.com/neoautomata/moneytracker/internal/model"
	"github.com/neoautomata/moneytracker/internal/store"
	"github.com/neoautomata/moneytracker/internal/version"
	"github.com/neoautomata/moneytracker/internal/web"
)

const (
	defaultTickInterval   = time.Hour
	maxReadHeaderTimeout  = 5 * time.Second
	defaultIdleTimeout    = 60 * time.Second
	defaultMaxHeaderBytes = 64 << 10
)

type peerAuthResult struct {
	trustedProxy bool
	loginName    string
}

type peerAuthFunc func(ctx context.Context, remoteAddr string) (peerAuthResult, bool)

type whoIsClient interface {
	WhoIs(ctx context.Context, remoteAddr string) (*apitype.WhoIsResponse, error)
}

type listenerBundle struct {
	listener net.Listener
	closer   io.Closer
	peerAuth peerAuthFunc
}

// listenerFactory creates network listeners and supports test injection.
type listenerFactory interface {
	Listen(ctx context.Context, cfg config.Config, logger *log.Logger) (listenerBundle, error)
}

type defaultListenerFactory struct{}

func (f defaultListenerFactory) Listen(ctx context.Context, cfg config.Config, logger *log.Logger) (listenerBundle, error) {
	if err := ctx.Err(); err != nil {
		return listenerBundle{}, fmt.Errorf("the server stopped before opening the listener: %w", err)
	}
	if logger == nil {
		logger = log.New(io.Discard, "", 0)
	}

	if cfg.ListenMode == "tsnet" {
		ts := &tsnet.Server{
			Hostname: cfg.TailscaleHostname,
			Dir:      cfg.TailscaleDir,
			UserLogf: logger.Printf,
		}
		if cfg.Verbose >= 2 {
			ts.Logf = logger.Printf
		}
		if err := ts.Start(); err != nil {
			// Guard against tsnet.Server.Close panicking when Start fails before setting Sys.Bus.
			if sys := ts.Sys(); sys != nil {
				if bus, ok := sys.Bus.GetOK(); ok && bus != nil {
					_ = ts.Close()
				}
			}
			return listenerBundle{}, fmt.Errorf("the tsnet listener failed: %w", err)
		}
		localClient, err := ts.LocalClient()
		if err != nil {
			_ = ts.Close()
			return listenerBundle{}, fmt.Errorf("the tsnet listener failed: %w", err)
		}
		ln, err := ts.Listen("tcp", cfg.ListenAddr)
		if err != nil {
			_ = ts.Close()
			return listenerBundle{}, fmt.Errorf("the tsnet listener failed: %w", err)
		}
		return listenerBundle{
			listener: ln,
			closer:   ts,
			peerAuth: makeWhoIsPeerAuth(localClient, cfg.TrustedProxyTags, cfg.Verbose, logger),
		}, nil
	}

	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", cfg.ListenAddr)
	if err != nil {
		return listenerBundle{}, fmt.Errorf("the tcp listener failed: %w", err)
	}
	return listenerBundle{listener: ln}, nil
}

// trustedTagSet builds a lowercase lookup set from configured Tailscale tags.
func trustedTagSet(tags []string) map[string]struct{} {
	if len(tags) == 0 {
		return nil
	}
	set := make(map[string]struct{}, len(tags))
	for _, tag := range tags {
		normalized := strings.ToLower(strings.TrimSpace(tag))
		if normalized == "" {
			continue
		}
		set[normalized] = struct{}{}
	}
	if len(set) == 0 {
		return nil
	}
	return set
}

// evaluateWhoIs classifies a Tailscale peer as a trusted proxy or an untagged user.
func evaluateWhoIs(who *apitype.WhoIsResponse, trustedTags map[string]struct{}) (peerAuthResult, bool) {
	if who == nil || who.Node == nil {
		return peerAuthResult{}, false
	}
	if len(who.Node.Tags) > 0 {
		for _, tag := range who.Node.Tags {
			if _, ok := trustedTags[strings.ToLower(strings.TrimSpace(tag))]; ok {
				return peerAuthResult{trustedProxy: true}, true
			}
		}
		return peerAuthResult{}, false
	}
	if who.UserProfile == nil {
		return peerAuthResult{}, false
	}
	loginName := strings.TrimSpace(who.UserProfile.LoginName)
	if loginName == "" {
		return peerAuthResult{}, false
	}
	return peerAuthResult{loginName: loginName}, true
}

func makeWhoIsPeerAuth(client whoIsClient, trustedProxyTags []string, verbose int, logger *log.Logger) peerAuthFunc {
	if client == nil {
		return nil
	}
	trustedTags := trustedTagSet(trustedProxyTags)
	return func(ctx context.Context, remoteAddr string) (peerAuthResult, bool) {
		who, err := client.WhoIs(ctx, remoteAddr)
		if err != nil {
			if verbose >= 2 && logger != nil {
				logger.Printf("The server rejected peer %q during Tailscale identity lookup: %v", remoteAddr, err)
			}
			return peerAuthResult{}, false
		}
		res, ok := evaluateWhoIs(who, trustedTags)
		if !ok && who != nil && who.Node != nil && len(who.Node.Tags) > 0 && verbose >= 1 && logger != nil {
			logger.Printf("The server rejected Tailscale peer %q with untrusted tags %v.", remoteAddr, who.Node.Tags)
		}
		return res, ok
	}
}

// withPeerAuth requires peer authentication and attaches trusted proxy or user identity to the context.
func withPeerAuth(next http.Handler, trustedProxies []netip.Prefix, resolve peerAuthFunc) http.Handler {
	if resolve == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(auth.WithPeerAuthRequired(r.Context()))
		if !auth.IsTrustedProxy(r, trustedProxies) {
			if res, ok := resolve(r.Context(), r.RemoteAddr); ok {
				if res.trustedProxy {
					r = r.WithContext(auth.WithTrustedProxy(r.Context()))
				} else if res.loginName != "" {
					r = r.WithContext(auth.WithPeerIdentity(r.Context(), res.loginName))
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

// newHealthHandler serves GET and HEAD health checks on /healthz.
func newHealthHandler(ping func(context.Context) error) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		if ping != nil {
			if err := ping(r.Context()); err != nil {
				w.WriteHeader(http.StatusServiceUnavailable)
				if r.Method == http.MethodGet {
					_, _ = io.WriteString(w, "unhealthy\n")
				}
				return
			}
		}
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, "ok\n")
		}
	})
}

// newHTTPServer builds the HTTP server with bounded timeouts and header limits.
func newHTTPServer(cfg config.Config, handler http.Handler, logger *log.Logger, baseCtx context.Context) *http.Server {
	return &http.Server{
		Handler:           handler,
		BaseContext:       func(net.Listener) context.Context { return baseCtx },
		ReadTimeout:       cfg.ReadTimeout,
		ReadHeaderTimeout: min(maxReadHeaderTimeout, cfg.ReadTimeout),
		WriteTimeout:      cfg.WriteTimeout,
		IdleTimeout:       defaultIdleTimeout,
		MaxHeaderBytes:    defaultMaxHeaderBytes,
		ErrorLog:          logger,
	}
}

// Run starts the server with default dependencies.
func Run(ctx context.Context, args []string, lookupEnv func(string) (string, bool), stdout io.Writer, stderr io.Writer) error {
	return runWithVersion(ctx, args, lookupEnv, stdout, stderr, defaultListenerFactory{}, time.Now, defaultTickInterval, version.Current())
}

func runWithDeps(
	ctx context.Context,
	args []string,
	lookupEnv func(string) (string, bool),
	stdout io.Writer,
	stderr io.Writer,
	factory listenerFactory,
	nowFunc func() time.Time,
	tickInterval time.Duration,
) error {
	return runWithVersion(ctx, args, lookupEnv, stdout, stderr, factory, nowFunc, tickInterval, version.Current())
}

func runWithVersion(
	ctx context.Context,
	args []string,
	lookupEnv func(string) (string, bool),
	stdout io.Writer,
	stderr io.Writer,
	factory listenerFactory,
	nowFunc func() time.Time,
	tickInterval time.Duration,
	appVersion string,
) error {
	if factory == nil {
		factory = defaultListenerFactory{}
	}
	if nowFunc == nil {
		nowFunc = time.Now
	}
	if tickInterval <= 0 {
		tickInterval = defaultTickInterval
	}

	cfg, err := config.Parse(args, lookupEnv)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, _ = io.WriteString(stdout, config.Usage())
			return nil
		}
		if errors.Is(err, config.ErrVersion) {
			displayVersion := strings.TrimSpace(appVersion)
			if displayVersion == "" {
				displayVersion = "unknown"
			}
			_, _ = fmt.Fprintln(stdout, displayVersion)
			return nil
		}
		_, _ = fmt.Fprintf(stderr, "The server detected a configuration error: %v\n", err)
		return err
	}

	logger := log.New(stderr, "", log.LstdFlags)
	if err := runServer(ctx, cfg, logger, factory, nowFunc, tickInterval, appVersion); err != nil {
		logger.Printf("The server stopped with an error: %v", err)
		return err
	}
	return nil
}

// runServer opens the store, runs allowance tasks, and serves HTTP requests until the context ends.
func runServer(
	ctx context.Context,
	cfg config.Config,
	logger *log.Logger,
	factory listenerFactory,
	nowFunc func() time.Time,
	tickInterval time.Duration,
	appVersion string,
) (retErr error) {
	if cfg.Verbose > 0 {
		logger.Printf("The server starts moneytracker with listen mode %s.", cfg.ListenMode)
	}
	if cfg.Verbose >= 2 {
		logger.Printf("The server uses address %s, database %s, %d trusted proxy prefixes, and %d trusted proxy tags.", cfg.ListenAddr, cfg.DBPath, len(cfg.TrustedProxies), len(cfg.TrustedProxyTags))
	}
	if cfg.ListenMode == "tcp" && len(cfg.TrustedProxies) == 0 {
		logger.Print("Warning: The server ignores proxy authentication headers in tcp mode until you set --trusted_proxies.")
	}
	if cfg.Verbose >= 1 && cfg.ListenMode == "tsnet" && len(cfg.TrustedProxies) == 0 && len(cfg.TrustedProxyTags) == 0 {
		logger.Print("The server uses Tailscale user authentication in tsnet mode. The server rejects tagged nodes until you set --trusted_proxies or --trusted_proxy_tags.")
	}

	st, err := store.Open(ctx, cfg.DBPath, cfg.DefaultSettings())
	if err != nil {
		return fmt.Errorf("the server failed to open the store: %w", err)
	}
	defer func() {
		if closeErr := st.Close(); closeErr != nil {
			logger.Printf("The server failed to close the store: %v", closeErr)
			if retErr == nil {
				retErr = fmt.Errorf("the server failed to close the store: %w", closeErr)
			}
		}
	}()

	if cfg.AddUser != "" {
		if _, err := st.CreateUser(ctx, cfg.AddUser, false); err != nil {
			if errors.Is(err, model.ErrDuplicateUsername) {
				logger.Printf("The server skipped user account %q because it already exists.", cfg.AddUser)
			} else {
				return fmt.Errorf("the server failed to add user account %q: %w", cfg.AddUser, err)
			}
		} else {
			logger.Printf("The server added user account %q.", cfg.AddUser)
		}
	}

	if cfg.AddAdmin != "" {
		if err := st.PromoteOrEnsureAdmin(ctx, cfg.AddAdmin); err != nil {
			return fmt.Errorf("the server failed to configure administrator account %q: %w", cfg.AddAdmin, err)
		}
		logger.Printf("The server configured administrator account %q.", cfg.AddAdmin)
	}

	if err := st.ApplyAllowance(ctx, nowFunc()); err != nil {
		return fmt.Errorf("the server failed the initial allowance check: %w", err)
	}
	if cfg.Verbose >= 2 {
		logger.Print("The server completed the initial allowance check.")
	}

	bundle, err := factory.Listen(ctx, cfg, logger)
	if err != nil {
		return fmt.Errorf("the server failed to create a listener: %w", err)
	}
	if bundle.listener == nil {
		if bundle.closer != nil {
			_ = bundle.closer.Close()
		}
		return errors.New("the server received a nil listener")
	}
	if bundle.closer != nil {
		defer func() {
			if closeErr := bundle.closer.Close(); closeErr != nil {
				logger.Printf("The server failed to close the listener backend: %v", closeErr)
				if retErr == nil {
					retErr = fmt.Errorf("the server failed to close the listener backend: %w", closeErr)
				}
			}
		}()
	}
	defer func() {
		if closeErr := bundle.listener.Close(); closeErr != nil && !errors.Is(closeErr, net.ErrClosed) {
			logger.Printf("The server failed to close the listener: %v", closeErr)
			if retErr == nil {
				retErr = fmt.Errorf("the server failed to close the listener: %w", closeErr)
			}
		}
	}()

	var healthLn net.Listener
	if cfg.HealthListenAddr != "" {
		var lc net.ListenConfig
		healthLn, err = lc.Listen(ctx, "tcp", cfg.HealthListenAddr)
		if err != nil {
			return fmt.Errorf("the server failed to create a health listener: %w", err)
		}
		defer func() {
			if closeErr := healthLn.Close(); closeErr != nil && !errors.Is(closeErr, net.ErrClosed) {
				logger.Printf("The server failed to close the health listener: %v", closeErr)
				if retErr == nil {
					retErr = fmt.Errorf("the server failed to close the health listener: %w", closeErr)
				}
			}
		}()
	}

	// Start the background ticker after the listener opens.
	tickerCtx, cancelTicker := context.WithCancel(context.Background())
	var tickerWg sync.WaitGroup
	tickerWg.Add(1)
	go func() {
		defer tickerWg.Done()
		ticker := time.NewTicker(tickInterval)
		defer ticker.Stop()
		for {
			select {
			case <-tickerCtx.Done():
				return
			case <-ticker.C:
				if err := st.ApplyAllowance(tickerCtx, nowFunc()); err != nil {
					logger.Printf("The server failed the periodic allowance check: %v", err)
				} else if cfg.Verbose >= 2 {
					logger.Print("The server completed the periodic allowance check.")
				}
			}
		}
	}()
	defer func() {
		cancelTicker()
		tickerWg.Wait()
	}()

	fxClient := fx.NewClient(cfg.FXAPIURL, cfg.FXCacheTTL, nil, nowFunc)
	handler := withPeerAuth(
		web.NewHandler(st, cfg.AuthHeader, cfg.TrustedProxies, nowFunc, logger, fxClient, appVersion),
		cfg.TrustedProxies,
		bundle.peerAuth,
	)

	baseCtx, cancelBase := context.WithCancel(context.Background())
	defer cancelBase()
	srv := newHTTPServer(cfg, handler, logger, baseCtx)

	if cfg.Verbose >= 2 {
		logger.Printf("The server listens on %s.", bundle.listener.Addr().String())
	}

	serverErrCh := make(chan error, 1)
	go func() {
		if err := srv.Serve(bundle.listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serverErrCh <- err
			return
		}
		serverErrCh <- nil
	}()

	var healthSrv *http.Server
	var healthErrCh chan error
	if healthLn != nil {
		healthSrv = newHTTPServer(cfg, newHealthHandler(st.Ping), logger, baseCtx)
		if cfg.Verbose >= 2 {
			logger.Printf("The health server listens on %s.", healthLn.Addr().String())
		}
		healthErrCh = make(chan error, 1)
		go func() {
			if err := healthSrv.Serve(healthLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
				healthErrCh <- err
				return
			}
			healthErrCh <- nil
		}()
	}

	select {
	case <-ctx.Done():
		if cfg.Verbose > 0 {
			logger.Print("The server received a stop signal. The server stops now.")
		}
	case err := <-serverErrCh:
		if healthSrv != nil {
			_ = healthSrv.Close()
			<-healthErrCh
		}
		if err != nil {
			return fmt.Errorf("the server failed: %w", err)
		}
		return nil
	case err := <-healthErrCh:
		_ = srv.Close()
		<-serverErrCh
		if err != nil {
			return fmt.Errorf("the health server failed: %w", err)
		}
		return nil
	}

	// Stop the background ticker before closing the store.
	cancelTicker()
	tickerWg.Wait()

	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancelShutdown()

	if healthSrv != nil {
		if err := healthSrv.Shutdown(shutdownCtx); err != nil {
			cancelBase()
			_ = healthSrv.Close()
			if serveErr := <-healthErrCh; serveErr != nil {
				logger.Printf("The health server stopped serving with an error: %v", serveErr)
			}
			_ = srv.Close()
			<-serverErrCh
			return fmt.Errorf("the health server failed to stop: %w", err)
		}
		if err := <-healthErrCh; err != nil {
			_ = srv.Close()
			<-serverErrCh
			return fmt.Errorf("the health server failed: %w", err)
		}
	}

	if err := srv.Shutdown(shutdownCtx); err != nil {
		cancelBase()
		_ = srv.Close()
		if serveErr := <-serverErrCh; serveErr != nil {
			logger.Printf("The server stopped serving with an error: %v", serveErr)
		}
		return fmt.Errorf("the server failed to stop: %w", err)
	}
	if err := <-serverErrCh; err != nil {
		return fmt.Errorf("the server failed: %w", err)
	}

	return nil
}
