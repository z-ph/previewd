// Package caddy implements proxy.Proxy through Caddy's Admin API.
//
// Every route previewd adds carries the Caddy config ID "previewd-<host>",
// so it can be replaced and removed by ID without touching the rest of the
// configuration. The base configuration (server, TLS on-demand permission
// pointing at previewd's ask endpoint) comes from the deployment; see
// deploy/. Reach the Admin API over a unix socket so that no container on a
// shared network can reconfigure Caddy.
package caddy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/z-ph/previewd/internal/proxy"
	"github.com/z-ph/previewd/internal/spec"
)

// Options configures a Proxy.
type Options struct {
	// Admin is the Admin API address: "unix:///path/to/admin.sock" or an
	// http(s) URL such as "http://127.0.0.1:2019". Required.
	Admin string
	// Server is the name of the HTTP server under apps.http.servers that
	// previewd adds routes to. Default "previewd".
	Server string
	// Timeout bounds each Admin API request. Default 10s.
	Timeout time.Duration
}

// Proxy configures Caddy routes.
type Proxy struct {
	base   string // URL prefix of the Admin API
	server string
	client *http.Client
}

var _ proxy.Proxy = (*Proxy)(nil)

// New returns a Proxy.
func New(o Options) (*Proxy, error) {
	if o.Server == "" {
		o.Server = "previewd"
	}
	if o.Timeout <= 0 {
		o.Timeout = 10 * time.Second
	}
	p := &Proxy{server: o.Server, client: &http.Client{Timeout: o.Timeout}}
	switch {
	case strings.HasPrefix(o.Admin, "unix://"):
		sock := strings.TrimPrefix(o.Admin, "unix://")
		if sock == "" {
			return nil, errors.New("caddy: empty unix socket path")
		}
		var d net.Dialer
		p.client.Transport = &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return d.DialContext(ctx, "unix", sock)
			},
		}
		p.base = "http://caddy-admin"
	case strings.HasPrefix(o.Admin, "http://"), strings.HasPrefix(o.Admin, "https://"):
		p.base = strings.TrimRight(o.Admin, "/")
	default:
		return nil, fmt.Errorf("caddy: admin address %q must start with unix://, http:// or https://", o.Admin)
	}
	return p, nil
}

type route struct {
	ID       string         `json:"@id"`
	Match    []matcher      `json:"match"`
	Handle   []reverseProxy `json:"handle"`
	Terminal bool           `json:"terminal"`
}

type matcher struct {
	Host []string `json:"host"`
}

type reverseProxy struct {
	Handler   string     `json:"handler"`
	Upstreams []upstream `json:"upstreams"`
}

type upstream struct {
	Dial string `json:"dial"`
}

func routeID(host string) string { return "previewd-" + host }

// AddRoute implements proxy.Proxy.
func (p *Proxy) AddRoute(ctx context.Context, host, up string) error {
	host = spec.NormalizeHost(host)
	if host == "" {
		return errors.New("caddy: empty host")
	}
	if _, _, err := net.SplitHostPort(up); err != nil {
		return fmt.Errorf("caddy: upstream %q: %w", up, err)
	}
	body, err := json.Marshal(route{
		ID:       routeID(host),
		Match:    []matcher{{Host: []string{host}}},
		Handle:   []reverseProxy{{Handler: "reverse_proxy", Upstreams: []upstream{{Dial: up}}}},
		Terminal: true,
	})
	if err != nil {
		return err
	}
	// Replace the route if it exists, else append it to the server.
	status, msg, err := p.do(ctx, http.MethodPatch, "/id/"+url.PathEscape(routeID(host)), body)
	if err != nil {
		return err
	}
	switch status {
	case http.StatusOK:
		return nil
	case http.StatusNotFound:
	default:
		return fmt.Errorf("caddy: replace route %s: %d %s", host, status, msg)
	}
	status, msg, err = p.do(ctx, http.MethodPost, p.routesPath(), body)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("caddy: add route %s: %d %s", host, status, msg)
	}
	return nil
}

// RemoveRoute implements proxy.Proxy.
func (p *Proxy) RemoveRoute(ctx context.Context, host string) error {
	host = spec.NormalizeHost(host)
	status, msg, err := p.do(ctx, http.MethodDelete, "/id/"+url.PathEscape(routeID(host)), nil)
	if err != nil {
		return err
	}
	if status != http.StatusOK && status != http.StatusNotFound {
		return fmt.Errorf("caddy: remove route %s: %d %s", host, status, msg)
	}
	return nil
}

// Check verifies that the Admin API is reachable and the server exists.
func (p *Proxy) Check(ctx context.Context) error {
	status, msg, err := p.do(ctx, http.MethodGet, p.routesPath(), nil)
	if err != nil {
		return err
	}
	if status != http.StatusOK || strings.TrimSpace(msg) == "null" {
		return fmt.Errorf("caddy: server %q has no routes list in the running config (%d %s)", p.server, status, msg)
	}
	return nil
}

func (p *Proxy) routesPath() string {
	return "/config/apps/http/servers/" + url.PathEscape(p.server) + "/routes"
}

// do sends one Admin API request and returns the status and (truncated) body.
func (p *Proxy) do(ctx context.Context, method, path string, body []byte) (int, string, error) {
	var r io.Reader
	if body != nil {
		r = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, p.base+path, r)
	if err != nil {
		return 0, "", err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return 0, "", fmt.Errorf("caddy: %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	return resp.StatusCode, strings.TrimSpace(string(msg)), nil
}
