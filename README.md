# previewd

Pull-request preview environments on a single Docker host.

Label a pull request `preview`, and a GitHub Action sends its sources to your
previewd server. The server builds them with Docker Compose from the
`.preview/compose.yml` in that branch and serves the result at
`https://pr-<n>-<repo>-<hash>.<your-domain>` (`<hash>` is a short hash of
`owner/repo`, so same-named repositories of different owners do not clash). The
address appears as a comment on the pull request. Pushing new commits updates
the preview; removing the label, closing or merging the pull request deletes it.

Server and repositories know nothing about each other but an address and a
token. One server takes any number of repositories without being told about
them, and a repository moves to another server by changing two values.

> Status: MVP. It works end to end; expect changes before 1.0.

## Quick start

On a Linux machine with Docker:

```sh
mkdir previewd && cd previewd
curl -fsSLO "https://raw.githubusercontent.com/z-ph/previewd/v1/deploy/{docker-compose.yml,.env.example}"
cp .env.example .env && chmod 600 .env
```

Fill in two lines of `.env`. The token is yours to choose, at least 32 letters
and digits, for example from `openssl rand -hex 32`:

```ini
PREVIEWD_DOMAIN=preview.example.com
PREVIEWD_TOKEN=...
```

```sh
docker compose up -d --wait
```

Let the reverse proxy you already run (nginx, Caddy, Traefik, ...) send
`*.preview.example.com` to `http://127.0.0.1:8080`. If you have none, add the line
`COMPOSE_PROFILES=caddy`: a Caddy then takes care of that and of certificates.

Then, in each repository, save the token as the Actions secret
`PREVIEWD_TOKEN` and add a workflow:

```yaml
# .github/workflows/preview.yml
name: preview
on:
  pull_request:
    types: [labeled, unlabeled, synchronize, reopened, closed]
permissions:
  contents: read
  pull-requests: write
jobs:
  preview:
    if: contains(github.event.pull_request.labels.*.name, 'preview') || github.event.label.name == 'preview'
    runs-on: ubuntu-latest
    steps:
      - uses: z-ph/previewd@v1
        with:
          server: https://previewd.preview.example.com
          token: ${{ secrets.PREVIEWD_TOKEN }}
```

and a `.preview/compose.yml`:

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

`https://previewd.preview.example.com` itself is a console: a map of all previews and
their services, with logs. Sign in with `PREVIEWD_TOKEN`.

- [Install](docs/install.md), including updates, troubleshooting and security
- [Connect a repository](docs/repository.md): the workflow and `.preview/compose.yml`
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
- **No access to GitHub.** The server never talks to GitHub and holds none of its
  credentials. The action reads the pull request and writes the comment with the
  token that every workflow run gets.
- **Self-healing.** The action compares the server with the pull request as it is
  now, so overlapping and repeated runs do no harm. The server repairs previews
  that stopped, and deletes those that nobody pushed to for a week.

No idle stop, wake-up, queueing or access control in the MVP: preview URLs are
public and authentication is up to the application. Do not put production secrets
or real user data into preview environments.

## Repository layout

```
cmd/previewd/        CLI: serve, ls, logs, destroy, version (only place that reads config)
internal/spec        core types and .preview/compose.yml parsing (bottom layer)
internal/store       SQLite persistence
internal/source      uploaded source archives
internal/backend     Backend extension point (compose, fake)
internal/reconcile   desired vs actual state, one lock per pull request
internal/server      HTTP: forwarding to previews, the API, the web console, /caddy-ask
action.yml, action/  the GitHub Action: pull request events, approvals, the comment
deploy/              Compose file with the metadata guard, optional Caddy and frp client
docs/  examples/
```

See [AGENTS.md](AGENTS.md) for development rules.

## License

[Apache-2.0](LICENSE)
