# Configuration

All settings are in `.env`, next to `docker-compose.yml`. Run
`docker compose up -d` after a change.

## Required

| Variable | Meaning |
| -------- | ------- |
| `PREVIEWD_DOMAIN` | Previews live at `https://pr-<n>-<repo>-<hash>.<domain>`. `*.<domain>` must point to your reverse proxy. Repositories connect to `https://previewd.<domain>`. |
| `PREVIEWD_TOKEN` | Repositories need it to deploy, and whoever has it can run containers on this machine and replace or delete every preview. At least 32 characters. To replace it, change it here, run `docker compose up -d`, and update the secret in each repository. |

## Optional

| Variable | Default | Meaning |
| -------- | ------- | ------- |
| `PREVIEWD_EXPIRE_DAYS` | `7` | Delete previews that nobody pushed to for so many days. The next push to the pull request creates the preview again, without its old data. |
| `PREVIEWD_MAX_PREVIEWS` | `20` | Previews that may exist at once. |
| `PREVIEWD_MAX_DEPLOYS` | `2` | Deployments that may run at once. |
| `PREVIEWD_SERVICE_MEMORY` | `1g` | Memory limit of each service. |
| `PREVIEWD_SERVICE_CPUS` | `1` | CPU limit of each service. |
| `BLOCK_CIDRS` | `169.254.0.0/16 100.100.100.200/32` | IPv4 ranges that no container on the machine may reach, except for DNS, separated by spaces. It does not cover services of the machine itself, see [Security](install.md#security). Empty turns the guard off. Do not list ranges that Docker uses for its own networks. |
| `HTTP_LISTEN` | `127.0.0.1:8080` | Where previewd listens for [your reverse proxy](proxy.md). Plain HTTP: do not open it to the internet. |
| `IMAGE` | `ghcr.io/z-ph/previewd:v1` | Where to get the image: a version such as `ghcr.io/z-ph/previewd:v1.0.1`, or a mirror. |

For machines without a reverse proxy:

| Variable | Default | Meaning |
| -------- | ------- | ------- |
| `COMPOSE_PROFILES` | | `caddy` also runs a Caddy that owns ports 80 and 443 and gets the certificates. Separate several profiles with commas. |
| `ACME_EMAIL` | | Your email address for the certificate authorities, Let's Encrypt and ZeroSSL. Recommended. |
| `SERVER_HOST` | `previewd.<domain>` | Host that repositories connect to, if you want another one. |
| `HTTP_PORT`, `HTTPS_PORT` | `80`, `443` | Ports on the machine. Certificate authorities and browsers expect the defaults, so change them only [behind a tunnel](tunnel.md). |

For machines [without a public address](tunnel.md):

| Variable | Default | Meaning |
| -------- | ------- | ------- |
| `COMPOSE_PROFILES` | | `frpc` also runs an frp client. With `caddy,frpc`, the tunnel leads to Caddy. |
| `FRP_SERVER_ADDR` | | Address of the frp server. |
| `FRP_SERVER_PORT` | `7000` | `bindPort` of the frp server. |
| `FRP_TOKEN` | | `auth.token` of the frp server. |
| `FRP_REMOTE_PORT` | | Port on the frp server that leads to previewd. Not used with `caddy,frpc`: there it is 80 and 443. |

`docker-compose.yml` sets `PREVIEWD_DATA_DIR`, `PREVIEWD_NETWORK` and
`PREVIEWD_LISTEN`. They matter only if you run
the binary without that file; `previewd help` describes them.

An unknown variable that starts with `PREVIEWD_` is an error, because it is
usually a typo.
