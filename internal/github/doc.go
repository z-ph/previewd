// Package github verifies and parses webhooks into spec.Event, maintains the
// single preview comment on a pull request, downloads source tarballs and
// lists open labeled pull requests for reconciliation.
//
// Adapter layer: may import spec only.
package github
