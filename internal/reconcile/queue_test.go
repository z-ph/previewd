package reconcile

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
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

func TestQueueKeepsTheNewest(t *testing.T) {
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
	a, b, del := request{push: &push{sha: "a"}}, request{push: &push{sha: "b"}}, request{remove: true}
	add := func(req, replaces request) {
		t.Helper()
		if replaced, ok := q.add(ref, req); !ok || replaced != replaces {
			t.Errorf("add %+v: replaced %+v, %v; want %+v", req, replaced, ok, replaces)
		}
	}
	newest := func(want request) {
		t.Helper()
		if got := q.newest(ref); got != want {
			t.Errorf("newest %+v, want %+v", got, want)
		}
	}
	newest(request{})
	add(a, request{}) // kept until open
	newest(a)
	q.open(ctx)
	<-started
	newest(a) // being worked on
	add(request{}, request{})
	newest(a)
	add(del, request{})
	newest(del)
	add(b, del)
	add(request{}, request{})                   // a pass does not replace a request
	newest(request{push: b.push, remove: true}) // deletes first
	release <- struct{}{}
	<-started
	release <- struct{}{}
	waitFor(t, func() bool { q.mu.Lock(); defer q.mu.Unlock(); return len(q.jobs) == 0 })
	newest(request{})
	if want := []request{a, {push: b.push, remove: true}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("passes %+v, want %+v", got, want)
	}

	add(a, request{})
	<-started
	add(b, request{})
	closed := make(chan []request)
	go func() { closed <- q.close() }()
	waitFor(t, func() bool { q.mu.Lock(); defer q.mu.Unlock(); return q.closed })
	release <- struct{}{}
	if dropped := <-closed; !reflect.DeepEqual(dropped, []request{b}) {
		t.Errorf("dropped %+v, want %+v", dropped, b)
	}
	if _, ok := q.add(ref, a); ok || len(started) != 0 {
		t.Error("worked after close")
	}
}

func (w *world) pushTo(ref spec.PRRef, sha string) {
	w.t.Helper()
	if err := w.r.Push(ref, sha, bytes.NewReader(archive(w.t, composeFile))); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) wantState(want spec.Status, sha string) {
	w.t.Helper()
	p, err := w.r.State(ctx, ref)
	if err != nil || p.Status != want || p.HeadSHA != sha {
		w.t.Errorf("state %s of %q, %v; want %s of %q", p.Status, p.HeadSHA, err, want, sha)
	}
}

func TestRun(t *testing.T) {
	w := newWorld(t, func(o *Options) { o.Interval = 10 * time.Millisecond; o.MaxDeploys = 2 })
	if _, err := w.r.State(ctx, ref); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("state without a preview: %v", err)
	}
	gate := make(chan struct{})
	w.backend.gate = gate
	for n := 1; n <= 4; n++ {
		w.pushTo(spec.PRRef{Repo: repo, Number: n}, sha1)
	}
	w.wantState(spec.StatusDeploying, sha1) // before anybody works on it
	stop, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); w.r.Run(stop) }()

	waitFor(t, func() bool { return w.backend.running() == 2 })
	time.Sleep(50 * time.Millisecond)
	w.pushTo(ref, sha2)
	w.wantState(spec.StatusDeploying, sha2) // not the one that is being deployed
	close(gate)
	waitFor(t, func() bool { return len(w.served()) == 4 })
	waitFor(t, func() bool { p, err := w.r.State(ctx, ref); return err == nil && p.Status == spec.StatusReady })
	w.wantState(spec.StatusReady, sha2)
	w.backend.mu.Lock()
	if w.backend.maxSeen != 2 {
		t.Errorf("%d deployments at once, want 2", w.backend.maxSeen)
	}
	w.backend.mu.Unlock()

	if err := w.r.Delete(ref); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { _, err := w.r.State(ctx, ref); return errors.Is(err, store.ErrNotFound) })
	cancel()
	<-done
	if n := len(w.served()); n != 3 {
		t.Errorf("%d previews left, want 3", n)
	}
	if err := w.r.Push(ref, sha1, bytes.NewReader(nil)); !errors.Is(err, ErrStopping) {
		t.Errorf("push after Run: %v", err)
	}
	if left, _ := os.ReadDir(filepath.Join(w.sources, ".incoming")); len(left) != 0 {
		t.Errorf("uploads left: %v", left)
	}
}

func TestDeleteStopsADeployment(t *testing.T) {
	w := newWorld(t, nil)
	w.backend.gate = make(chan struct{}) // stays closed
	stop, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); w.r.Run(stop) }()
	gone := func() bool { _, err := w.r.State(ctx, ref); return errors.Is(err, store.ErrNotFound) }

	w.pushTo(ref, sha1)
	waitFor(t, func() bool { return w.backend.running() == 1 })
	if err := w.r.Delete(ref); err != nil {
		t.Fatal(err)
	}
	w.pushTo(ref, sha2) // deletes first, then deploys
	waitFor(t, func() bool {
		p, err := w.store.Get(ctx, ref)
		return err == nil && p.HeadSHA == sha2 && w.backend.running() == 1
	})
	if err := w.r.Delete(ref); err != nil {
		t.Fatal(err)
	}
	waitFor(t, gone)
	cancel()
	<-done
	w.wantGone()
}

// A client must not take a preview for deleted while a push is being worked
// on that has not written its row yet.
func TestStateOfADeletionBehindAPush(t *testing.T) {
	w := newWorld(t, nil)
	started, release := make(chan struct{}), make(chan struct{})
	w.r.queue = newQueue(func(context.Context, spec.PRRef, request) { started <- struct{}{}; <-release })
	w.r.queue.open(ctx)
	w.pushTo(ref, sha1)
	<-started
	if err := w.r.Delete(ref); err != nil {
		t.Fatal(err)
	}
	w.wantState(spec.StatusDeleting, "")
	release <- struct{}{}
	<-started
	release <- struct{}{}
	w.r.queue.close()
}

// Claiming is serialised: concurrent workers cannot overshoot the limit.
func TestLimitIsNotOvershot(t *testing.T) {
	w := newWorld(t, func(o *Options) { o.MaxPreviews = 3; o.MaxDeploys = 8 })
	var wg sync.WaitGroup
	for n := 1; n <= 8; n++ {
		req := w.push(sha1)
		wg.Go(func() { _ = w.r.sync(ctx, spec.PRRef{Repo: repo, Number: n}, req) })
	}
	wg.Wait()
	if n := len(w.served()); n != 3 {
		t.Errorf("%d previews, want 3", n)
	}
}
