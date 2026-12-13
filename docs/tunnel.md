# Behind a tunnel

previewd can run on a machine without a public address, such as one in an
office. A server with a public address sends it the requests. This guide uses
[frp](https://github.com/fatedier/frp); any TCP tunnel works. The DNS record
`*.preview.example.com` points to the public server.

## The public server has a reverse proxy

Run `frps` there with `proxyBindAddr = "127.0.0.1"`, so that only the reverse
proxy reaches the tunnelled port. On the previewd machine, run `frpc` with a
copy of [`deploy/frpc.example.toml`](../deploy/frpc.example.toml):

```sh
FRP_TOKEN=... frpc -c frpc.toml
```

Set up the proxy as in [Use your own reverse proxy](proxy.md), with port 18080
of the tunnel instead of 8080.

## The public server has ports 80 and 443 free

Set `COMPOSE_PROFILES=caddy` in `.env` and tunnel ports 80 and 443 to it: the
example has the lines for that. Connections reach Caddy unchanged, so it gets
the certificates as usual.
