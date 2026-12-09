// Package backend defines the Backend extension point that runs a preview.
// Each implementation lives in its own subpackage (compose, fake, ...).
//
// Adapter layer: backend and its subpackages may import spec and backend only.
package backend
