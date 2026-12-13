# Development rules

Read this before changing code. It applies to humans and AI agents alike.

## Dependency direction

```
spec  <-  store / source / backend/*  <-  reconcile  <-  server  <-  cmd
```

- `internal/spec` is the bottom layer: core types (Preview, PRRef, Endpoint) and
  `.preview/compose.yml` parsing. It imports the standard library and the YAML
  parser only (strict allowlist).
- Adapters (`store`, `source`, `backend/...`) import `spec` only. A backend
  implementation may also import `internal/backend` (its interface). Adapters never import each other, `cmd`, or
  the `fake` implementations.
- `reconcile` orchestrates adapters through their interfaces. It never imports
  `server` or `cmd`.
- `server` is HTTP only. `cmd/previewd` is the only place that wires concrete
  implementations together.
- `internal/server/console` is the web console: plain HTML, CSS and JavaScript
  modules, embedded as they are. No framework and no build step.
- `action/` is the client. It shares nothing with the server but the API in
  `internal/server/api.go`. Everything about GitHub (labels, forks, approvals, the
  comment) belongs there: the server must work for any client that has the token.
- These rules are enforced by depguard in `.golangci.yml`. If a rule blocks you, the
  design is wrong, not the rule: move the type down or add an interface.

## Configuration

Only `cmd/previewd` reads flags, environment variables and config files. Library
packages take explicit parameters or option structs. `flag` and `os.Getenv` are
banned under `internal/` by the linter.

## Extension points

An extension point is an interface in its own package (`internal/backend`) with
one subpackage per implementation, plus a `fake` implementation for tests. New
backends (k8s, ...) follow the same shape.

Reverse proxies are not an extension point. previewd is one HTTP server behind
whatever the user runs: do not add drivers for proxies, certificates or DNS.

## Dependencies

Few and stable. Current choices:

- SQLite: `modernc.org/sqlite` (pure Go). The binary must build with
  `CGO_ENABLED=0`.
- YAML: `go.yaml.in/yaml/v3` (the YAML org's successor to the archived
  `gopkg.in/yaml.v3`), for reading `.preview/compose.yml`.
- Compose: shell out to the `docker compose` CLI; do not import compose-go unless
  parsing truly needs it.
- The action: what Node.js brings. It runs from the repository as it is, without a
  build step.

Ask before adding anything else.

## Tests

- Every package has unit tests. `reconcile` is covered branch by branch with the
  fakes.
- Tests that need real Docker are integration tests behind the
  `integration` build tag and are not run by default CI (CI only vets them).
  Run them with `test/integration/run.sh` (honours `DOCKER_HOST`); it
  creates and removes everything it needs, all named after a run id.
- `test/deploy.sh` installs previewd for real and checks what it exposes. CI
  runs it; locally it needs free ports and no installed previewd.
- Before pushing: `go vet ./...`, `golangci-lint run`, `go test ./...`,
  `CGO_ENABLED=0 go build ./cmd/previewd`,
  `node --test 'action/test/*.mjs'`.

## Workflow

- One feature per branch and pull request; keep `main` green.
- Commit messages: imperative, short subject, body explains why.
- Release: push a tag such as `v1.2.3` on `main`. `release.yml` publishes the image
  and moves the tag `v1`. Servers and repositories follow `v1`, so a change that
  breaks an existing `.env`, workflow or `.preview/compose.yml` needs `v2`.
- `deploy/docker-compose.yml` and `deploy/.env.example` are all that users download.
  They must not need other files of the repository.

## Trust boundary

The repository being previewed is untrusted. Anything it controls
(`.preview/compose.yml`, Dockerfiles, build context) must not reach the host
or previewd's secrets:

- `spec.LoadConfig` reads files through `os.OpenRoot` and rejects paths that
  leave the checkout (`include`, `extends.file`, absolute or `..` env_file /
  build paths, variables in paths).
- `backend/compose` runs `docker compose config` with an explicit, minimal
  environment (`compose.FilterEnv`) and an empty `--env-file`, validates the
  normalised model against an allowlist (`policy.go`), and runs `up` on the
  validated, generated file. Extend the allowlist deliberately, with a test.
- Only the exposed service joins the network it shares with previewd. Docker
  answers previewd's DNS queries with names from there, so nothing in the file
  may claim a name on it (no `hostname`, `container_name` or extra networks),
  and containers lose `NET_RAW`, with which they could claim addresses.
- Requests to previews have no time limit but a limit per preview
  (`server.maxRequests`), so that one cannot use up previewd's connections.
- `source` extracts archives through `os.Root` with entry and size limits. Only
  directories, regular files and symlinks that stay inside the checkout are
  accepted.
- The HTTP port is open to the internet and to previews. Everything under `/api/`
  needs the token. It gives access to the previews of all repositories.
- The action runs with the token and with write access to the pull request, also
  for pull requests from forks (`pull_request_target`). It must never run or check out code of the pull request.
- Code from a fork is pushed only with `allow-forks`, and only a commit that
  somebody with write access named in an approving comment. The comment must be
  the command alone (the action's own comments quote it) with the complete commit
  id (short ones can be forged). The label approves nothing, and an approval is
  used once: a run that started before it was withdrawn must not repeat it.
- `deploy/`: the `guard` service keeps containers away from cloud metadata
  addresses.
- Build output goes through `redact` before it leaves the server, and through
  `codeBlock` before it is shown on a pull request. Errors about the host
  (`stepError.internal`) stay in the log.
- Links to GitHub's archives can be pre-signed: never put an address in an error
  or a log.
