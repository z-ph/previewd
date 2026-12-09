// Package reconcile drives previews from desired state (open pull requests
// carrying the preview label) to actual state (store + backend + proxy).
//
// Orchestration layer: may import spec and the adapter packages, never server
// or cmd.
package reconcile
