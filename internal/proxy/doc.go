// Package proxy defines the Proxy extension point that routes a preview host
// to its upstream. Each implementation lives in its own subpackage.
//
// Adapter layer: proxy and its subpackages may import spec and proxy only.
package proxy
