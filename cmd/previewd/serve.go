package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/z-ph/previewd/internal/backend/compose"
	"github.com/z-ph/previewd/internal/github"
	"github.com/z-ph/previewd/internal/proxy/caddy"
	"github.com/z-ph/previewd/internal/reconcile"
	"github.com/z-ph/previewd/internal/server"
	"github.com/z-ph/previewd/internal/store"
)

func openStore(ctx context.Context, c config) (*store.Store, error) {
	if err := os.MkdirAll(c.dataDir, 0o700); err != nil {
		return nil, err
	}
	return store.Open(ctx, c.database())
}

func newBackend(c config) (*compose.Backend, error) {
	return compose.New(compose.Options{StateDir: c.composeDir(), Env: c.dockerEnv, Network: c.network, Limits: c.limits})
}

// serve runs previewd until ctx is done.
func serve(ctx context.Context, c config, args []string, _, stderr io.Writer) error {
	if len(args) != 0 {
		return errUsage
	}
	if c.webhookSecret == "" {
		return errors.New("PREVIEWD_WEBHOOK_SECRET is required")
	}
	log := slog.New(slog.NewTextHandler(stderr, nil))

	st, err := openStore(ctx, c)
	if err != nil {
		return err
	}
	defer st.Close()
	gh, err := github.New(github.Options{Token: c.token, BaseURL: c.githubAPI})
	if err != nil {
		return err
	}
	backend, err := newBackend(c)
	if err != nil {
		return err
	}
	proxy, err := caddy.New(caddy.Options{Admin: c.caddyAdmin})
	if err != nil {
		return err
	}
	if err := proxy.Check(ctx); err != nil {
		log.Warn("caddy is not ready; previews get their routes once it is", "err", err)
	}
	rec, err := reconcile.New(reconcile.Options{
		GitHub: gh, Store: st, Backend: backend, Proxy: proxy,
		Repos: c.repos, Domain: c.domain, Label: c.label, AllowForks: c.allowForks,
		WorkDir: c.workDir(), Redact: []string{c.dataDir},
		MaxPreviews: c.maxPreviews, MaxDeploys: c.maxDeploys, Logger: log,
	})
	if err != nil {
		return err
	}

	failed := make(chan error, 2)
	closeInternal, err := listen(c.internalListen, server.Internal(st, log), failed)
	if err != nil {
		return err
	}
	defer closeInternal()
	closePublic, err := listen(c.listen, server.Public([]byte(c.webhookSecret), rec.HandleEvent, log), failed)
	if err != nil {
		return err
	}
	log.Info("previewd started", "version", version, "listen", c.listen, "internal", c.internalListen,
		"domain", c.domain, "repos", fmt.Sprint(c.repos))

	work, stopWork := context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan struct{})
	go func() {
		defer close(done)
		rec.Run(work)
	}()
	select {
	case err = <-failed:
	case <-ctx.Done():
		log.Info("shutting down")
	}
	// Refuse webhooks before the work stops: GitHub must not be told that an
	// event was accepted when nobody will look at it.
	closePublic()
	stopWork()
	<-done
	return err
}

// listen serves handler on addr in the background. Serving errors go to
// failed; shutdown stops the server.
func listen(addr string, handler http.Handler, failed chan<- error) (shutdown func(), err error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second,
		WriteTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute}
	go func() {
		if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
			failed <- err
		}
	}()
	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}, nil
}
