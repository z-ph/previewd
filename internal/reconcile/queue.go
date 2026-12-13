package reconcile

import (
	"context"
	"sync"
	"time"

	"github.com/z-ph/previewd/internal/source"
	"github.com/z-ph/previewd/internal/spec"
)

// request is what a client asks for. The zero value asks for nothing but a
// look at the preview.
type request struct {
	push   *push
	remove bool
}

type push struct {
	sha     string
	archive source.Archive
	at      time.Time
}

func (a request) empty() bool { return a.push == nil && !a.remove }

// queue runs at most one worker per pull request. Requests that arrive while
// a worker runs are coalesced into one more pass, for the newest of them.
type queue struct {
	work func(ctx context.Context, ref spec.PRRef, req request)

	mu     sync.Mutex
	ctx    context.Context // nil until open
	closed bool
	jobs   map[spec.PRRef]*job
	wg     sync.WaitGroup
}

type job struct {
	running bool
	active  request // what the worker is doing
	pending bool
	req     request
}

func newQueue(work func(context.Context, spec.PRRef, request)) *queue {
	return &queue{work: work, jobs: map[spec.PRRef]*job{}}
}

// open starts working on everything queued so far.
func (q *queue) open(ctx context.Context) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.ctx = ctx
	for ref, j := range q.jobs {
		q.start(ref, j)
	}
}

// close waits for running workers and returns the requests that nobody will
// work on. Cancel the context given to open first to make workers stop early.
func (q *queue) close() []request {
	q.mu.Lock()
	q.closed = true
	var dropped []request
	for _, j := range q.jobs {
		dropped = append(dropped, j.req)
		j.req, j.pending = request{}, false
	}
	q.mu.Unlock()
	q.wg.Wait()
	return dropped
}

// add queues req and returns the request it replaces. It returns false after
// close, when req is not queued.
func (q *queue) add(ref spec.PRRef, req request) (replaced request, ok bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return request{}, false
	}
	j := q.jobs[ref]
	if j == nil {
		j = &job{}
		q.jobs[ref] = j
	}
	if !req.empty() {
		replaced, j.req = j.req, req
	}
	j.pending = true
	if q.ctx != nil && !j.running {
		q.start(ref, j)
	}
	return replaced, true
}

// newest returns the newest request for ref that is not done.
func (q *queue) newest(ref spec.PRRef) request {
	q.mu.Lock()
	defer q.mu.Unlock()
	j := q.jobs[ref]
	switch {
	case j == nil:
		return request{}
	case !j.req.empty():
		return j.req
	}
	return j.active
}

// start runs a worker for j until nothing is pending; q.mu is held.
func (q *queue) start(ref spec.PRRef, j *job) {
	ctx := q.ctx
	j.running = true
	q.wg.Add(1)
	go func() {
		defer q.wg.Done()
		for {
			req, ok := q.take(ref, j)
			if !ok {
				return
			}
			q.work(ctx, ref, req)
		}
	}()
}

// take returns the pending request of j, or retires j.
func (q *queue) take(ref spec.PRRef, j *job) (request, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !j.pending {
		delete(q.jobs, ref)
		return request{}, false
	}
	j.active, j.req, j.pending = j.req, request{}, false
	return j.active, true
}
