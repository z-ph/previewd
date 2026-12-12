package reconcile

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/z-ph/previewd/internal/spec"
	"github.com/z-ph/previewd/internal/store"
)

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !cond(); time.Sleep(2 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
	}
}

func TestQueueCoalesces(t *testing.T) {
	var mu sync.Mutex
	var got []request
	started, release := make(chan struct{}, 10), make(chan struct{})
	q := newQueue(func(_ context.Context, _ spec.PRRef, req request) {
		mu.Lock()
		got = append(got, req)
		mu.Unlock()
		started <- struct{}{}
		<-release
	})
	q.add(ref, request{approve: "a"}) // kept until open
	q.open(ctx)
	<-started
	q.add(ref, request{approve: "b"})
	q.add(ref, request{retry: true})
	q.add(ref, request{})
	release <- struct{}{}
	<-started
	release <- struct{}{}
	waitFor(t, func() bool { q.mu.Lock(); defer q.mu.Unlock(); return len(q.jobs) == 0 })
	want := []request{{approve: "a"}, {approve: "b", retry: true}}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("passes %+v, want %+v", got, want)
	}
	q.close()
	q.add(ref, request{})
	if len(started) != 0 {
		t.Fatal("worked after close")
	}
}

func event(pr spec.PullRequest, action, label string, user bool) spec.Event {
	return spec.Event{Action: action, Label: label, SenderIsUser: user, PR: pr}
}

func TestHandleEvent(t *testing.T) {
	plain := labeled(ref, sha1)
	unlabeled := plain
	unlabeled.Labels = nil
	elsewhere := plain
	elsewhere.Ref.Repo = spec.Repo{Owner: "acme", Name: "other"}
	upper := plain
	upper.Ref.Repo = spec.Repo{Owner: "ACME", Name: "App"}
	upper.HeadRepo = upper.Ref.Repo

	for name, tt := range map[string]struct {
		ev     spec.Event
		queued bool
		want   request
	}{
		"push":                  {event(plain, "synchronize", "", true), true, request{}},
		"labeled":               {event(plain, "labeled", "Preview", true), true, request{retry: true}},
		"other label":           {event(plain, "labeled", "bug", true), true, request{}},
		"label removed":         {event(unlabeled, "unlabeled", "preview", true), true, request{}},
		"not a preview":         {event(unlabeled, "synchronize", "", true), false, request{}},
		"not served":            {event(elsewhere, "labeled", "preview", true), false, request{}},
		"different case":        {event(upper, "synchronize", "", true), true, request{}},
		"fork approved":         {event(forked(sha2), "labeled", "preview", true), true, request{approve: sha2, retry: true}},
		"fork labeled by a bot": {event(forked(sha2), "labeled", "preview", false), true, request{retry: true}},
		"fork push":             {event(forked(sha2), "synchronize", "", true), true, request{}},
		"fork, other label":     {event(forked(sha2), "labeled", "bug", true), true, request{}},
	} {
		w := newWorld(t, func(o *Options) { o.AllowForks = true })
		w.r.HandleEvent(tt.ev)
		j := w.r.queue.jobs[ref]
		if (j != nil) != tt.queued || len(w.r.queue.jobs) > 1 {
			t.Errorf("%s: queued = %v, want %v", name, j != nil, tt.queued)
		} else if j != nil && j.req != tt.want {
			t.Errorf("%s: request %+v, want %+v", name, j.req, tt.want)
		}
	}
}

func TestLabelApprovesNothingWhileForksAreDisabled(t *testing.T) {
	w := newWorld(t, nil)
	w.r.HandleEvent(event(forked(sha1), "labeled", "preview", true))
	if req := w.r.queue.jobs[ref].req; req.approve != "" {
		t.Fatalf("request %+v", req)
	}
}

// Run finds labeled pull requests without any webhook, deploys at most
// MaxDeploys at a time, and removes what is no longer wanted.
func TestRun(t *testing.T) {
	w := newWorld(t, func(o *Options) { o.Interval = 10 * time.Millisecond; o.MaxDeploys = 2 })
	w.gh.gate = make(chan struct{})
	for n := 1; n <= 4; n++ {
		w.gh.set(labeled(spec.PRRef{Repo: repo, Number: n}, sha1))
	}
	stop, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); w.r.Run(stop) }()

	waitFor(t, func() bool { w.gh.mu.Lock(); defer w.gh.mu.Unlock(); return w.gh.active == 2 })
	time.Sleep(50 * time.Millisecond)
	close(w.gh.gate)
	waitFor(t, func() bool { return len(w.proxy.Routes()) == 4 })
	w.gh.mu.Lock()
	if w.gh.maxSeen != 2 {
		t.Errorf("%d deployments at once, want 2", w.gh.maxSeen)
	}
	w.gh.mu.Unlock()

	w.gh.set(spec.PullRequest{Ref: ref})
	waitFor(t, func() bool { _, err := w.store.Get(ctx, ref); return errors.Is(err, store.ErrNotFound) })
	cancel()
	<-done
	if n := len(w.proxy.Routes()); n != 3 {
		t.Errorf("%d routes left, want 3", n)
	}
}

// Claiming is serialised: concurrent workers cannot overshoot the limit.
func TestLimitIsNotOvershot(t *testing.T) {
	w := newWorld(t, func(o *Options) { o.MaxPreviews = 3; o.MaxDeploys = 8 })
	var wg sync.WaitGroup
	for n := 1; n <= 8; n++ {
		ref := spec.PRRef{Repo: repo, Number: n}
		w.gh.set(labeled(ref, sha1))
		wg.Go(func() {
			if err := w.r.sync(ctx, ref, request{}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n := len(w.proxy.Routes()); n != 3 {
		t.Errorf("%d previews, want 3", n)
	}
}

// An unreachable listing must not delete the previews of that repository.
func TestResyncListFailure(t *testing.T) {
	w := newWorld(t, nil)
	w.gh.set(labeled(ref, sha1))
	w.mustSync(request{})
	w.gh.listErr = errors.New("502")
	w.r.resync(ctx)
	if len(w.r.queue.jobs) != 0 {
		t.Error("queued a preview of an unreachable repository")
	}
}
