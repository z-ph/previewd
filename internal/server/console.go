package server

import (
	"embed"
	"io/fs"
	"net/http"
	"regexp"
)

// The console is a static page. It asks for the token, keeps it in the
// browser's storage and sends it with every call of the API.
//
// It must not use cookies instead. Previews run untrusted code on sibling
// hosts, which browsers count as the same site: they could send requests that
// carry the cookie, or set one for all hosts of the domain.
//
//go:embed console
var consoleFiles embed.FS

// consolePolicy allows nothing but the console's own files and the API.
const consolePolicy = "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self'; " +
	"base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

var previewHost = regexp.MustCompile(`(?i)^pr-\d+-`)

// console serves the page at / and its files below /console/. Hosts of
// previews that do not exist, and unknown files, go to nothing.
func console(mux *http.ServeMux, nothing http.HandlerFunc) {
	serve := func(name string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if previewHost.MatchString(r.Host) {
				nothing(w, r)
				return
			}
			h := w.Header()
			h.Set("Content-Security-Policy", consolePolicy)
			h.Set("X-Content-Type-Options", "nosniff")
			h.Set("Referrer-Policy", "no-referrer")
			h.Set("Cache-Control", "no-cache") // it changes with previewd
			http.ServeFileFS(w, r, consoleFiles, "console/"+name)
		}
	}
	// ServeFileFS would redirect from index.html to the directory.
	mux.HandleFunc("GET /{$}", serve("page.html"))
	files, err := fs.ReadDir(consoleFiles, "console")
	if err != nil {
		panic(err) // embedded
	}
	for _, f := range files {
		mux.HandleFunc("GET /console/"+f.Name(), serve(f.Name()))
	}
}
