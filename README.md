# previewd

Pull-request preview environments on a single Docker host.

Label a pull request `preview` and previewd builds it with Docker Compose from the
`.preview/compose.yml` in that branch, serves it
at `https://pr-<n>-<repo>-<hash>.<your-domain>` (`<hash>` is a short
hash of `owner/repo`, so same-named repositories of different owners do not
clash), and posts the address as a
comment on the pull request. Pushing new commits updates the preview; removing the
label, closing or merging the pull request deletes it.

> Status: MVP. It works end to end; expect changes before 1.0.

## Quick start

On a Linux machine with Docker:

```sh
git clone https://github.com/z-ph/previewd
cd previewd
./deploy/install.sh
```

Let the reverse proxy you already run (nginx, Caddy, Traefik, ...) send
`*.preview.example.com` to `http://127.0.0.1:8080`. If you have none, install
with `--with-caddy`, which also takes care of certificates.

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
- [Use your own reverse proxy](docs/proxy.md): nginx, Caddy, Traefik
- [Behind a tunnel](docs/tunnel.md), for machines without a public address
- [Example](examples/node-postgres): Node.js and PostgreSQL

## How it works

- **One binary, one host.** `previewd` is a static Go binary that talks to the
  `docker compose` CLI. State is one SQLite file.
- **One HTTP port.** previewd forwards each request to its preview by host name.
  TLS, certificates and public ports belong to your reverse proxy, or to the
  optional Caddy.
- **One compose project per pull request.** The compose file comes from the pull
  request branch itself, so services keep their names (`db`, `api`) and connection
  strings need no rewriting.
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
internal/reconcile   desired vs actual state, one lock per pull request
internal/server      HTTP: forwarding to previews, /webhook, /caddy-ask, /healthz, /api/previews
deploy/              Compose file, installer, optional Caddy, metadata guard
docs/  examples/
```

See [AGENTS.md](AGENTS.md) for development rules.

## License

[Apache-2.0](LICENSE)
