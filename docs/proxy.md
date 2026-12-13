# Use your own reverse proxy

previewd listens on one plain HTTP port, `127.0.0.1:8080`. It finds the preview
for each request by its `Host` header, and repositories push to it on the same
port. Certificates, ports 80 and 443, and everything else that faces the
internet stay with the reverse proxy you already run. It needs:

- one rule that sends `*.preview.example.com` to previewd with the original
  `Host` header. `previewd.preview.example.com`, which repositories connect to,
  is covered by it. Request bodies of the size of your sources must get through.
- a certificate for `*.preview.example.com`. Every pull request has its own
  host name, so a certificate for single names does not work. Certificate
  authorities issue wildcards only through a DNS challenge.

Run `deploy/install.sh` again at any time to check the result.

## nginx

```nginx
map $http_upgrade $connection_upgrade {
	default upgrade;
	''      close;
}

server {
	listen 443 ssl;
	server_name *.preview.example.com;
	ssl_certificate     /etc/ssl/preview.example.com/fullchain.pem;
	ssl_certificate_key /etc/ssl/preview.example.com/privkey.pem;

	client_max_body_size 0; # sources are larger than the default of 1 MB

	location / {
		proxy_pass http://127.0.0.1:8080;
		proxy_set_header Host $host;
		proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
		proxy_set_header X-Forwarded-Proto $scheme;

		# WebSockets
		proxy_http_version 1.1;
		proxy_set_header Upgrade $http_upgrade;
		proxy_set_header Connection $connection_upgrade;
	}
}
```

## Caddy

With the module of your DNS provider:

```caddyfile
*.preview.example.com {
	tls {
		dns <provider> <credentials>
	}
	reverse_proxy 127.0.0.1:8080
}
```

Without it, Caddy can get a certificate for each preview when somebody opens it
first. previewd tells it which names exist:

```caddyfile
{
	on_demand_tls {
		ask http://127.0.0.1:8080/caddy-ask
	}
}

previewd.preview.example.com {
	tls force_automate # the wildcard below would cover it, but previewd says no
	reverse_proxy 127.0.0.1:8080
}

*.preview.example.com {
	tls {
		on_demand
	}
	reverse_proxy 127.0.0.1:8080
}
```

A Caddyfile has one `on_demand_tls` block. If yours has one already, this way
is not for you.

## Traefik

In a file of the file provider:

```yaml
http:
  routers:
    previewd:
      rule: HostRegexp(`^[^.]+\.preview\.example\.com$`)
      entryPoints: [websecure]
      service: previewd
      tls:
        certResolver: <a resolver with a DNS challenge>
        domains:
          - main: "*.preview.example.com"
  services:
    previewd:
      loadBalancer:
        servers:
          - url: http://127.0.0.1:8080
```

## The proxy runs in a container

`127.0.0.1` is the container itself there. Connect the container to the network
`previewd-front` and use `http://previewd:8080` as the address. In its Compose
file:

```yaml
services:
  proxy:
    networks: [default, previewd-front]
networks:
  previewd-front:
    external: true
```

## The proxy runs on another machine

Set `HTTP_LISTEN=<private address>:8080` in `deploy/.env` and run the installer.
The port speaks plain HTTP, so only the proxy should reach it. Docker publishes
ports past `ufw` and `firewalld`: use an address that only your private network
reaches. Without a private network, use a [tunnel](tunnel.md).

## No reverse proxy yet

`deploy/install.sh --with-caddy` also installs a Caddy that owns ports 80 and
443 and gets a certificate for each preview. To switch to your own proxy later,
set `COMPOSE_PROFILES=` in `deploy/.env` and run the installer.
