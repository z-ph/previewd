// Package proxy defines the Proxy extension point that routes a preview host
// to its upstream. Each implementation lives in its own subpackage.
//
// Adapter layer: proxy and its subpackages may import spec and proxy only.
package proxy

import "context"

// Proxy routes preview hosts to upstreams. Implementations must be safe for
// concurrent use.
type Proxy interface {
	// AddRoute routes host to upstream ("host:port"), replacing any existing
	// route for host.
	AddRoute(ctx context.Context, host, upstream string) error
	// RemoveRoute removes the route for host. Removing a missing route is not
	// an error.
	RemoveRoute(ctx context.Context, host string) error
}
