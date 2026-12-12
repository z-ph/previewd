# previewd

Pull-request preview environments on a single Docker host.

Label a pull request `preview` and previewd builds it with Docker Compose from the
`.preview/compose.yml` in that branch, puts it behind Caddy with an automatic
certificate at `https://pr-<n>-<repo>-<hash>.<your-domain>` (`<hash>` is a short
hash of `owner/repo`, so same-named repositories of different owners do not
clash), and posts the address as a
comment on the pull request. Pushing new commits updates the preview; removing the
label, closing or merging the pull request deletes it.

> Status: MVP. It works end to end; expect changes before 1.0.

## Quick start

On a Linux machine with Docker, with `*.preview.example.com` pointing to it:

```sh
git clone https://github.com/z-ph/previewd
cd previewd
./deploy/install.sh
```

Then add the webhook the installer prints, and a `.preview/compose.yml` to your
repository:

```yaml
services:
  web:
    build: ..
x-preview:
  expose:
    service: web
    port: 3000
```

Label a pull request `preview`, and the address appears in a comment.

- [Install](docs/install.md), including updates, troubleshooting and security
- [Connect a repository](docs/repository.md): the webhook and `.preview/compose.yml`
- [Configuration](docs/configuration.md)
- [Behind a tunnel](docs/tunnel.md), for machines without a public address
- [Example](examples/node-postgres): Node.js and PostgreSQL

## How it works

- **One binary, one host.** `previewd` is a static Go binary that talks to the
  `docker compose` CLI and to Caddy's Admin API. State is one SQLite file.
- **One compose project per pull request.** The compose file comes from the pull
  request branch itself, so services keep their names (`db`, `api`) and connection
  strings need no rewriting.
- **Per-host certificates.** Caddy issues certificates on demand (HTTP-01) only for
  hosts that previewd knows about; no DNS provider credentials, no wildcard cert.
- **Self-healing.** Besides webhooks, previewd reconciles all open labeled pull
  requests on start-up and every five minutes.

No idle stop, wake-up, queueing or access control in the MVP: preview URLs are
public and authentication is up to the application. Do not put production secrets
or real user data into preview environments.

## Repository layout

```
cmd/previewd/        CLI: serve, ls, logs, destroy, version (only place that reads config)
internal/spec        core types and .preview/compose.yml parsing (bottom layer)
internal/store       SQLite persistence
internal/github      webhooks, PR comment, source tarballs, labeled PR listing
internal/backend     Backend extension point (compose, fake)
internal/proxy       Proxy extension point (caddy, fake)
internal/reconcile   desired vs actual state, one lock per pull request
internal/server      HTTP: /webhook, /healthz, /api/previews, /internal/caddy-ask
deploy/              Compose file, installer, Caddy configuration, metadata guard
docs/  examples/
```

See [AGENTS.md](AGENTS.md) for development rules.

## License

[Apache-2.0](LICENSE)
