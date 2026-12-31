# Beamd

Self-hostable, instant-URL tunnel for multi-app dev. One command turns a
locally-running app into a stable HTTPS URL on your own domain — a distinct
subdomain per app. Built for the AI-agent workflow: agent runs `npm run dev`,
calls one tool, gets back a working URL.

```
$ beamd open 3001 --as api
https://api.beam.example.com
```

By default tunnels live at `<name>.<base>`. On a shared edge you can
*namespace* each developer under their own `<name>.<slug>.<base>` zone — see
[Onboarding](#5-onboard-a-developer); it's opt-in, not required.

## Status

Launched and generally available. See [`prd.md`](prd.md) for the spec and
[`TASKS.md`](TASKS.md) for the implementation checklist + open deferred work.

## How it works (operator view)

```
[ Internet ]
     │ public HTTPS :443/tcp
     ▼
[ beamd ]  ─── ACME DNS-01 ──▶  [ DNS provider (e.g. Cloudflare) ]
     ▲  hosted/opt-in tunnel: QUIC :443/udp
     │  self-host default + fallback: TLS + tuned yamux :443/tcp
[ beamd client (+ background agent) ]
     │
     │  loopback
     ▼
[ developer's local apps :3001, :3002, ... ]
```

- You run **one** `beamd` process on a server with a public IP.
- You point a domain (e.g. `beam.example.com`) at it.
- You hand out tokens. By default a token is **flat** — its tunnels live at
  `<name>.beam.example.com`, and beamd issues `*.beam.example.com` from
  Let's Encrypt (DNS-01 against your provider).
- The developer runs `beamd open 3001 --as api` and gets
  `api.beam.example.com` routed to their laptop's port 3001.
- **Optional — multi-tenant:** give a token a *slug* (`beamd add-developer
  --slug turing`) and that developer's tunnels are namespaced under
  `*.turing.beam.example.com` instead, so untrusted developers can't collide
  on names. Most self-hosters don't need this.

## Quickstart (operator)

> **For a step-by-step walkthrough from "I have nothing" to "my tunnel
> works in the browser",** see [`docs/setup.md`](docs/setup.md). It
> covers domain registration, Cloudflare setup, server provisioning,
> tokens, and verification at every step.

This section is the condensed version, assuming you're already
comfortable with Linux/Cloudflare/DNS.

The walkthrough uses **Cloudflare** as the DNS provider and
**Let's Encrypt** for certificates. Other libdns providers slot in the
same way (PRs welcome — see `internal/dns/dns.go`).

### 1. DNS setup

In Cloudflare:

1. Add your domain as a zone (e.g. `example.com`). Your `base_domain`
   can be that apex (`example.com`) **or any subdomain of it**
   (`beam.example.com`, `tunnel.dynami.sm`, …) — beamd auto-detects
   which Cloudflare zone owns `base_domain`, so you don't need a
   dedicated domain.
2. Create an **API Token** with permission `Zone → DNS → Edit` scoped
   to that zone. Copy the token.
3. Create one A record pointing `base_domain` at the server:
   `beam.example.com  A  <your beamd server IP>` (use name `@` if
   `base_domain` is the zone apex). Keep it **DNS only** (gray cloud),
   not proxied.

Tunnel DNS is created automatically by `beamd provision-dev`, relative to the
detected zone (so subdomain `base_domain`s work): `*.beam.example.com` for a
flat edge, or `*.<slug>.beam.example.com` per developer when you namespace.

### 2. Install

`beamd` is one binary — same one for the edge (`beamd serve`) and the client
(`beamd open`). Pick whichever install fits:

```
# macOS and Linux
curl -fsSL https://www.beamd.ai/install.sh | sh

# npm (also for bundling into a Node app)
npm i -g @beamd/cli     # or without installing: npx @beamd/cli <cmd>

# Docker (for running the edge)
docker pull ghcr.io/treyhuffine/beamd:latest

# Prebuilt binaries: https://github.com/treyhuffine/beamd/releases
```

The full release workflow publishes the Docker image and builds the versioned
GitHub download archives. Pushing a Git tag alone does not publish those artifacts.

Or build from source (needs Go 1.26.12 or a newer patched Go release):

```
git clone https://github.com/treyhuffine/beamd && cd beamd
make build          # → bin/beamd, bin/beam-testapp
```

### 3. Configure

Copy [`example/beamd.yaml`](example/beamd.yaml) to
`/etc/beamd/beamd.yaml` and edit:

```yaml
base_domain: beam.example.com
edge_ipv4: 203.0.113.10         # this server's public IPv4
listen_https: ":443"
listen_quic: ":443"
disable_quic: true             # permanent self-hosted default
acme_email: ops@example.com
dns_provider: cloudflare
dns_provider_creds: ""          # better: leave blank, set via env var
token_store: "file:/etc/beamd/tokens.json"
data_dir: /var/lib/beamd
```

Set the Cloudflare token in the environment instead of writing it to
disk in the YAML:

```
BEAMD_DNS_PROVIDER_CREDS=<your-Cloudflare-API-token>
```

Create `tokens.json` — one entry per token, mapping it to a **slug**. An
empty slug `""` is flat (tunnels at `<name>.<base>`); a non-empty slug
namespaces that token under `<name>.<slug>.<base>`:

```json
{
  "<long random token>": "",
  "<another random token>": "turing"
}
```

(Or skip the manual file and use `beamd add-developer` — it mints the token
and provisions DNS + cert in one step. See [Onboarding](#5-onboard-a-developer).)

### 4. Run

```
sudo beamd serve --config /etc/beamd/beamd.yaml
```

`:443` needs root or `CAP_NET_BIND_SERVICE`. For a non-root install use
`setcap cap_net_bind_service=+ep /usr/local/bin/beamd`.

Publish and permit both `443/tcp` and `443/udp` before enabling QUIC. On Linux,
persist `net.core.rmem_max=7340032` and `net.core.wmem_max=7340032` on the host
(not only in a container). The documented 2 GiB edge uses
`GOMEMLIMIT=1400MiB`. QUIC is disabled by default for self-hosted edges; use
`BEAMD_DISABLE_QUIC=false` only when explicitly opting that edge into QUIC.

### 5. Onboard a developer

**Flat (default)** — tunnels at `<name>.beam.example.com`:

```
beamd provision-dev --config /etc/beamd/beamd.yaml
```

Writes `*.beam.example.com  A  203.0.113.10` to your DNS provider and
pre-warms the `*.beam.example.com` cert (Let's Encrypt, DNS-01). Hand the
developer a token from `tokens.json` (one mapped to `""`).

**Namespaced (opt-in)** — give each developer their own zone, so untrusted
developers can't collide on names:

```
beamd provision-dev --slug turing --config /etc/beamd/beamd.yaml
```

Writes `turing.beam.example.com` + `*.turing.beam.example.com` and pre-warms
`*.turing.beam.example.com`. That developer's token must map to `turing`.

> Prefer one command? `beamd add-developer [--slug <name>]` mints the token,
> writes it to `tokens.json`, and provisions DNS + cert together.

## Quickstart (developer)

On the hosted service, one command is the whole setup:

```
npx @beamd/cli open 3000
# → https://my-app-acme.beamd.run
```

The first time, a page opens in your browser where you approve the computer and,
if you're new, create your account. Then the link is live. Over SSH, open the
printed link on any device. A coding agent gets the link to pass on to you, and
runs the same command again once you've approved it.

On your own edge, log in with the token from your operator:

```
beamd login --server beam.example.com --token <token-from-operator>
beamd open 3001 --as api
# → https://api.beam.example.com
#   (runs in the foreground; Ctrl-C to stop — like ngrok)
```

Your app works on its default address. The client reaches it on `127.0.0.1` or
`::1`, so a dev server on `localhost` needs no `--host` flag. While nothing answers
on the port, `beamd open` says so, and a visitor with a browser sees a page that
says the app isn't running instead of a bare error.

By default `open` runs in the **foreground** and holds the tunnel until you
press Ctrl-C, close the terminal or stop the command any other way. It prints
each visit as it comes in, except for scripts, styles, images and fonts that
loaded fine. `--quiet` turns that off.

Add **`-d` / `--detach`** for a link that stays open until you run `beamd close
<name>`. A background agent holds it, under systemd on Linux and launchd on
macOS, so it doesn't end with the terminal, the script or the coding agent that
opened it. After a crash, an update or a restart of the computer the agent brings
its links back with the same URLs. Your app has to be running for them to work.

- On Linux this turns on lingering for your user (`loginctl enable-linger`), so
  the agent runs while nobody is logged in.
- Where there is no systemd or launchd, as in most containers, the agent is an
  ordinary background process. After a restart, the links return with the next
  `beamd open -d` or `beamd reload`. `BEAMD_NO_SERVICE=1` gives you that anywhere.
- `beamd status` says whether the agent starts with the computer, and `beamd
  logout` closes the links and removes the agent.

`beamd list` shows every tunnel your account has open on this computer, and
`beamd close` closes any of them. For one in a terminal, that stops the command
too. `beamd logs [name]` shows the last 200 visits to them, and `-f` keeps watching.
These visits are only kept in memory, without the part of an address after `?`. Both kinds survive network blips: the client reconnects and replays your
registrations.

With a hosted account, the terminal also shows what is on the website:

```text
beamd list --all             the links open on your other computers too
beamd logs web --since 2d    past visits, also to closed links
beamd usage                  this month's data, and which links used it
beamd plan                   the plans, and Stripe's page to pay for one
```

Each takes `--json`. On a self-hosted edge they say that there is no website to ask.

A self-hosted/pasted-token account defaults to `tcp`. A hosted device-login
account defaults to `auto`, which tries QUIC and falls back to tuned TCP; the
hosted edge enables QUIC only after its qualification and production pilot.
Legacy accounts with no kind and standalone client configs also default to
`tcp`. An explicit account/profile transport overrides that product default,
and `BEAMD_TRANSPORT=auto|quic|tcp` overrides both. Forced `quic` and `tcp` are
primarily diagnostic modes. After changing an override, run `beamd reload`.
Managed paid API-key/automation configs should persist `transport: auto`
explicitly because they are otherwise indistinguishable from OSS token configs.
Preflight each path with:

```text
beamd check --transport tcp
beamd check --transport quic
beamd status
```

If QUIC misbehaves, set the agent to `BEAMD_TRANSPORT=tcp` and reload. The
independent edge-wide rollback is `BEAMD_DISABLE_QUIC=true` plus an edge
restart.

Add `--json` to `open` / `list` / `close` / `status` for machine-readable
output (one object/array, nothing else) — see
[`docs/agent-api.md`](docs/agent-api.md) for driving beamd from another
program.

### Updating

```
beamd upgrade           # get the newest version, the way you installed Beamd
beamd upgrade --check   # only look
```

Links held in the background move to the new version and are back within seconds,
with the same URLs. A command that holds a link in a terminal keeps its version
until you stop it.

Beamd says when a newer version is out, at most once a day and on stderr. Nothing
updates by itself. `npx @beamd/cli@latest` is always the newest version.

### Naming the tunnel

A link is named after your project:

| Where you are | Name |
| --- | --- |
| `~/code/my-app` | `my-app` |
| `~/code/my-app/apps/web`, with its own `package.json` | `my-app-web` |
| a git worktree of `my-app` on the branch `ada/fix-login` | `my-app-fix-login` |

A second app in the same place gets the port added (`my-app-3001`), and outside a
project, as in your home folder, the name is the port. Set it explicitly, or derive
it another way:

```
beamd open 3001 --as api       # → api.<base>
beamd open 3001 --as "My App"  # → my-app.<base>
beamd open 3001 --from port    # → 3001.<base>
```

`--name` is the same as `--as`.

`--from` sources: `port`, `dir` (folder name), `repo` (git repo
name), `branch` (current git branch), `worktree` (`<branch>-<repo>` when in a
linked git worktree on a non-`main`/`master` branch, else the repo name).
`--as` (literal) wins if you pass both. To name every link after its port, put
`defaults: {from: port}` in `~/.beamd/config`.

### Accounts — many edges, no logout churn

Stay logged into several edges at once; each is an **account**, keyed by its
server (the kubectl / `gh auth` model):

```
beamd login                     # hosted: approve in your browser; edge + orgs assigned automatically
beamd login --server acme.com   --token <T>   # self-host / OSS: pass the edge + token
beamd accounts                  # list them; * marks the current
beamd open 3001 --server acme.com   # one-off override (any command takes --server)
beamd logout --server acme.com  # remove one
```

On the **hosted** service, `beamd open` and `beamd run` log you in on the way when
the computer has no login. A bare `beamd login` does the same without opening a
link. The edge is assigned for you — `--server` is the **self-host opt-out**. The first
account becomes current; `BEAMD_SERVER=<edge>` overrides per-shell.

### Scope (org) — one login, many orgs

On a hosted edge you belong to one or more **scopes** — your personal namespace
plus any teams. Scope is a *selector*, not a separate login: pick it per
command, per project, or set a standing default.

```
beamd orgs                      # list the orgs your account can act in
beamd default acme              # your standing default scope (personal until set)
beamd open 3001 --scope beta    # one-off override
beamd whoami                    # show the resolved account + scope
```

Precedence: `--scope` > a project `beamd.yaml` `scope:` > `beamd default` > personal.
A self-hosted OSS edge has no scopes — your token fixes the namespace.

### Project config (`beamd.yaml`)

Pin the right edge + scope + name to a repo so `open` / `run` need zero flags.
Create it with `beamd link` (interactive, like `vercel link`), or by hand:

```yaml
# beamd.yaml
server: acme.com   # which edge (account)
scope: acme        # which org (hosted; omit for an OSS edge)
from: repo         # how to name the tunnel (or `name: <literal>`)
```

beamd walks up from the cwd to find it; a gitignored `beamd.local.yaml`
overrides it (like `.env` / `.env.local`). A `beamd.yaml` references an edge +
scope — **never a token** — so it's safe to commit.

**Multiple apps?** Add a `services:` map so each gets its own URL by name:

```yaml
# beamd.yaml
server: acme.com
scope: acme
services:
  api: 3000
  web: 8080
```

```bash
beamd open api     # → api-acme.acme.com   (port 3000)
beamd open web     # → web-acme.acme.com   (port 8080)
beamd open         # in this repo, lists the services to pick from
```

The service name becomes the label (override with `--as`). `beamd link
--services api=3000,web=8080` writes the block for you.

### Start an app and open its link (`beamd run`)

```
beamd run                      # the dev script in package.json
beamd run dev:web              # another script
beamd run next dev             # any command
beamd run --as api go run .    # with a name you choose
```

It finds the port by looking at what the command opened, so it doesn't matter
which one your app uses or what else runs on port 3000. Next.js, Vite and other dev
servers that look for a free port themselves keep their usual one. Anything else gets
a port in `$PORT` that stays the same for the project. `--port 4000` sets it yourself.
A script that starts several apps gets the link for the website, and `run` lists
the others.

It works in a `package.json` script, so `npm run dev` always comes with a link:

```json
"dev": "beamd run next dev"
```

There the app starts even when a link isn't possible: offline, in CI, or on the
computer of someone who doesn't use Beamd. `BEAMD=0 npm run dev` leaves the link out.

`run` also sets `$BEAMD_URL` to the public URL, allows the link's address in Vite,
and finds programs in `node_modules/.bin`. Ctrl-C closes the link and stops
everything the command started.

### Open the app that's running

`beamd open` without a port opens the app that runs from the folder you're in. With
several it asks which one, and it never opens a helper of your editor or a database.

When nothing runs there yet, it offers to start your project's dev script. Outside a
project it lists the apps that run from your other folders. It asks before it opens
any of them. In a script or for a coding agent, it prints the commands to choose from.

`beamd open --sample` gives a sample page a link, for when you have no app at hand.

### Coding agents

An agent that can run commands needs nothing but the CLI. Teach it once with the
Beamd skill, for Claude Code, Codex, Cursor and others:

```
npx skills add beamd.ai -g
```

It covers opening a link with `--json`, passing on the approval link the first time,
starting the app with `beamd run`, team workspaces and cleaning up. `-g` installs it
for every project. The file is [`skills/beamd/SKILL.md`](skills/beamd/SKILL.md), and
beamd.ai serves the one on `main`.

### MCP server

For an agent that can't run commands, or whose commands have no network access,
Beamd is an MCP server too. Your agent starts it on your computer with:

```
beamd mcp
```

It gets four tools, each the same as a command:

- `expose_port(port, name?)` → `https://...`  (= `beamd open`)
- `remove_tunnel(name)`  (= `beamd close`)
- `list_tunnels()`  (= `beamd list`)
- `whoami()`  (= `beamd whoami`)

The server starts without a login. The first tool call on a new computer returns a
link for a person to approve, and the agent calls the tool again afterwards.

## Configuration reference

Every field in `beamd.yaml` can be overridden by the matching
`BEAMD_<UPPER_SNAKE_CASE>` env var (e.g. `BEAMD_DNS_PROVIDER_CREDS`).

| Field | Required | Notes |
|---|---|---|
| `base_domain` | yes | e.g. `beam.example.com` |
| `edge_ipv4` | yes for `provision-dev` | Public IPv4 this beamd is reachable at |
| `edge_ipv6` | no | Optional IPv6 target |
| `listen_https` | yes | Public ingress + ALPN-demuxed client control. `:443` in prod, `:8443` in dev |
| `listen_quic` | defaults to the HTTPS host/port | QUIC tunnel UDP listener; ignored completely while QUIC is disabled |
| `disable_quic` | defaults to true | Permanent compiled/self-hosted default and edge-wide QUIC kill switch. The hosted deployment explicitly sets false after its rollout gates pass. Disabled mode does not bind UDP or read QUIC keys |
| `max_sessions_total` | defaults to 64 | Resource guard for connected clients; positive overrides up to 4096 |
| `max_sessions_per_workspace` | omitted/0 = full total when self-hosted; 75% with HTTP token store | Connected clients one workspace may have; positive = operator override |
| `max_streams_total` | defaults to 256 | Requests in flight across the edge. A WebSocket or long download holds a slot |
| `max_streams_per_workspace` | omitted/0 = full total when self-hosted; 75% with HTTP token store | Requests in flight for one workspace; positive = operator override |
| `max_streams_per_session` | defaults to 128, which is also the maximum | Requests in flight at once for one client. Agents older than 0.0.9 get 64 |
| `stream_wait_ms` | defaults to 2000; maximum 30000 | How long a request waits for a free slot before it gets a 503. `-1` turns waiting off |
| `max_pre_auth_sessions` | defaults to 32 | Clients that may be logging in at once |
| `transport_memory_mb` | defaults to half of the machine's memory; at least 128 | Most memory the edge may use for data that slow visitors haven't taken yet. See [Capacity](#capacity) |
| `acme_email` | yes | Contact address registered with Let's Encrypt |
| `acme_ca` | no | ACME directory URL. Blank = LE prod. `off` = self-signed (dev only) |
| `dns_provider` | yes | One of: `cloudflare`, `stub` (more on the way) |
| `dns_provider_creds` | provider-specific | Cloudflare: `Zone:DNS:Edit` API token |
| `dns_zone` | no | Registered zone to write records in. Blank = auto-detect from `base_domain` (recommended). Set to skip the lookup, e.g. `dynami.sm` when `base_domain` is `tunnel.dynami.sm` |
| `token_store` | yes | `file:<path>` (JSON `{token: slug}` map), or `memory:` for tests |
| `data_dir` | defaults to `/var/lib/beamd` | Where beamd persists state — cert cache, ACME account, and per-tunnel bandwidth totals (`bandwidth.json`) |
| `max_tunnels_per_token` | defaults to 0 (unlimited) | Self-hosted tunnel quota across all clients of a workspace. Zero or negative = unlimited; positive = cap. An explicit existing 25 stays 25. HTTP token stores use the grant's positive `max_tunnels`, then a positive configured cap, otherwise a safe fallback of 25 |
| `max_request_body_bytes` | defaults to 32 MiB (`33554432`) | Per-request public body cap; oversized requests get HTTP 413. Set `-1` to disable |
| `home_url` | no | Where a visit to the bare `base_domain` goes, path included. With `https://example.com`, `/abuse` on the base domain leads to `https://example.com/abuse`. Empty answers 404 |
| `releases_url` | no | The releases page this edge reads the newest version of beamd from, to tell clients that are behind, such as `https://github.com/treyhuffine/beamd/releases`. Empty: the edge contacts nobody and tells clients its own version |
| `preview_embed` | defaults to false | Strip `X-Frame-Options` + CSP `frame-ancestors` from tunnel responses so previews embed cross-origin in an iframe |

### Capacity

Self-hosted edges have no tunnel quota by default. Set
`max_tunnels_per_token: 0` (or remove the field) to remove an old quota; a
positive number sets one; any negative value also disables the quota. There is
no bandwidth cap. Resource guards still
bound connected clients and concurrent requests so the process can stay up.

The defaults remain 64 connected clients and 256 concurrent requests on every
machine. A self-hosted workspace can use the full totals; HTTP token stores
default to 75% per workspace. Set positive totals to raise capacity after
checking memory and workload. The client default stays fixed because the
memory detector can miss nested cgroup v1 limits and is not a safe basis for
raising connection admission automatically.

`transport_memory_mb` sizes receive windows for slow readers. It covers buffered
data, **not total process memory or idle connections**. When raising client
capacity, allow
1 MiB per client separately and keep headroom for the OS, TLS handshakes, request
metadata and logs. This is an allowance, not an operating-system memory ceiling.
The per-client stream maximum (128),
pre-auth login guard (32), 32 MiB request-body default and handshake guards stay
in place because they bound work and memory, rather than plan entitlements.

Every `beamd run` and foreground `beamd open` has its own connection. Detached
`beamd open -d` tunnels share the agent connection for the selected account and
workspace. Unlimited tunnels does not remove connection or active-request
resource guards. On `over_limit`, self-hosted errors name the setting to change;
hosted errors link to the dashboard when one is configured.

A window is how much of one response can be on its way at a time. Every request
gets the same one, however many clients are connected. Allowing twice as many
requests at once halves it, which slows a single large download from a client
far away. Measured with `transport_memory_mb: 2048` and 40 ms round trips:

| `max_streams_total` | One download over QUIC | Over TCP |
|---|---|---|
| 512 | 42 MB/s | 23 MB/s |
| 1024 | 25 MB/s | 12 MB/s |

If the windows no longer fit in memory, the edge refuses to start and says which
settings to change. The sizes are logged at startup as `quic_stream_window_bytes`
(up to 16 MiB) and `yamux_stream_window_bytes` (TCP, up to 4 MiB). Setting
`BEAMD_YAMUX_STREAM_WINDOW_BYTES` overrides the TCP one.

`scripts/perf-edge.sh` measures an edge on a virtual machine of the size you
choose. [`docs/production-stream-capacity.md`](docs/production-stream-capacity.md)
has the numbers for 2 CPUs and 4 GB.

## DNS providers

The cert layer uses [libdns] under the hood for DNS-01 ACME
challenges. The OSS binary currently compiles in:

- `cloudflare` (reference)
- `stub` (in-memory, for tests / dev)

Adding more (Route53, DigitalOcean, Hetzner, GCloud DNS, Gandi) is one
import + one switch case in `internal/dns/dns.go` — PRs welcome.

[libdns]: https://github.com/libdns

## Build / develop

```
make build         # produces bin/beamd, bin/beam-testapp
make test          # runs all unit + e2e tests
make run-server    # runs beamd against example/beamd.yaml
make smoke-test    # spins up beam-testapp + drives it through your tunnel
```

The privileged B4 protocol qualification is deliberately separate from normal
CI. On the Linux qualification host:

```text
scripts/perf-netem.sh build
sudo scripts/perf-netem.sh run
```

Pass a non-system traffic-control build only with
`sudo env TC_BIN=/absolute/path/to/tc scripts/perf-netem.sh run`.

The harness gives its beamd fixture processes an empty temporary HOME, so it
is safe to launch from systemd with no HOME and never reads the operator's
accounts or credentials.

It records immutable TCP, QUIC, and same-protocol direct evidence under
`test/perf/results/` and fails closed through `test/perf/b4_analyze.py`.

Cutting a release (npm + binaries + Docker + `go install`): see
[`docs/releasing.md`](docs/releasing.md).

## Smoke-testing a real deployment

After [setup](docs/setup.md), `make smoke-test` exercises the proxy path
end-to-end against your live edge: header forwarding, body
round-tripping, response-size correctness, latency tolerance. One-line
pass/fail per check, cleanup on exit.

See [`docs/post-manual-testing.md`](docs/post-manual-testing.md) for
the full "what to do after smoke testing passes" playbook —
release-tag workflow, the highest-value gaps left in the test suite,
and the Tier 2 / Tier 3 decision tree.

## License

Apache 2.0.
