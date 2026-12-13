package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"syscall"
	"time"

	"github.com/z-ph/previewd/internal/backend/compose"
	"github.com/z-ph/previewd/internal/reconcile"
	"github.com/z-ph/previewd/internal/server"
	"github.com/z-ph/previewd/internal/source"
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
	log := slog.New(slog.NewTextHandler(stderr, nil))

	st, err := openStore(ctx, c)
	if err != nil {
		return err
	}
	defer st.Close()
	sources, err := source.Open(c.sourcesDir(), source.Limits{})
	if err != nil {
		return err
	}
	backend, err := newBackend(c)
	if err != nil {
		return err
	}
	rec, err := reconcile.New(reconcile.Options{
		Store: st, Sources: sources, Backend: backend, Domain: c.domain,
		WorkDir: c.workDir(), Redact: []string{c.dataDir},
		MaxPreviews: c.maxPreviews, MaxDeploys: c.maxDeploys, Expire: c.expire, Logger: log,
	})
	if err != nil {
		return err
	}

	failed := make(chan error, 1)
	stopServing, err := listen(c.listen, server.New(c.token, st, rec, server.Info{
		Version: version, Domain: c.domain, MaxPreviews: c.maxPreviews, Disk: func() (uint64, error) { return freeDisk(c.dataDir) },
	}, log), failed)
	if err != nil {
		return err
	}
	log.Info("previewd started", "version", version, "listen", c.listen, "domain", c.domain)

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
	stopServing()
	stopWork()
	<-done
	return err
}

// freeDisk returns the free bytes of the disk that dir is on. The volume of
// previewd is where Docker keeps everything else, too.
func freeDisk(dir string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, err
	}
	return st.Bavail * uint64(st.Bsize), nil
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
