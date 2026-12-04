---
title: HTTPS and proxies
description: Put Caddy, nginx, Tailscale or Cloudflare in front of GitStack, tell the server which proxies to trust, and let git pushes and clones through at full size.
section: self-host
slug: self-host-https
date: 2026-11-15
tags: [self-hosting, https, proxy]
draft: true
---

# HTTPS and proxies

This page is for a server people reach over the network. You end with the
server at an `https://` address that passkeys, `gs` and git all work on.

The server speaks plain HTTP on port 8080, which the Compose file publishes
on `127.0.0.1:8080`. Put a proxy in front of it that terminates TLS, on the
same machine, and set `GITSTACK_PUBLIC_URL` to the `https://` address the
proxy answers on. The server can also serve TLS itself from a certificate
you give it ([Serve TLS from the server](#serve-tls-from-the-server)).

## What the proxy must do

- **Pass the `Host` header through.** The server builds the link that
  `gs login` asks you to open from the request's host.
- **Set `X-Forwarded-For` to the address it received the request from**,
  or append that address to the header. The server's per-IP rate limits and
  per-user git limits key on it.
- **Set `X-Forwarded-Proto: https`.** With an `https://`
  `GITSTACK_PUBLIC_URL` the server marks its cookies `Secure` and sends
  `Strict-Transport-Security` on every request; otherwise only when it
  knows the request came over HTTPS.
- **Let git requests through at full size and length.** A push carries
  its pack in one request body, and a clone of a large repo streams
  its answer for minutes ([Git over HTTPS](#git-over-https)).

The server reads these headers only from the proxies you list in
`GITSTACK_TRUSTED_PROXIES`.

## Trusted proxies

`GITSTACK_TRUSTED_PROXIES` is a comma-separated list of the proxies in
front of the server. Each entry is one of:

| Entry | Trusts |
|---|---|
| A CIDR, such as `10.0.0.0/8` | Every address in it. |
| An address, such as `192.0.2.10` | That address. |
| `private` | RFC 1918 and IPv6 unique local addresses, loopback, link-local, and carrier-grade NAT (`100.64.0.0/10`). |
| `cloudflare` | Cloudflare's published edge ranges. |

The Compose file defaults it to `private`, because a proxy on the same
machine reaches the container from Docker's private network. To change
it, set the variable in `.env`
([Other settings](/docs/self-host-install#other-settings)).

With the variable set, a request from an address that is not listed is
the client itself, and the server ignores its forwarding headers. From a
listed address, the server reads `X-Forwarded-For` from the right, skips
every listed hop, and takes the first address that is not a listed one.
After a Cloudflare hop it takes the client from `Cf-Connecting-Ip`, which
Cloudflare sets itself. An entry that is not an address ends the walk at
the listed hop to its right. `X-Forwarded-Proto` is read only from a
listed peer, or on a request that carries the Cloudflare origin secret
(see [Cloudflare](#cloudflare)). IPv6 clients are rate limited by their
/64.

List only your proxies, because `private` trusts any machine on a private
network as a proxy, including every Tailscale address, so a client there
that reaches port 8080 directly can choose the IP it is rate limited under.
The Compose file publishes the port on `127.0.0.1` only, which keeps such
clients off it.

An entry the server cannot read stops it from starting:

```
GITSTACK_TRUSTED_PROXIES: "proxy.local" is not a CIDR, an IP address, private or cloudflare
```

Unset, the server ignores the forwarding headers: a request's client IP is
the address it connected from. Behind a proxy, every client then shares the
proxy's address in logs and in the limits keyed on it, so set the variable.
The server logs a warning that starts with
`GITSTACK_TRUSTED_PROXIES is not set, so X-Forwarded-For, Cf-Connecting-Ip
and X-Forwarded-Proto are ignored` at every start.

To see what the server makes of your setup, sign in as an admin and open
Admin, Client IP through the proxy. **Client IP** should be your own
address, **HTTPS** should read `yes`, and **Peer trusted** should read
`yes`. The page also lists the peer address and the forwarding headers
the request arrived with.

## Caddy

[Caddy](https://caddyserver.com) gets and renews a certificate for the
name on its own. On the same machine as the server:

```caddyfile
git.example.com {
	reverse_proxy 127.0.0.1:8080
}
```

Caddy's defaults fit the server, since it passes `Host` through, sets
`X-Forwarded-For` from the peer and ignores the one a client sends, sets
`X-Forwarded-Proto`, puts no limit on request bodies and no timeout on
responses, and flushes event streams as they arrive. Caddy proves it owns
the name over port 80 or 443, so point the DNS record at the machine before
you start it.

To cap request bodies, keep the cap above the largest push you expect, and
at or above `GITSTACK_MAX_PACK_BYTES` if you set it:

```caddyfile
git.example.com {
	request_body {
		max_size 2GB
	}
	reverse_proxy 127.0.0.1:8080
}
```

## nginx

nginx needs more settings than Caddy, because its defaults cap request
bodies at 1 MB, buffer requests and responses, and give up on an upstream
that is silent for 60 seconds. With a certificate from Certbot:

```nginx
server {
    listen 80;
    server_name git.example.com;
    return 301 https://$host$request_uri;
}

server {
    listen 443 ssl;
    server_name git.example.com;

    ssl_certificate     /etc/letsencrypt/live/git.example.com/fullchain.pem;
    ssl_certificate_key /etc/letsencrypt/live/git.example.com/privkey.pem;

    proxy_http_version 1.1;
    proxy_set_header Host              $host;
    proxy_set_header X-Forwarded-For   $remote_addr;
    proxy_set_header X-Forwarded-Proto https;

    # Everything but git: the API takes up to 4 MiB, webhooks up to 5 MiB.
    client_max_body_size 8m;

    # Git smart HTTP: /<owner>/<repo>.git/...
    location ~ \.git/ {
        client_max_body_size 0;          # a push carries its pack
        proxy_request_buffering off;     # stream the pack to the server
        proxy_buffering off;             # stream clones back
        proxy_read_timeout 900s;         # a git process runs up to 10 minutes
        proxy_send_timeout 900s;
        proxy_pass http://127.0.0.1:8080;
    }

    location / {
        proxy_pass http://127.0.0.1:8080;
    }
}
```

`X-Forwarded-For $remote_addr` replaces what the client sent with the
address nginx saw. `$proxy_add_x_forwarded_for` would keep the client's
own entries, which the server ignores only when the client's address is
not in `GITSTACK_TRUSTED_PROXIES`.

`proxy_http_version 1.1` lets nginx stream a push to the server as it
arrives. Git sends a large pack with chunked encoding, and nginx buffers a
chunked body whatever `proxy_request_buffering` says unless it talks
HTTP/1.1 to the upstream.

The live updates on review and stack pages are a server-sent event stream
under `/api/v1/repos/`. The server sends `X-Accel-Buffering: no` on it,
which turns nginx's buffering off for that response, and a keepalive every
30 seconds, which keeps it inside nginx's 60-second read timeout. It needs
no location of its own.

## Tailscale

[Tailscale](https://tailscale.com) gives the server an HTTPS name on your
tailnet with no proxy to configure. Turn on HTTPS certificates for the
tailnet in the Tailscale admin console, then on the server's machine:

```sh
tailscale serve --bg 8080
```

The server is then at `https://<machine>.<tailnet>.ts.net`, and that is
the value for `GITSTACK_PUBLIC_URL`. Only devices on your tailnet reach
it.

To put it on the internet, which GitHub needs to send it webhooks, use
Funnel instead:

```sh
tailscale funnel --bg 8080
```

Tailscale connects to the server from the machine itself, so the Compose
file's `private` covers it.

## Cloudflare

When Cloudflare proxies the name (an orange-cloud DNS record) to Caddy or
nginx on your machine, add `cloudflare` to the trusted proxies, so the
server takes the client from `Cf-Connecting-Ip`, in `.env`:

```sh
GITSTACK_TRUSTED_PROXIES=private,cloudflare
```

When something sits between Cloudflare and the server whose addresses you
cannot list, have Cloudflare send a secret instead:

1. Make one with `openssl rand -hex 32` (it must be at least 32
   characters) and set it as `GITSTACK_CLOUDFLARE_ORIGIN_SECRET`.
2. In the Cloudflare dashboard, create a Request Header Transform Rule for
   your GitStack hostname that sets the header `X-GitStack-Origin-Secret`
   to the secret, with **Set static**. Match the hostname, so no other
   origin in the zone receives the secret.
3. Open Admin, Client IP through Cloudflare. **Origin secret matched**
   reads `yes`.

A request that carries the secret takes its client from
`Cf-Connecting-Ip`, whatever hops it passed through, and once the secret is
set, a request without it never has `Cf-Connecting-Ip` read. A request
that carries the secret also has its `X-Forwarded-Proto` read, whether or
not `GITSTACK_TRUSTED_PROXIES` is set. The
server removes the header before anything else reads the request, so the secret
does not reach a log or a page. To rotate it, set the variable to
`<new>,<old>`, change the rule to `<new>`, check that **Origin secret
matched** reads `yes`, then set the variable to `<new>` alone.

Every response the server sends starts with `Cache-Control: private,
no-cache`, and only public assets replace it, which keeps Cloudflare's
default rules from caching private pages. Do not add a cache rule that
overrides the origin's `Cache-Control`, since that would serve one
person's private pages and files to others.

Cloudflare limits request bodies by plan (100 MB on Free and Pro) and
answers 524 when the origin takes more than 100 seconds to start its
answer, and both apply to git. A push larger than the limit fails at
Cloudflare before it reaches the server. Traffic to a DNS-only
(grey-cloud) record skips Cloudflare's proxy, and with it both limits.

## Serve TLS from the server

The server serves HTTPS itself when you give it a certificate and key in
PEM files, and negotiates HTTP/2 with clients that support it. Set both
variables or neither, since one without the other stops the server from
starting. Mount the files into the container in `compose.override.yaml`:

```yaml
services:
  gitstack:
    volumes:
      - /etc/gitstack/tls:/tls:ro
```

Then name them, and publish the server on 443, in `.env`:

```sh
GITSTACK_TLS_CERT_FILE=/tls/fullchain.pem
GITSTACK_TLS_KEY_FILE=/tls/privkey.pem
GITSTACK_BIND=0.0.0.0:443
```

The server runs as uid 10001, so that user must be able to read the key
file. It loads the pair when it starts, so restart it after you renew the
certificate:

```sh
docker compose restart gitstack
```

The server listens on one port, so nothing answers plain HTTP on port 80
or redirects it to HTTPS.

## Git over HTTPS

`gs` and git clone, fetch and push over the same HTTPS address as the web
pages, at `https://git.example.com/<owner>/<repo>.git`. These are the
limits the server enforces itself, which the proxy should not undercut:

| What | Server limit |
|---|---|
| Push body (`POST .../git-receive-pack`) | None, unless you set `GITSTACK_MAX_PACK_BYTES` or `GITSTACK_MAX_REPO_BYTES`. A contributor's push into their lane on a repo they do not own is capped at 10 MiB (`GITSTACK_LANE_MAX_PUSH_BYTES`). |
| One git process (a clone, fetch or push) | 10 minutes, then the server kills it. |
| JSON API bodies (`/api/v1/`) | 4 MiB. |
| GitHub webhook bodies (`/hooks/github`) | 5 MiB. |
| Request headers | 30 seconds to arrive. |
| Reading and writing a request | No timeout, so long clones and event streams stay open. |
| Git processes at once | 32 in all, 8 per repo, 8 per user or anonymous IP, with 64 more queued for up to 10 seconds. Past that the server answers 503 with `Retry-After`. |

On the `.git/` routes, the proxy should therefore allow:

- a request body as large as your largest push, or no limit at all. If you
  set `GITSTACK_MAX_PACK_BYTES`, keep the proxy's cap at or above it, so
  the person pushing gets the server's refusal, which names the push's
  size and the limit, instead of a bare 413 from the proxy;
- a read and send timeout of at least 10 minutes;
- request and response streaming, so the proxy does not spool a pack to
  its own disk first.

Outside git, the API and webhook limits above fit in an 8 MiB body limit.

## Check the setup

From another machine:

```sh
curl -si https://git.example.com/api/v1/health | grep -i -e '^HTTP' -e strict-transport-security
```

A `200` and `Strict-Transport-Security: max-age=31536000` mean the request
went through the proxy and the server saw it as HTTPS. Then open Admin,
Client IP, as in [Trusted proxies](#trusted-proxies). With HTTPS in place,
claim the server ([Claim the server and sign in](/docs/self-host-sign-in)).
