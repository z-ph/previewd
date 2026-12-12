# Behind a tunnel

previewd can run on a machine without a public address, such as one in an
office. A server with a public address forwards ports 80 and 443 to it. This
guide uses [frp](https://github.com/fatedier/frp); any TCP tunnel works.

The DNS record `*.preview.example.com` points to the public server.

## The public server has ports 80 and 443 free

Run `frps` there. On the previewd machine, run `frpc` with a copy of
[`deploy/frpc.example.toml`](../deploy/frpc.example.toml):

```sh
FRP_TOKEN=... frpc -c frpc.toml
```

Connections reach previewd's Caddy unchanged, so it gets the certificates as
usual. Nothing else differs from a normal installation.

## The public server already runs Caddy

Forward to two other ports instead, for example `remotePort = 18080` for HTTP
and `18443` for HTTPS. Keep them closed in the firewall: only the local Caddy
needs them. Then add both sites to its Caddyfile:

```caddyfile
# previewd's Caddy proves here that it controls the host names.
http://*.preview.example.com {
	reverse_proxy 127.0.0.1:18080
}

*.preview.example.com {
	tls {
		dns <provider> <credentials>
	}
	reverse_proxy https://127.0.0.1:18443 {
		header_up Host {host}
		transport http {
			tls_server_name {http.request.host}
			keepalive off # a connection belongs to one host name
		}
	}
}
```

The public server needs its own wildcard certificate, and so a Caddy with the
module of your DNS provider. Between the two, traffic stays encrypted with the
certificate that previewd's Caddy gets for each preview.
