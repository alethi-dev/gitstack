# Reverse-proxy limits for a public GitStack server

GitStack enforces application-level resource governance (#135), but a
public deployment should ALSO shape traffic at the reverse proxy: the
proxy sees connections before Go does, terminates TLS, and can shed load
far more cheaply. This page lists what the application already enforces,
what it deliberately leaves to the proxy, and reference configuration.

## What the application enforces itself

| Surface | Limit | Response |
|---|---|---|
| JSON API request bodies (`/api/v1/*`) | 4 MiB (`maxAPIBodyBytes`) | 400 during decode |
| Git subprocesses, global | 32 concurrent, 64 queued for ≤ 10 s (`internal/server/httpapi/git_governor.go`) | 503 + `Retry-After` |
| Git subprocesses, per repository | 8 concurrent | 503 + `Retry-After` |
| Git subprocesses, per user / anonymous IP | 8 concurrent | 503 + `Retry-After` |
| Git subprocess lifetime | 10 min hard timeout | process killed |
| CLI login begin + OAuth start, per IP (per /64 for IPv6) | burst 10, refill 1/6 s | 429 + `Retry-After` |
| CLI login claim (polling), per IP (per /64 for IPv6) | burst 60, refill 2/s | 429 + `Retry-After` |
| Pending login/OAuth state maps | 512 entries each, 10-min TTL | 503 + `Retry-After` |
| Slow request headers | 30 s `ReadHeaderTimeout` | connection closed |

Counters for all of it (active/queued git processes, rejected work,
request durations, pending-state sizes, rate-limit rejections) are on
`GET /api/v1/admin/status`.

## What the proxy must provide

Set `GITSTACK_PUBLIC_URL` to the canonical external origin before putting
GitStack behind a reverse proxy. Billing return URLs and invite links never
derive their origin from a non-loopback request `Host`; without this setting,
those actions fail closed. Request-host fallback is limited to localhost and
loopback development servers.

The application intentionally does NOT bound: total connection count,
connection lifetime for streams, TLS/handshake abuse, or (by default) body
size on the git transport. Git-transport body size CAN now be capped in the
app itself via `GITSTACK_MAX_PACK_BYTES` / `GITSTACK_MAX_REPO_BYTES` (see
production.md); unset they stay unlimited and the proxy remains the only
bound. Configure at minimum:

1. **Client IP forwarding (required for correctness, not just hygiene).**
   The per-IP rate limits and per-principal git caps key on the client
   address the proxy forwards in `X-Forwarded-For`. List the proxy in
   `GITSTACK_TRUSTED_PROXIES` (see production.md), for example `private`
   for a proxy on the same host or network: the server then reads
   `X-Forwarded-For` and `X-Forwarded-Proto` only from it, from the right,
   and a client that reaches the server directly is keyed by its own
   address. Unset, the headers are ignored: every request is keyed by the
   address it connected from, so behind a proxy all clients share the
   proxy's address. On Railway, the rate limits key on `X-Real-IP`,
   which Railway's edge overwrites; elsewhere everyone behind the proxy
   shares one budget until it is set. The server logs an error and warns
   in Admin, Overview. With an `https://` `GITSTACK_PUBLIC_URL` every request
   counts as HTTPS (cookies keep `Secure`, HSTS is sent) whatever the
   proxy says; with an `http://` one, only the server's own TLS or a
   trusted proxy's `X-Forwarded-Proto: https` does. The proxy must append
   the real peer address to `X-Forwarded-For` (or overwrite the header
   with it) and set `X-Forwarded-Proto: https`.
   Behind Cloudflare with proxies you cannot list in between, as on
   Railway, use `GITSTACK_CLOUDFLARE_ORIGIN_SECRET` instead (see
   [Cloudflare](#cloudflare) below). A request that carries that secret
   has its `X-Forwarded-Proto` read too, whether or not
   `GITSTACK_TRUSTED_PROXIES` is set.
2. **Connection limits.** Cap concurrent connections per client IP
   (~32) and total (a few thousand). SSE means each browser tab holds
   one long-lived connection; don't set the per-IP cap below ~16.
3. **Body-size limits.**
   - `/api/v1/` JSON: 8 MiB at the proxy (the app enforces 4 MiB; the
     proxy cap just keeps oversized bodies off the Go heap).
   - `POST */git-receive-pack` (push) legitimately carries large packs:
     allow ≥ 1 GiB, or unlimited if you trust the connection/rate caps.
     If you set `GITSTACK_MAX_PACK_BYTES`, keep the proxy cap at or above
     it so the app's clear refusal message (not a proxy 413) is what the
     pusher sees.
4. **Request-rate limits.** Defense in depth over the app's limiter:
   - `/auth/` and `/api/v1/auth/`: ~2 r/s per IP with burst ~60
     (the CLI polls claim every 2 s).
   - Everything else: ~50 r/s per IP with a generous burst; the web UI
     fans out htmx fragment requests.
5. **Timeouts.** Do NOT set an idle/response timeout below 10 minutes on
   `/api/v1/repos/*/events` (SSE) or the `.git/` routes (a cold clone of
   a big repo streams for minutes). Disable proxy response buffering on
   the SSE route.

## Cloudflare

Cloudflare sets `Cf-Connecting-Ip` to the visitor's address on every
request it forwards, overwriting any value the visitor sent. The server
can only believe it if it knows the request really came through your
Cloudflare. When Cloudflare connects to the server directly, listing
`cloudflare` in `GITSTACK_TRUSTED_PROXIES` is enough. When something sits
in between whose addresses are not published, as on Railway (Cloudflare,
then a CDN layer Railway runs, then Railway's edge), give Cloudflare a
secret to send instead:

1. Make the secret, at least 32 characters:
   `openssl rand -hex 32`.
2. Set `GITSTACK_CLOUDFLARE_ORIGIN_SECRET` to it on the server and
   deploy. Until Cloudflare sends it, nothing changes except that
   `Cf-Connecting-Ip` is no longer read. With `GITSTACK_TRUSTED_PROXIES`
   unset, a request without the secret is keyed by the address it
   connected from and is not HTTPS to the server, so finish the next steps
   before you rely on it.
3. In the Cloudflare dashboard, open your account and the domain (zone)
   that serves GitStack.
4. Go to **Rules** > **Overview**, select **Create rule**, then
   **Request Header Transform Rule**. (In older dashboards: **Rules** >
   **Transform Rules** > **Modify Request Header** > **Create rule**.)
5. **Rule name:** `GitStack origin secret`.
6. Under **If incoming requests match**, select **Custom filter
   expression**, then **Field** `Hostname`, **Operator** `equals`,
   **Value** your GitStack hostname (for example `gitstack.sh`). Add a
   line with **Or** for each other hostname that reaches the same
   server. Do not pick **All incoming requests** if the zone serves
   anything else: every origin behind the rule would receive the secret.
7. Under **Then... Modify request header**, select **Set static**,
   **Header name** `X-GitStack-Origin-Secret`, **Value** the secret.
   **Set static** replaces any value the visitor sent; **Add** would
   not.
8. Select **Deploy**.
9. Open **Admin** > **Client IP** on GitStack through Cloudflare.
   **Origin secret matched** reads `yes` and **Client IP** is your own
   address.

Transform Rules are on every Cloudflare plan, the free plan included.
The server removes the header from each request before anything else
reads it, so the secret never reaches a log, a page, or a request the
server proxies onward.

To rotate it without downtime: set the variable to `<new>,<old>` and
deploy; change the rule's value to `<new>`; check **Origin secret
matched** reads `yes`; then set the variable to `<new>` alone and deploy.

## nginx reference

```nginx
limit_conn_zone $binary_remote_addr zone=perip_conn:10m;
limit_req_zone  $binary_remote_addr zone=auth_req:10m  rate=2r/s;
limit_req_zone  $binary_remote_addr zone=general_req:10m rate=50r/s;

server {
    listen 443 ssl;
    server_name git.example.com;

    limit_conn perip_conn 32;

    proxy_set_header X-Forwarded-For   $remote_addr;   # the peer; list nginx in GITSTACK_TRUSTED_PROXIES
    proxy_set_header X-Forwarded-Proto https;
    proxy_set_header Host              $host;

    location ~ ^/(auth/|api/v1/auth/) {
        limit_req zone=auth_req burst=60 nodelay;
        client_max_body_size 64k;
        proxy_pass http://gitstack;
    }

    location ~ \.git/ {
        client_max_body_size 1g;        # push packs
        proxy_request_buffering off;    # stream packs, don't spool to disk
        proxy_read_timeout 900s;        # >= the app's 10-min git timeout
        proxy_pass http://gitstack;
    }

    location ~ ^/api/v1/repos/.*/events$ {
        proxy_buffering off;            # SSE
        proxy_read_timeout 1h;
        proxy_pass http://gitstack;
    }

    location / {
        limit_req zone=general_req burst=100 nodelay;
        client_max_body_size 8m;
        proxy_pass http://gitstack;
    }
}
```

## Caddy reference

```caddyfile
git.example.com {
    # Caddy sets X-Forwarded-For from the peer address by default and
    # ignores inbound XFF unless trusted_proxies is configured — keep it
    # that way.
    reverse_proxy gitstack:8080 {
        flush_interval -1          # stream SSE + git responses
        transport http {
            read_timeout  15m
            write_timeout 15m
        }
    }
    request_body {
        max_size 1GB               # git push packs; app caps JSON at 4MiB itself
    }
    # Rate limiting needs the caddy-ratelimit plugin; mirror the nginx
    # tiers: 2 r/s burst 60 on /auth/* and /api/v1/auth/*, ~50 r/s on the
    # rest.
}
```

## Sizing note

The git caps assume roughly a 4-core, 8 GiB host (each `git upload-pack`
can hold a core and tens of MiB while packing). On substantially larger
hardware, revisit `defaultGitMaxProcesses` in
`internal/server/httpapi/git_governor.go`; the per-repo/per-principal
ratios can stay as they are.
