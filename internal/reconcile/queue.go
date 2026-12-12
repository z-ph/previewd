package reconcile

import (
	"context"
	"slices"
	"sync"

	"github.com/z-ph/previewd/internal/spec"
)

// request is what a webhook adds to a pass over one pull request.
type request struct {
	revoke    bool       // forget the approval given before; approvals are newer
	approvals []approval // oldest first, at most one of each account
	retry     bool       // deploy again even if this commit already failed
}

// approval is a comment that asks to run a fork's commit. Anybody can write
// one, so sync checks by's access before it counts.
type approval struct {
	by  string
	sha string
}

// merge combines a with the newer b.
func (a request) merge(b request) request {
	if b.revoke {
		a.approvals = nil
	}
	return request{
		revoke:    a.revoke || b.revoke,
		approvals: mergeApprovals(a.approvals, b.approvals),
		retry:     a.retry || b.retry,
	}
}

// mergeApprovals appends newer to older, where an account's newer approval
// replaces its older one. Accounts do not replace each other's: a comment
// without effect must not cancel a maintainer's.
func mergeApprovals(older, newer []approval) []approval {
	var out []approval
	for _, a := range older {
		if !slices.ContainsFunc(newer, func(b approval) bool { return b.by == a.by }) {
			out = append(out, a)
		}
	}
	return append(out, newer...)
}

// queue runs at most one worker per pull request. Requests that arrive while
// a worker runs are coalesced into one more pass.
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

// close drops queued work and waits for running workers. Cancel the context
// given to open first to make them stop early.
func (q *queue) close() {
	q.mu.Lock()
	q.closed = true
	q.mu.Unlock()
	q.wg.Wait()
}

func (q *queue) add(ref spec.PRRef, req request) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return
	}
	j := q.jobs[ref]
	if j == nil {
		j = &job{}
		q.jobs[ref] = j
	}
	j.req = j.req.merge(req)
	j.pending = true
	if q.ctx != nil && !j.running {
		q.start(ref, j)
	}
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
	if !j.pending || q.closed {
		delete(q.jobs, ref)
		return request{}, false
	}
	req := j.req
	j.req, j.pending = request{}, false
	return req, true
}
