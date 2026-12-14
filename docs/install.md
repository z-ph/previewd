# Install previewd

You need:

- A Linux machine with [Docker Engine](https://docs.docker.com/engine/install/)
  25 or later and the Compose plugin. x86-64 and ARM64 both work. previewd uses
  `127.0.0.1:8080`; if that is taken, put another address into `.env`, such as
  `HTTP_LISTEN=127.0.0.1:8090`.
  Use a machine of its own: previews run code from pull requests.
- A reverse proxy with a certificate for `*.preview.example.com`, such as the
  nginx, Caddy or Traefik you already run. It may be on
  [another machine](proxy.md#the-proxy-runs-on-another-machine) or
  [at the other end of a tunnel](tunnel.md). If you have none, previewd brings
  a Caddy: that needs ports 80 and 443 free and open to the internet.
- A wildcard DNS record for the previews, such as
  `*.preview.example.com  A  203.0.113.10`.

previewd never connects to GitHub. Only installing and updating do, to download
the Compose file and the image.

## Install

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

`--wait` reports a server that does not start; `docker compose logs previewd` says
why. All other settings are optional, see [Configuration](configuration.md).

1. [Connect your reverse proxy](proxy.md): one rule that sends
   `*.preview.example.com` to `http://127.0.0.1:8080`. If you have no proxy, add
   `COMPOSE_PROFILES=caddy` to `.env` and run `docker compose up -d` again.
2. Check that the server answers from the internet. This prints
   `previewd: wrong token`, because it sends none:

   ```sh
   curl https://previewd.preview.example.com/api/previews/a/b/1
   ```

3. [Connect a repository](repository.md) with `https://previewd.preview.example.com`
   and the token.

## What runs

`docker-compose.yml` starts:

| Container  | What it does |
| ---------- | ------------ |
| `previewd` | Receives sources, deploys previews through the Docker socket, forwards requests to them. |
| `guard`    | Keeps every container on this machine away from the cloud metadata addresses (`BLOCK_CIDRS`). |
| `caddy`    | Only with `COMPOSE_PROFILES=caddy`: owns ports 80 and 443 and gets one certificate per preview. |
| `frpc`     | Only with `COMPOSE_PROFILES=frpc`: connects to an frp server with a public address. |

## The console

Open `https://previewd.preview.example.com` and sign in with `PREVIEWD_TOKEN`. A map
shows every preview with its services, what they depend on and their volumes.
Select one for its state, memory and CPU, its logs, or to delete the preview.

Whoever has the token can do this. The browser keeps it until you sign out.

## Everyday commands

Run these in the directory with `docker-compose.yml`:

```sh
docker compose exec previewd previewd ls            # list previews
docker compose exec previewd previewd logs -f 12    # logs of pull request 12
docker compose exec previewd previewd destroy 12    # delete its preview
docker compose logs -f previewd                     # what previewd is doing
```

Write `owner/name#12` instead of `12` if several repositories have a preview
with that number. A deleted preview comes back with the next push, unless you
remove the label.

## Update

```sh
curl -fsSLO https://raw.githubusercontent.com/z-ph/previewd/v1/deploy/docker-compose.yml
docker compose pull
docker compose up -d --wait
```

Previews keep running. They do not answer for the few seconds in which previewd
restarts. After you edit `.env`, run `docker compose up -d` again.

## Disk space

previewd deletes the images that newer builds of a preview replace. When a
preview goes away, previewd removes all of its built images (including images of
services that were renamed or removed) and prunes dangling build cache, keeping
cache shared with other active previews, base images and in-flight builds.
Docker also limits its build cache by itself; see
[build garbage collection](https://docs.docker.com/build/cache/garbage-collection/)
to change the limit. Base images such as `postgres` stay, because previews
share them; `docker image prune --all` deletes the unused ones.

## Uninstall

Remove the previews first, with `destroy` or by removing the labels, and delete
the workflow from the repositories. Then:

```sh
docker compose stop guard
docker compose run --rm --no-deps guard remove
docker compose --profile caddy --profile frpc down --volumes --rmi all
```

## Troubleshooting

**The server does not answer from the internet.** The DNS record must point
to the reverse proxy. `curl -i http://127.0.0.1:8080/nothing` shows whether previewd
itself runs: it answers 404 and the host it was asked for. If
`https://previewd.preview.example.com/nothing` answers with another host than its
own, or a preview address opens the console, the proxy does not pass on the
`Host` header.

With `COMPOSE_PROFILES=caddy`, ports 80 and 443 must be open in the firewall and in the
security group of your cloud. `docker compose logs caddy` shows why a
certificate was refused. Caddy tries Let's Encrypt first and then ZeroSSL:

- `SERVFAIL` or `secondary validation`: Let's Encrypt looks up the host from
  several countries, and some DNS providers do not answer all of them. ZeroSSL
  usually succeeds then.
- `invalid_email`: ZeroSSL does not accept the address in `ACME_EMAIL`, such as
  a GitHub `noreply` address. Use a real one.

**The job in GitHub fails.** Its last line names the reason:

- *The token is not the PREVIEWD_TOKEN of the server*: update the secret.
- *There is no previewd at the address*, *does not answer*: check `server` in the
  workflow, and that the machine is reachable from the internet.
- *The sources are too large*: the server accepts 512 MiB, compressed. A reverse
  proxy often accepts less: nginx 1 MB by default, Cloudflare 100 MB.

**`guard` is unhealthy.** Docker uses its nftables firewall backend, which the
guard does not support. Block the metadata addresses yourself and set
`BLOCK_CIDRS=` in `.env`.

## Security

- Preview addresses are public. previewd adds no login: if a preview needs one,
  the application has to provide it. Never use production secrets or real user
  data in previews.
- Anyone who has `PREVIEWD_TOKEN` can run code in containers on this machine, and
  replace or delete every preview. That includes everybody who can push a branch
  to a connected repository. Containers get no host directories, no privileges and limited
  memory and CPU, but they can open connections:
  - To the internet and to other machines in your private network. Add the
    addresses previews must not reach to `BLOCK_CIDRS`.
  - To services on the machine itself that listen on more than `127.0.0.1`.
    `BLOCK_CIDRS` does not cover these: bind them to `127.0.0.1` or use the
    `INPUT` chain of the machine's firewall.
- The guard covers IPv4. Docker networks have no IPv6 unless you turn it on in
  the Docker daemon; if you do, block the IPv6 metadata addresses yourself.
- The server does not know who wrote the sources it receives. The action does:
  it deploys pull requests from forks only if the workflow allows it, and only
  [commits that a maintainer approved](repository.md#pull-requests-from-forks).
