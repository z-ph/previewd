// Package fake is an in-memory proxy.Proxy for tests.
package fake

import (
	"context"
	"sync"

	"github.com/z-ph/previewd/internal/proxy"
)

// Proxy is a fake proxy.Proxy. Set AddErr/RemoveErr to make calls fail. The
// zero value is ready to use.
type Proxy struct {
	mu     sync.Mutex
	routes map[string]string

	AddErr, RemoveErr error
}

var _ proxy.Proxy = (*Proxy)(nil)

// AddRoute implements proxy.Proxy.
func (p *Proxy) AddRoute(_ context.Context, host, upstream string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.AddErr != nil {
		return p.AddErr
	}
	if p.routes == nil {
		p.routes = map[string]string{}
	}
	p.routes[host] = upstream
	return nil
}

// RemoveRoute implements proxy.Proxy.
func (p *Proxy) RemoveRoute(_ context.Context, host string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.RemoveErr != nil {
		return p.RemoveErr
	}
	delete(p.routes, host)
	return nil
}

// Routes returns a copy of the current routes (host -> upstream).
func (p *Proxy) Routes() map[string]string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make(map[string]string, len(p.routes))
	for h, u := range p.routes {
		out[h] = u
	}
	return out
}
