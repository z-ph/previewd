# Install previewd

You need:

- A Linux machine with [Docker Engine](https://docs.docker.com/engine/install/)
  25 or later and the Compose plugin, and ports 80 and 443 free and open to the
  internet.
  Use a machine of its own: previews run code from pull requests.
  No public address? See [Behind a tunnel](tunnel.md).
- A wildcard DNS record for the previews, such as
  `*.preview.example.com  A  203.0.113.10`.
- A GitHub [fine-grained personal access token](https://github.com/settings/personal-access-tokens/new)
  for the repositories you want previews of, with *Contents* read,
  *Issues* read and write, and *Pull requests* read and write.

## Install

```sh
git clone https://github.com/z-ph/previewd
cd previewd
./deploy/install.sh
```

The installer asks for the domain, the repositories, the token and an email
address for the certificate authority, and writes them to `deploy/.env`. It
builds the image, starts everything, and checks that the webhook address
answers with a valid certificate. At the end it prints what to enter in GitHub.

Continue with [connecting a repository](repository.md).

## What runs

`deploy/docker-compose.yml` starts three containers:

| Container  | What it does |
| ---------- | ------------ |
| `previewd` | Listens for webhooks, deploys previews through the Docker socket. Not reachable from previews. |
| `caddy`    | Owns ports 80 and 443, gets one certificate per preview, forwards requests. |
| `guard`    | Keeps every container on this machine away from the cloud metadata addresses (`BLOCK_CIDRS`). |

## Everyday commands

Run these in `deploy/`:

```sh
docker compose exec previewd previewd ls            # list previews
docker compose exec previewd previewd logs -f 12    # logs of pull request 12
docker compose exec previewd previewd destroy 12    # delete its preview
docker compose logs -f previewd                     # what previewd is doing
```

With several repositories, write `owner/name#12` instead of `12`.

## Update

```sh
git pull
./deploy/install.sh
```

Running previews stay up. The installer keeps the settings in `deploy/.env`.
After you edit that file or `deploy/caddy/Caddyfile`, run the installer again.

## Disk space

previewd deletes the images that newer builds of a preview replace, and
everything of a preview when it goes away. Docker limits its build cache by itself; see
[build garbage collection](https://docs.docker.com/build/cache/garbage-collection/)
to change the limit. Base images such as `postgres` stay, because previews
share them; `docker image prune --all` deletes the unused ones.

## Uninstall

Remove the previews first, with `destroy` or by removing the labels, and delete
the webhook in GitHub. Then, in `deploy/`:

```sh
docker compose stop guard
docker compose run --rm --no-deps guard remove
docker compose down --volumes --rmi local
```

## Troubleshooting

**The installer cannot reach the webhook address.** The DNS record must point
to this machine, and ports 80 and 443 must be open in the firewall and in the
security group of your cloud. `docker compose logs caddy` shows why a
certificate was refused. Caddy tries Let's Encrypt first and then ZeroSSL:

- `SERVFAIL` or `secondary validation`: Let's Encrypt looks up the host from
  several countries, and some DNS providers do not answer all of them. ZeroSSL
  usually succeeds then.
- `invalid_email`: ZeroSSL does not accept the address in `ACME_EMAIL`, such as
  a GitHub `noreply` address. Use a real one.

**GitHub reports a failed delivery.** Open *Settings > Webhooks > Recent
Deliveries*. 401 means that the secret differs from `PREVIEWD_WEBHOOK_SECRET`.
previewd also looks for labeled pull requests every five minutes, so only a
comment that [approves a commit](repository.md#pull-requests-from-forks) gets
lost: write it again.

**`guard` is unhealthy.** Docker uses its nftables firewall backend, which the
guard does not support. Block the metadata addresses yourself and set
`BLOCK_CIDRS=` in `deploy/.env`.

## Security

- Preview addresses are public. previewd adds no login: if a preview needs one,
  the application has to provide it. Never use production secrets or real user
  data in previews.
- Anyone who can push a branch and add a label can run code in containers on
  this machine. Containers get no host directories, no privileges and limited
  memory and CPU, but they can open connections:
  - To the internet and to other machines in your private network. Add the
    addresses previews must not reach to `BLOCK_CIDRS`.
  - To services on the machine itself that listen on more than `127.0.0.1`.
    `BLOCK_CIDRS` does not cover these: bind them to `127.0.0.1` or use the
    `INPUT` chain of the machine's firewall.
- The guard covers IPv4. Docker networks have no IPv6 unless you turn it on in
  the Docker daemon; if you do, block the IPv6 metadata addresses yourself.
- Pull requests from forks are not deployed unless `PREVIEWD_ALLOW_FORKS=true`,
  and even then only the [commits a maintainer approved](repository.md#pull-requests-from-forks).
