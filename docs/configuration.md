# Configuration

All settings are in `deploy/.env`. Run `deploy/install.sh` after a change.

## Required

The installer asks for these, except for the secret, which it generates.

| Variable | Meaning |
| -------- | ------- |
| `PREVIEWD_DOMAIN` | Previews live at `https://pr-<n>-<repo>-<hash>.<domain>`. `*.<domain>` must point to your reverse proxy. |
| `PREVIEWD_REPOS` | Comma-separated list of `owner/name`. |
| `PREVIEWD_GITHUB_TOKEN` | Token with *Contents* read, *Issues* and *Pull requests* read and write. |
| `PREVIEWD_WEBHOOK_SECRET` | Secret of the GitHub webhook. |
| `WEBHOOK_HOST` | Host that receives webhooks. Default `previewd.<domain>`. |

## Optional

| Variable | Default | Meaning |
| -------- | ------- | ------- |
| `PREVIEWD_LABEL` | `preview` | Label that opts a pull request in. |
| `PREVIEWD_ALLOW_FORKS` | `false` | Deploy commits from forks that a maintainer approved with a comment, see [Pull requests from forks](repository.md#pull-requests-from-forks). |
| `PREVIEWD_MAX_PREVIEWS` | `20` | Previews that may exist at once. |
| `PREVIEWD_MAX_DEPLOYS` | `2` | Deployments that may run at once. |
| `PREVIEWD_SERVICE_MEMORY` | `1g` | Memory limit of each service. |
| `PREVIEWD_SERVICE_CPUS` | `1` | CPU limit of each service. |
| `PREVIEWD_GITHUB_API` | `https://api.github.com` | REST API of a GitHub Enterprise server. |
| `BLOCK_CIDRS` | `169.254.0.0/16 100.100.100.200/32` | IPv4 ranges that no container on the machine may reach, except for DNS, separated by spaces. It does not cover services of the machine itself, see [Security](install.md#security). Empty turns the guard off. Do not list ranges that Docker uses for its own networks. |
| `HTTP_LISTEN` | `127.0.0.1:8080` | Where previewd listens for [your reverse proxy](proxy.md). Plain HTTP: do not open it to the internet. |
| `GOPROXY` | `https://proxy.golang.org,direct` | Go module proxy for building the image. |

With `install.sh --with-caddy`:

| Variable | Default | Meaning |
| -------- | ------- | ------- |
| `COMPOSE_PROFILES` | | `caddy` runs the Caddy that comes with previewd. The installer sets it. |
| `ACME_EMAIL` | | Address for the certificate authorities, Let's Encrypt and ZeroSSL. Required. |
| `HTTP_PORT`, `HTTPS_PORT` | `80`, `443` | Ports on the machine. Certificate authorities and browsers expect the defaults, so change them only [behind a tunnel](tunnel.md). |

`deploy/docker-compose.yml` sets `PREVIEWD_DATA_DIR`, `PREVIEWD_NETWORK`,
`PREVIEWD_LISTEN` and `PREVIEWD_INTERNAL_LISTEN`. They matter only if you run
the binary without that file; `previewd help` describes them.

An unknown variable that starts with `PREVIEWD_` is an error, because it is
usually a typo.
