# Behind a tunnel

previewd can run on a machine without a public address, such as one in an
office. A server with a public address sends it the requests. `docker-compose.yml`
brings the client of [frp](https://github.com/fatedier/frp) for that; any other
TCP tunnel to `127.0.0.1:8080` works too. The DNS record `*.preview.example.com`
points to the public server.

## The public server has a reverse proxy

Run `frps` there:

```toml
bindPort = 7000
auth.token = "..."
proxyBindAddr = "127.0.0.1" # only the reverse proxy reaches the tunnelled ports
```

On the previewd machine, add to `.env` and run `docker compose up -d --wait`:

```ini
COMPOSE_PROFILES=frpc
FRP_SERVER_ADDR=203.0.113.10
FRP_SERVER_PORT=7000
FRP_TOKEN=...
FRP_REMOTE_PORT=18080
```

`FRP_REMOTE_PORT` is any free port of the public server. Set up the reverse
proxy as in [Use your own reverse proxy](proxy.md), with that port instead of
8080.

## The public server has ports 80 and 443 free

Run `frps` there without `proxyBindAddr`. On the previewd machine, use
`COMPOSE_PROFILES=caddy,frpc` and leave out `FRP_REMOTE_PORT`: ports 80 and 443
of the public server then lead to Caddy. Connections reach it unchanged, so it
gets the certificates as usual.

## It does not connect

`--wait` reports a tunnel that does not work. `docker compose logs frpc` says
why, for example `token in login doesn't match token from configuration` or
`port unavailable`.
