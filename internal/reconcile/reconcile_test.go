package reconcile

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/z-ph/previewd/internal/backend"
	backendfake "github.com/z-ph/previewd/internal/backend/fake"
	"github.com/z-ph/previewd/internal/source"
	"github.com/z-ph/previewd/internal/spec"
	"github.com/z-ph/previewd/internal/store"
)

var (
	repo = spec.Repo{Owner: "acme", Name: "app"}
	ref  = spec.PRRef{Repo: repo, Number: 1}
	sha1 = strings.Repeat("a", 40)
	sha2 = strings.Repeat("b", 40)
	ctx  = context.Background()
)

const composeFile = `
services: {web: {image: nginx}}
x-preview:
  expose: {service: web, port: 80}
`

const composeWithInit = composeFile + `  init: {service: web, command: seed}
`

// archive returns sources that have compose as their compose file.
func archive(t *testing.T, compose string) []byte {
	t.Helper()
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	tw := tar.NewWriter(zw)
	err := tw.WriteHeader(&tar.Header{Name: "app/" + spec.ConfigPath, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(compose))})
	_, werr := tw.Write([]byte(compose))
	if err := errors.Join(err, werr, tw.Close(), zw.Close()); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// gated is a backend whose Up waits for gate, if there is one.
type gated struct {
	*backendfake.Backend
	mu      sync.Mutex
	gate    chan struct{}
	active  int
	maxSeen int
}

func (g *gated) Up(ctx context.Context, req backend.UpRequest) (string, error) {
	g.mu.Lock()
	g.active++
	g.maxSeen = max(g.maxSeen, g.active)
	gate := g.gate
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		g.active--
		g.mu.Unlock()
	}()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	return g.Backend.Up(ctx, req)
}

func (g *gated) running() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.active
}

type world struct {
	t       *testing.T
	store   *store.Store
	backend *gated
	sources string
	r       *Reconciler
	opts    Options
	now     time.Time
}

func newWorld(t *testing.T, change func(*Options)) *world {
	t.Helper()
	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	w := &world{t: t, store: st, backend: &gated{Backend: &backendfake.Backend{}}, sources: filepath.Join(t.TempDir(), "sources"),
		now: time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)}
	w.opts = Options{Store: st, Backend: w.backend, Domain: "example.com", WorkDir: filepath.Join(t.TempDir(), "work"),
		Now: func() time.Time { return w.now }}
	if change != nil {
		change(&w.opts)
	}
	w.restart()
	return w
}

// restart replaces the reconciler, as a restarted previewd would.
func (w *world) restart() {
	w.t.Helper()
	var err error
	if w.opts.Sources, err = source.Open(w.sources, source.Limits{}); err != nil {
		w.t.Fatal(err)
	}
	if w.r, err = New(w.opts); err != nil {
		w.t.Fatal(err)
	}
}

// pushOf is a request to deploy sha with the given compose file.
func (w *world) pushOf(sha, compose string) request {
	w.t.Helper()
	a, err := w.opts.Sources.Receive(bytes.NewReader(archive(w.t, compose)))
	if err != nil {
		w.t.Fatal(err)
	}
	return request{push: &push{sha: sha, archive: a, at: w.now}}
}

func (w *world) push(sha string) request { return w.pushOf(sha, composeFile) }

func (w *world) sync(req request) error { return w.r.sync(ctx, ref, req) }

func (w *world) mustSync(req request) {
	w.t.Helper()
	if err := w.sync(req); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) mustFail(req request) {
	w.t.Helper()
	if err := w.sync(req); err == nil {
		w.t.Fatal("no error")
	}
}

func (w *world) wantStatus(s spec.Status) spec.Preview {
	w.t.Helper()
	p, err := w.store.Get(ctx, ref)
	if err != nil {
		w.t.Fatal(err)
	}
	if p.Status != s {
		w.t.Fatalf("status = %s (%s), want %s", p.Status, p.Error, s)
	}
	return p
}

// wantGone checks that nothing is left of ref.
func (w *world) wantGone() {
	w.t.Helper()
	if _, err := w.store.Get(ctx, ref); !errors.Is(err, store.ErrNotFound) {
		w.t.Errorf("row still there: %v", err)
	}
	if _, ok := w.backend.Get(ref); ok {
		w.t.Error("backend still runs the preview")
	}
	if _, err := os.Stat(filepath.Join(w.sources, ref.Project())); err == nil {
		w.t.Error("sources still there")
	}
}

// served returns the upstream of every host that previewd forwards.
func (w *world) served() map[string]string {
	w.t.Helper()
	previews, err := w.store.List(ctx)
	if err != nil {
		w.t.Fatal(err)
	}
	out := map[string]string{}
	for _, p := range previews {
		if p.Upstream != "" {
			out[p.Host] = p.Upstream
		}
	}
	return out
}

func (w *world) ups() int {
	p, _ := w.backend.Get(ref)
	return p.Ups
}

func TestNewValidates(t *testing.T) {
	good := newWorld(t, nil).opts
	for name, change := range map[string]func(*Options){
		"store":   func(o *Options) { o.Store = nil },
		"sources": func(o *Options) { o.Sources = nil },
		"backend": func(o *Options) { o.Backend = nil },
		"domain":  func(o *Options) { o.Domain = "" },
		"workdir": func(o *Options) { o.WorkDir = "relative" },
	} {
		o := good
		change(&o)
		if _, err := New(o); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestLifecycle(t *testing.T) {
	w := newWorld(t, nil)
	w.mustSync(w.pushOf(sha1, composeWithInit))
	p := w.wantStatus(spec.StatusReady)
	if p.HeadSHA != sha1 || p.URL != "https://"+ref.Host("example.com") || !p.Initialized || !p.PushedAt.Equal(w.now) {
		t.Errorf("preview %+v", p)
	}
	if want := ref.Project() + ":80"; w.served()[p.Host] != want {
		t.Errorf("served %v, want %s", w.served(), want)
	}

	w.now = w.now.Add(time.Hour)
	w.mustSync(w.pushOf(sha2, composeWithInit))
	if p := w.wantStatus(spec.StatusReady); p.HeadSHA != sha2 || !p.PushedAt.Equal(w.now) {
		t.Errorf("after the update: %+v", p)
	}
	if b, _ := w.backend.Get(ref); b.Ups != 2 || b.Inits != 1 {
		t.Errorf("ups %d, inits %d", b.Ups, b.Inits)
	}
	if entries, _ := os.ReadDir(w.opts.WorkDir); len(entries) != 0 {
		t.Errorf("unpacked sources left: %v", entries)
	}
	w.mustSync(request{})          // nothing to do
	w.mustSync(w.pushOf(sha2, "")) // the same commit again
	if w.ups() != 2 {
		t.Error("deployed a commit that runs already")
	}

	w.mustSync(request{remove: true})
	w.wantGone()
	w.mustSync(request{remove: true}) // already gone
}

func TestFailures(t *testing.T) {
	for name, tt := range map[string]struct {
		compose string
		upErr   error
		want    string
	}{
		"no expose": {"services: {}", nil, "invalid .preview/compose.yml"},
		"build":     {composeFile, errors.New("exit status 1"), "deploy failed: exit status 1"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, nil)
			w.backend.UpErr = tt.upErr
			w.mustFail(w.pushOf(sha1, tt.compose))
			if p := w.wantStatus(spec.StatusFailed); !strings.Contains(p.Error, tt.want) {
				t.Errorf("error %q, want %q", p.Error, tt.want)
			}
			w.backend.UpErr = nil
			w.mustSync(request{})
			w.wantStatus(spec.StatusFailed) // not tried again by itself
			w.mustSync(w.push(sha1))
			w.wantStatus(spec.StatusReady) // but when a client asks
		})
	}
}

func TestBadArchive(t *testing.T) {
	w := newWorld(t, nil)
	a, err := w.opts.Sources.Receive(strings.NewReader("not a tarball"))
	if err != nil {
		t.Fatal(err)
	}
	w.mustFail(request{push: &push{sha: sha1, archive: a, at: w.now}})
	if p := w.wantStatus(spec.StatusFailed); !strings.Contains(p.Error, "reading the sources failed") {
		t.Errorf("error %q", p.Error)
	}
}

func TestErrorsAreRedacted(t *testing.T) {
	w := newWorld(t, func(o *Options) { o.Redact = []string{"/var/lib/previewd"} })
	w.backend.UpErr = errors.New("open " + w.opts.WorkDir + "/x and /var/lib/previewd/y")
	w.mustFail(w.push(sha1))
	if p := w.wantStatus(spec.StatusFailed); p.Error != "deploy failed: open …/x and …/y" {
		t.Errorf("error %q", p.Error)
	}
	if got := (&stepError{what: "saving failed", err: errors.New("disk"), internal: true}).public(); strings.Contains(got, "disk") {
		t.Errorf("clients see details about the host: %q", got)
	}
}

func TestFailedUpdateKeepsOldVersion(t *testing.T) {
	w := newWorld(t, nil)
	w.mustSync(w.push(sha1))
	w.backend.UpErr = errors.New("boom")
	w.mustFail(w.push(sha2))
	w.wantStatus(spec.StatusFailed)
	if len(w.served()) != 1 {
		t.Error("the running version is not served any more")
	}
}

func TestNotRunning(t *testing.T) {
	w := newWorld(t, nil)
	w.mustSync(w.push(sha1))

	w.backend.StatusErr = errors.New("cannot connect to docker")
	w.mustFail(request{})
	if w.wantStatus(spec.StatusReady); w.ups() != 1 {
		t.Fatal("redeployed while docker was unreachable")
	}
	w.backend.StatusErr = nil
	stop := func() {
		if err := w.backend.Down(ctx, ref); err != nil {
			t.Fatal(err)
		}
	}
	stop()
	w.mustSync(request{})
	if w.ups() != 1 {
		t.Error("not redeployed")
	}
	w.wantStatus(spec.StatusReady)

	// It stops again: report it instead of rebuilding on every pass.
	stop()
	w.mustFail(request{})
	if p := w.wantStatus(spec.StatusFailed); !strings.Contains(p.Error, "stopped running: no running containers") {
		t.Errorf("error %q", p.Error)
	}
	w.mustSync(request{})
	if w.ups() != 0 {
		t.Error("rebuilt a commit that keeps stopping")
	}
	w.mustSync(w.push(sha1))
	stop()
	w.mustSync(request{}) // a push allows another repair
	w.wantStatus(spec.StatusReady)
	w.restart() // and so does a new process
	stop()
	w.mustSync(request{})
	w.wantStatus(spec.StatusReady)
}

func TestStoppedNamesServices(t *testing.T) {
	st := backend.Status{Services: []backend.ServiceState{{Service: "web", State: "exited"}, {Service: "db", State: "running"},
		{Service: "migrate", State: "exited", Done: true}, {Service: "job", State: "restarting"}}}
	if got, want := stopped(st), `service "web" is exited, service "job" is restarting`; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// previewd is stopped after the init hook ran but before the preview is
// ready: the next start must not seed the same volumes again.
func TestSeedingIsRememberedOnShutdown(t *testing.T) {
	w := newWorld(t, nil)
	stop, cancel := context.WithCancel(ctx)
	w.opts.Backend = stopAfterUp{w.backend, cancel}
	w.restart()
	if err := w.r.sync(stop, ref, w.pushOf(sha1, composeWithInit)); err == nil {
		t.Fatal("no error")
	}
	w.opts.Backend = w.backend
	w.restart()
	w.mustSync(request{})
	w.wantStatus(spec.StatusReady)
	if b, _ := w.backend.Get(ref); b.Ups != 2 || b.Inits != 1 {
		t.Errorf("ups %d, inits %d", b.Ups, b.Inits)
	}
}

type stopAfterUp struct {
	*gated
	stop context.CancelFunc
}

func (b stopAfterUp) Up(ctx context.Context, req backend.UpRequest) (string, error) {
	defer b.stop()
	return b.gated.Up(ctx, req)
}

// The client does not push again: the sources must survive the restart.
func TestInterruptedDeployResumes(t *testing.T) {
	w := newWorld(t, nil)
	stop, cancel := context.WithCancel(ctx)
	w.backend.gate = make(chan struct{})
	req := w.push(sha1)
	done := make(chan error)
	go func() { done <- w.r.sync(stop, ref, req) }()
	waitFor(t, func() bool { return w.backend.running() == 1 })
	cancel()
	if err := <-done; err == nil {
		t.Fatal("no error")
	}
	w.wantStatus(spec.StatusDeploying)

	w.backend.gate = nil
	if err := os.MkdirAll(filepath.Join(w.opts.WorkDir, ref.Project(), "junk"), 0o700); err != nil { // crash leftovers
		t.Fatal(err)
	}
	w.restart()
	w.mustSync(request{})
	w.wantStatus(spec.StatusReady)
}

func TestDeployTimeout(t *testing.T) {
	w := newWorld(t, func(o *Options) { o.DeployTimeout = 20 * time.Millisecond })
	w.backend.gate = make(chan struct{})
	if err := w.sync(w.push(sha1)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	w.wantStatus(spec.StatusFailed)
}

func TestDeleteFailureRetries(t *testing.T) {
	w := newWorld(t, nil)
	w.mustSync(w.pushOf(sha1, composeWithInit))
	w.backend.DownErr = errors.New("boom")
	w.mustFail(request{remove: true})
	w.wantStatus(spec.StatusDeleting)
	if len(w.served()) != 0 {
		t.Error("a deleted preview is still served")
	}
	w.mustFail(w.push(sha2)) // would run on the volumes of the deleted one
	w.wantStatus(spec.StatusDeleting)
	w.backend.DownErr = nil
	w.mustSync(request{})
	w.wantGone()

	w.mustSync(w.pushOf(sha2, composeWithInit))
	if b, _ := w.backend.Get(ref); b.Inits != 1 {
		t.Errorf("new volumes were not seeded: inits %d", b.Inits)
	}
}

func TestCancelledPushLeavesNoSources(t *testing.T) {
	w := newWorld(t, nil)
	in := w.push(sha1).push
	if err := w.opts.Sources.Keep(ref, in.sha, in.archive); err != nil { // and no row
		t.Fatal(err)
	}
	w.mustSync(request{remove: true})
	w.wantGone()
}

func TestExpire(t *testing.T) {
	w := newWorld(t, func(o *Options) { o.Expire = 24 * time.Hour })
	w.mustSync(w.push(sha1))
	w.now = w.now.Add(23 * time.Hour)
	w.mustSync(request{})
	w.wantStatus(spec.StatusReady)
	w.now = w.now.Add(2 * time.Hour)
	w.mustSync(w.push(sha2)) // just in time
	w.now = w.now.Add(23 * time.Hour)
	w.mustSync(request{})
	if w.wantStatus(spec.StatusReady); w.ups() != 2 {
		t.Error("an update of an old preview lost its volumes")
	}
	w.mustSync(w.push(sha2)) // the same commit counts, too
	w.now = w.now.Add(23 * time.Hour)
	w.mustSync(request{})
	if w.wantStatus(spec.StatusReady); w.ups() != 2 {
		t.Error("deployed a commit that was running")
	}
	w.now = w.now.Add(2 * time.Hour)
	w.mustSync(request{})
	w.wantGone()
}

func TestLimit(t *testing.T) {
	w := newWorld(t, func(o *Options) { o.MaxPreviews = 1 })
	other := spec.PRRef{Repo: repo, Number: 2}
	syncOther := func(req request) {
		t.Helper()
		if err := w.r.sync(ctx, other, req); err != nil {
			t.Fatal(err)
		}
	}
	syncOther(w.push(sha1))
	w.mustFail(w.push(sha1))
	if p := w.wantStatus(spec.StatusFailed); !strings.Contains(p.Error, "limit of 1 previews") || p.URL != "" {
		t.Errorf("preview %+v", p)
	}
	if _, err := os.Stat(filepath.Join(w.sources, ref.Project())); err == nil {
		t.Error("sources kept beyond the limit")
	}
	syncOther(w.push(sha2)) // an existing preview may still update
	syncOther(request{remove: true})
	w.mustSync(w.push(sha1))
	w.wantStatus(spec.StatusReady)
}

func TestClosedStore(t *testing.T) {
	w := newWorld(t, nil)
	w.store.Close()
	w.mustFail(w.push(sha1))
	w.r.resync(ctx) // logs, does not panic
}
