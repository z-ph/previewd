# Development rules

Read this before changing code. It applies to humans and AI agents alike.

## Dependency direction

```
spec  <-  store / github / backend/* / proxy/*  <-  reconcile  <-  server  <-  cmd
```

- `internal/spec` is the bottom layer: core types (Preview, Event, Endpoint) and
  `.preview/compose.yml` parsing. It imports the standard library and the YAML
  parser only (strict allowlist).
- Adapters (`store`, `github`, `backend/...`, `proxy/...`) import `spec` only. A
  backend implementation may also import `internal/backend` (its interface), a proxy
  implementation `internal/proxy`. Adapters never import each other, `cmd`, or
  the `fake` implementations.
- `reconcile` orchestrates adapters through their interfaces. It never imports
  `server` or `cmd`.
- `server` is HTTP only. `cmd/previewd` is the only place that wires concrete
  implementations together.
- These rules are enforced by depguard in `.golangci.yml`. If a rule blocks you, the
  design is wrong, not the rule: move the type down or add an interface.

## Configuration

Only `cmd/previewd` reads flags, environment variables and config files. Library
packages take explicit parameters or option structs. `flag` and `os.Getenv` are
banned under `internal/` by the linter.

## Extension points

An extension point is an interface in its own package (`internal/backend`,
`internal/proxy`) with one subpackage per implementation, plus a `fake`
implementation for tests. New backends (k8s, ...) or proxies follow the same shape.

## Dependencies

Few and stable. Current choices:

- SQLite: `modernc.org/sqlite` (pure Go). The binary must build with
  `CGO_ENABLED=0`.
- GitHub: `github.com/google/go-github`.
- YAML: `go.yaml.in/yaml/v3` (the YAML org's successor to the archived
  `gopkg.in/yaml.v3`), for reading `.preview/compose.yml`.
- Compose: shell out to the `docker compose` CLI; do not import compose-go unless
  parsing truly needs it.
- Caddy: Admin API over HTTP; do not embed Caddy.

Ask before adding anything else.

## Tests

- Every package has unit tests. `reconcile` is covered branch by branch with the
  fakes.
- Tests that need real Docker or Caddy are integration tests behind the
  `integration` build tag and are not run by default CI.
- Before pushing: `go vet ./...`, `golangci-lint run`, `go test ./...`,
  `CGO_ENABLED=0 go build ./cmd/previewd`.

## Workflow

- One feature per branch and pull request; keep `main` green.
- Commit messages: imperative, short subject, body explains why.
