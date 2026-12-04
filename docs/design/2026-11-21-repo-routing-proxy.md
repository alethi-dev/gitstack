# Repo routing: a proxy in front of the servers

Status: planned, not started (2026-11-21). Build it when it is needed (see
[When](#when)), not before.

## The problem

A server serves a repo from its own cache, which it fills from the bucket
on the repo's first request. With several servers and requests spread at
random, every server ends up downloading and storing every repo: N times
the disk, and a slow first request for each repo on each server. These are
[known limits](2026-10-17-cloud-storage.md#known-limits-and-the-plan-for-each)
3 and 4.

Routing is for speed and disk only. Correctness never depends on it: every
write takes the repo's lease, whichever server it runs on.

## When

When the gitstack service runs more than one server all the time, and
either:

- all repos together outgrow one server's cache budget
  (`GITSTACK_STORAGE_CACHE_BUDGET`, 3 GiB on gitstack.sh today), or
- first requests after a deploy or a scale-up are measurably slow
  (`storage_cache_request_cold_fills` in `server_health`).

With one server none of this is needed. Self-hosters run one server and
never need the proxy.

## The plan

A small proxy service sits between Railway's edge and the gitstack servers,
on Railway's private network. It sends each repo's requests to the same
server, and everything else to any server.

1. **The repo key.** The proxy reads it from the path:
   - `/api/v1/repos/{ns}/{name}/...` (the API, including the live-update
     stream at `.../events`)
   - `/{ns}/{name}.git/...` (git: `info/refs`, `git-upload-pack`,
     `git-receive-pack`)
   - `/{ns}/{name}/...` (repo and review pages)

   The key is `{ns}/{name}`, with `.git` stripped. A path whose first two
   segments are not a repo (`/settings/profile`, say) still hashes to some
   server, which is harmless. Requests with no second segment go to any
   server.
2. **Finding the servers.** The proxy looks up `gitstack.railway.internal`
   every few seconds. Railway answers with one address per running copy of
   the service (see [Check first](#check-first)). Addresses change on every
   deploy, so the proxy must re-resolve on a timer and never cache an
   answer for the life of the process.
3. **Choosing one.** Consistent hashing on the repo key over the healthy
   servers, so a server joining or leaving moves only about 1/N of the
   repos. Prefer hashing with a load bound (HAProxy's
   `hash-balance-factor`), so one very busy repo cannot pin a server while
   the others idle.
4. **Health.** The proxy checks each server's `/api/v1/ready`. A new server
   gets traffic only once it is ready (booted and warmed). A draining
   server fails the check at SIGTERM and leaves the rotation before it
   stops, so its repos move while it still finishes its open requests.
5. **Streaming.** Clones, pushes and the live-update stream are long
   responses. The proxy must stream both ways without buffering and allow
   long idle times on the event stream.
6. **The proxy's own uptime.** It is stateless: run two copies behind
   Railway's edge, so the proxy is not a single point of failure.

Candidates: HAProxy (`server-template` with a DNS `resolvers` section,
`balance hdr`/`uri` with `hash-type consistent`) or Caddy (`dynamic`
upstreams with a refresh interval, `lb_policy` on a hashed key). Both are
configuration, not code. The repo key needs a small rewrite rule in either
(a captured path prefix hashed as the key).

## Check first

Before building, on a gitstack service scaled to two copies:

1. `gitstack.railway.internal` returns one address per copy. This is what
   Railway staff and users report on Railway's forum
   ([internal node discovery](https://station.railway.com/questions/internal-node-discovery-b7d7c286),
   [load balancing over the private network](https://station.railway.com/questions/load-balancing-over-the-private-network-139d4dac)),
   but Railway's docs do not say it outright
   ([how private networking works](https://docs.railway.com/networking/private-networking/how-it-works)).
2. Each copy's `/api/v1/ready` is reachable at its own address on the
   private network.
3. A copy that is draining drops out of DNS, or at least fails its ready
   check, before it stops.

If (1) fails, the servers register themselves instead (a row per server in
Postgres with its private address, renewed every 10 seconds like
`job_leases`), and the proxy reads that list. That brings back most of the
custom code, so reconsider the alternative below.

## Considered and not chosen

- **The servers forward to each other.** Each server finds a repo's home
  from a Postgres list of live servers and forwards the request there. It
  needs no extra service and skips the hop for 1/N of requests, but it is
  a heartbeat table, the choosing code, a streaming forwarder and a deploy
  handoff, all ours to write and test. The proxy moves all of that into
  configuration.
- **Railway's own load balancing.** It has no repo affinity, and Railway
  does not balance private traffic between copies at all.

## Also needed for two servers all the time

Routing is one of the pieces listed in
[no volume, "Not in step 7"](2026-11-15-no-volume.md#not-in-step-7). Live
updates across servers are built; moving the remaining in-memory stores
(sign-in states, pending signups, CLI handshakes, rate limits) to Postgres
is not.
