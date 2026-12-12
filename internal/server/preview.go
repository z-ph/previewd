package server

import (
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"sync"
	"time"

	"github.com/z-ph/previewd/internal/spec"
	"github.com/z-ph/previewd/internal/store"
)

// maxRequests is how many requests one preview may have in progress. Their
// duration has no limit, so a preview that hangs, or that requests itself
// through previewd, would use up the connections of all others.
const maxRequests = 256

// limiter counts the requests in progress of each preview.
type limiter struct {
	mu     sync.Mutex
	active map[string]int
}

func (l *limiter) acquire(host string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.active[host] >= maxRequests {
		return false
	}
	l.active[host]++
	return true
}

func (l *limiter) release(host string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.active[host]--; l.active[host] == 0 {
		delete(l.active, host)
	}
}

// previews forwards requests for the host of a preview to its container and
// hands all others to next.
func previews(st Store, next http.Handler, log *slog.Logger) http.Handler {
	transport := &http.Transport{
		// Proxy stays unset: HTTP_PROXY is for GitHub, not for containers.
		DialContext:         (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
		MaxIdleConnsPerHost: 16,
		IdleConnTimeout:     30 * time.Second,
		DisableCompression:  true, // pass on what the application sends
	}
	limit := &limiter{active: map[string]int{}}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, err := st.ByHost(r.Context(), hostname(r.Host))
		switch {
		case errors.Is(err, store.ErrNotFound):
			next.ServeHTTP(w, r)
			return
		case err != nil:
			log.Error("look up preview", "host", r.Host, "err", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		case p.Upstream == "":
			http.Error(w, "This preview is not running. Its pull request shows the details.", http.StatusServiceUnavailable)
			return
		}
		if !limit.acquire(p.Host) {
			http.Error(w, "This preview has too many requests in progress.", http.StatusServiceUnavailable)
			return
		}
		defer limit.release(p.Host)
		// The deadlines of the server are for webhooks. Previews may stream.
		rc := http.NewResponseController(w)
		_ = rc.SetReadDeadline(time.Time{})
		_ = rc.SetWriteDeadline(time.Time{})
		(&httputil.ReverseProxy{
			Transport: transport,
			Rewrite:   func(pr *httputil.ProxyRequest) { rewrite(pr, p) },
			ErrorLog:  slog.NewLogLogger(log.Handler(), slog.LevelWarn),
			ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
				if r.Context().Err() == nil {
					log.Warn("preview does not answer", "pr", p.Ref.String(), "err", err)
				}
				http.Error(w, "This preview does not answer.", http.StatusBadGateway)
			},
		}).ServeHTTP(w, r)
	})
}

// rewrite addresses the request to p. The proxy in front of previewd knows
// the client and ends TLS, so its X-Forwarded headers are passed on.
func rewrite(pr *httputil.ProxyRequest, p spec.Preview) {
	pr.SetURL(&url.URL{Scheme: "http", Host: p.Upstream})
	pr.Out.Host = pr.In.Host
	pr.Out.URL.RawQuery = pr.In.URL.RawQuery // ReverseProxy drops what it cannot parse
	pr.Out.Header["X-Forwarded-For"] = pr.In.Header["X-Forwarded-For"]
	pr.SetXForwarded()
	proto := pr.In.Header.Get("X-Forwarded-Proto")
	if proto == "" {
		proto = "https" // previews are published under https addresses
	}
	pr.Out.Header.Set("X-Forwarded-Proto", proto)
}

// hostname strips the port from a Host header.
func hostname(host string) string {
	if h, _, err := net.SplitHostPort(host); err == nil {
		return h
	}
	return host
}
