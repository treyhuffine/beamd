# Changelog

All notable changes to beamd are documented here. The format is based on
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/).

## [Unreleased]

## [0.0.21] - 2027-01-01

### Changed

- On Free, `beamd plan` and `beamd usage` also give the address of the billing page on
  the website.

## [0.0.20] - 2026-12-31

### Added

- **`beamd usage`** shows how much of your plan's data this month used, when it starts
  over, and which links used it.
- **`beamd plan`** shows the plans. `beamd plan basic` opens Stripe's page to pay for
  one, and waits until the payment went through. A script or a coding agent gets the
  page's address instead. `beamd plan --manage` is for changing or cancelling it.
- **`beamd list --all`** adds the links that are open on your other computers.
- **`beamd logs` looks back in time.** `--since 2d` and `-n 200` go further back, `--all`
  covers every link in the workspace, and a name works after its link was closed.
- **A warning when Free data runs low.** From 80% on it comes with the next link you
  open, in `beamd status`, and in the terminal of a link that's open. `--json` has it as
  `notice`.

  All of these need a hosted account and take `--json`.

### Changed

- **When Free data has run out, Beamd says that**, with the day your links open again
  and how to open them now. Before, it listed everything that could be wrong with your
  login. Older versions show the new text too.
- After you pay for a plan with `beamd plan`, closed links on that computer come back
  right away instead of within 5 minutes.
- `beamd list` says why links are unhealthy when the workspace can't open any.
- Errors of `beamd open -d` and the MCP server no longer start with `502 Bad Gateway:`
  or `409 Conflict:`. The codes behind it, such as `name_taken`, are the same.
- The edge can pass on a `notice` and the reason for a refusal from the web app. See
  `docs/hosted-mode.md`.

### Fixed

- `beamd open -d` waited 5 seconds before it showed that the edge refused the login.

## [0.0.19] - 2026-12-31

### Added

- **`beamd open` helps when no app runs in this folder.** In a project, it offers to
  start the dev script and open its link. Anywhere else, it lists the apps that run
  from your other folders, and you pick one. A script or a coding agent gets the same
  list as commands.
- **`beamd open --sample`** gives a sample page a link, to try Beamd without an app.
  The first time on a computer where nothing runs, `beamd open` offers it.

## [0.0.18] - 2026-12-29

### Added

- **`npx skills add beamd.ai -g`** teaches your coding agent to use Beamd, in every
  project. The first link on a computer mentions it, once, unless the skill is already
  there. The old address of the skill, `treyhuffine/beamd`, keeps working.

### Fixed

- **Links stay up on networks that close quiet connections.** Some networks hang up
  when nothing has arrived from the server for 20 seconds. The link dropped each time
  nobody visited and came back about a second later, all day long. The edge now sends
  a small signal every 10 seconds. Only the edge has to be updated, every version of
  the client answers it.
- A background agent that is told to stop the instant it starts now stops. Before, it
  could miss that and keep running.

## [0.0.17] - 2026-12-26

### Added

- **`beamd run` on its own starts your project's dev script** and opens its link.
  `beamd run dev:web` runs another script, and the `--` in front of a command is no
  longer needed: `beamd run next dev`.
- **`beamd run` works in a `package.json` script**, as in `"dev": "beamd run next dev"`.
  There the app starts with or without a link: offline, in CI and for someone who
  isn't logged in. `BEAMD=0` leaves the link out.
- **`beamd open` without a port** opens the app that runs from the folder you're in.
  With several it asks which one.
- `--name` does the same as `--as`, and `beamd open` takes `--port`.
- **`beamd open` shows visits as they come in**: the time, method, status, how long
  the app took and the path, without the part after `?`. Scripts, styles, images and
  fonts that loaded fine are left out. `--quiet` turns it off. It only happens in a
  terminal, never with `--json`.
- **`beamd logs [name]`** shows the last 200 visits to links in the background or in
  another terminal. `-f` keeps watching and `--json` prints one object per line. The
  agent's local API has them at `GET /visits`. They are kept in memory only.
- `beamd open`, `run` and `login` take `--code`, a one-time code from the website that
  logs the computer in without a second approval. A code that was used or is too old
  leads to the usual approval.
- `beamd close` takes a port as well as a name.
- A hosted edge tells its control plane which links a workspace has open, at
  `/internal/open-links` on its own domain and with their shared secret.

### Changed

- **`beamd run` finds the port by looking at what the command opened.** It used to
  wait for `$PORT`, so `beamd run -- npm run dev` gave up on a Vite project after 30
  seconds. It now works with any script, also one that starts a website and an API.
  It no longer stops an app that takes long to start, except with `--json`.
- Dev servers that look for a free port themselves, such as Next.js and Vite, keep
  their usual port under `beamd run`. Other apps get one in `$PORT` that stays the
  same for the project instead of a random one. `--port` sets it, as before.
- **Links are named after your project instead of the port**: the top folder of its
  git repository, or the folder you're in. A package in a monorepo and a linked
  worktree add theirs, as in `my-app-web` and `my-app-fix-login`. A second app in the
  same place gets the port added, as in `my-app-3001`. Outside a project the name is
  still the port. A background link that has its port as its name keeps it.
  `defaults: {from: port}` in `~/.beamd/config` brings the old names back.
- Names are cleaned up instead of refused: `--as "My App"` becomes `my-app`.
- For Next.js, `beamd run` suggests an `allowedDevOrigins` line that reads the link's
  host from `BEAMD_URL`. It fits every branch and everyone on the project, and it
  allows that link only, where `*.beamd.run` would allow every link on the server.
- `beamd open` says that `-d` keeps the link open in the background.
- A hosted edge notices a renamed workspace or a new custom domain within 15 seconds
  instead of 5 minutes. When its control plane doesn't answer, it keeps the
  addresses it knew.

### Fixed

- Pressing a key no longer freezes an app under `beamd run`. Dev servers read keys
  from the terminal, and the system suspended them for it.
- When two apps have the same port, one on `127.0.0.1` and one on `::1`, the link
  goes to the one from your project instead of always to the first.
- `beamd run` opens the link for apps that refuse requests to `localhost`, such as
  Django with its own `ALLOWED_HOSTS`.

## [0.0.16] - 2026-12-26

### Added

- **`beamd upgrade` gets the newest version**, the way this copy was installed: with
  npm, pnpm, bun or yarn, or by downloading the program and checking it against
  the release's checksums. Links held in the background move to the new version
  and are back within seconds, with the same URLs. `beamd upgrade --check` only
  looks.
- **Beamd says when a newer version is out.** `beamd open` and `beamd run` mention
  it at most once a day, on stderr, and `beamd status` has a line for it. With
  `--json`, all three have an `update` field with the version and the command that
  gets it. The MCP server's `expose_port` adds a second text block after the link.
  Nothing updates by itself. The client learns the version from the edge it's
  connected to, so it contacts nobody else.
- `releases_url` (`BEAMD_RELEASES_URL`) names the releases page an edge reads the
  newest version from. Without it, an edge contacts nobody and tells clients its
  own version, so the clients of a self-hosted edge follow the edge.
- `GET /healthz` and `POST /open` on the agent's local API have `latestVersion`.

## [0.0.15] - 2026-12-26

### Added

- **One command gets you to a live link.** On a computer without a login,
  `beamd open` and `beamd run` open a page in your browser where you approve the
  computer, then open the link. `beamd login` still works on its own.
- **Coding agents can start from nothing.** Without a terminal, the command prints
  a link for a person to approve and exits 2. Running it again finishes the login.
  The waiting login is kept in `~/.beamd/login.json`, so repeated commands share
  one link. When a browser opened on the computer, the command waits up to 45
  seconds for the approval first.
- `beamd mcp` starts without a login. The first tool call returns the link to
  approve as a tool error, and the next call goes on. The background agent starts
  with the first tool call too, instead of with the server.
- `beamd open` tells you when nothing answers on the port, and when a Vite or
  webpack dev server refuses the link's address, with the `beamd run` command that
  fixes it.
- Someone who opens a link in a browser gets a readable page when the app isn't
  running (502) or nothing is open there (404). `curl`, webhook senders and other
  programs get the same bodies as before.
- The edge tells the control plane when a link opens, with a `POST` to
  `/api/internal/tunnel-opened` next to the `token_store` URL. It stops when the
  control plane answers 404 or 405.

### Changed

- The login link has the code in it, so there is nothing to type. The CLI opens it
  in a browser, except over SSH, in CI, with `BROWSER=none` or on Linux without a
  display. With a control plane that doesn't send `verification_uri_complete`, it
  asks for the code as before.
- `beamd login` prints `Logged in as acme (beamd.run:443)` on success, and exits 2
  with the link when there is no terminal. A denied or expired login ends with
  `login: the login was denied` or `login: the link expired before anyone approved
  it`.
- Commands that need a login and can't start one say ``not logged in. Run `beamd
  login` `` instead of `no account configured`.
- The line that `beamd open` and `beamd run` print shows `http://localhost:<port>`
  instead of `http://127.0.0.1:<port>`.

### Fixed

- **Links reach apps that listen on `::1` only**, such as Vite, Angular and Astro
  with their defaults on macOS. The client tries `127.0.0.1` and then `::1`, so
  `--host 127.0.0.1` is no longer needed. `beamd run` waits for either address.

## [0.0.14] - 2026-12-24

### Fixed

- **A link opened with `beamd open -d` stays open until you close it.** It used
  to end whenever its background process did, and coding agents that run commands
  in a systemd scope kill that process at the end of every task. Now the agent is
  a service of your user, under systemd or launchd. It comes back after a crash
  and starts with the computer, and its links return with the same URLs. Where
  there is no service manager they return with the next `beamd open -d` or
  `beamd reload`. `BEAMD_NO_SERVICE=1` turns the service off. Links opened with
  an explicit `--config` are still up to the app that opened them.
- `beamd reload` keeps your background links. It used to drop them.
- `beamd list` shows a link as unhealthy when the edge didn't give it back after
  a reconnect. It only looked at the connection before.
- `beamd logout` closes the account's background links. They used to stay public.

### Added

- `beamd open` without `-d` tells a script or a coding agent that the link closes
  with the command, and how to keep it open.
- `beamd status` shows the background agent's version and whether it starts with
  the computer. After an update, `beamd status` and `beamd open -d` point out an
  agent that still runs the old version.
- The edge logs the version of each client that connects.
- **The base domain can lead to your site.** Set `home_url` and a visit to the
  bare `base_domain` goes there with its path, so someone who looks up the
  domain behind a link can find who runs it and where to report abuse.

## [0.0.13] - 2026-12-23

### Added

- **`beamd list` shows every tunnel your account has open on this computer**,
  including those held by `beamd open` and `beamd run` in a terminal. `beamd close <name>` closes
  any of them. For one in a terminal it does what Ctrl-C does there, so
  `beamd run` also stops the dev server. `list --json` marks them with
  `"foreground": true`. The MCP tools `list_tunnels` and `remove_tunnel` do the
  same.
- **Restarting the edge no longer fails visitors.** With the new units in
  `example/systemd`, systemd keeps the ports open during a restart, and visitors
  to a link that was open wait up to 10 seconds for it to return. See
  `docs/restarts.md`.

### Fixed

- **Stopping the command always closes its tunnel.** When beamd was installed
  from npm and a script or a coding agent stopped it, only the Node launcher
  ended and the link stayed public. On Node 22.15 and later the launcher now
  becomes beamd. On older versions it passes every stop signal on.
- Closing the terminal window now ends `beamd run` the way Ctrl-C does. The dev
  server used to keep running.
- **The edge stops in about a second instead of 12.** A visitor who left in the
  middle of a response was counted as still there, so from then on every shutdown
  ran into its limit and lost up to a minute of traffic counts. WebSockets, event
  streams and stalled TLS handshakes held it up the same way.
- Requests that a visitor broke off halfway are now in the request log.

### Changed

- On shutdown the edge first finishes requests in progress, for up to 5 seconds
  instead of 10, and only then disconnects its clients.
- **Unlimited self-hosted tunnels by default.** Zero or any negative
  `max_tunnels_per_token` means unlimited; a positive value sets a cap.
  Existing explicit `25` keeps that cap: remove it or set it to `0` and
  restart. Earlier releases (and docs) treated zero/negative values as 25.
  `beamd init` and the example now write 0. `BEAMD_MAX_TUNNELS_PER_TOKEN`
  overrides YAML and is forwarded by the example Docker Compose file.
- Self-hosted workspaces can use the full edge capacity. HTTP token stores
  retain 75% per-workspace defaults and a safe 25-tunnel fallback when neither
  a positive grant nor a positive configured quota is present.
- The resource defaults remain **64 connected clients and 256 streams** on
  every machine. Receive windows continue to size from the memory budget.
  Per-client stream, login, handshake and request-body guards remain.
- Self-hosted `over_limit` errors name the setting to raise. When workspace
  and total client capacity match, the hint points to `max_sessions_total`.
- Added idle-client measurements and a recommendation-only hosted runbook for
  1000 total / 250 clients per workspace. No server settings change on release.

## [0.0.12] - 2026-12-22

### Added

- **Tunnel limits per workspace, from the control plane.** A hosted web app can
  send `max_tunnels` with each workspace in its `verify-token` answer, and the
  edge enforces it across all of that workspace's clients. Without it the edge
  uses `max_tunnels_per_token` (default 25), as before. An optional
  `workspace_id` keeps tunnels, clients and requests on one shared limit
  per resource across workspace renames and aliases.
- **Live credential checks.** The edge asks the control plane about every
  connected client again about once a minute. Revoking a key, pausing a
  workspace or removing a member now ends tunnels that are already open. A new
  `max_tunnels` applies without a reconnect. If the control plane is down or
  answers with an error, tunnels stay up.
- **`beamd` says why a tunnel went away.** When access ends, `open`, `run` and
  `status` name the workspace, the likely reasons and the dashboard, and
  `status --json` and the agent's `/healthz` carry `accessProblem`. The client
  then checks back at most every five minutes, so tunnels return by themselves
  when access does.
- **Fair sharing.** `max_sessions_per_workspace` and `max_streams_per_workspace`
  keep one workspace from taking every slot. They default to three quarters of
  the totals.
- **A short wait instead of an instant 503.** A request that finds every stream
  slot taken waits up to `stream_wait_ms` (default 2 seconds) for one to free
  up. After that it gets the same 503 as before.
- `transport_memory_mb` sets how much memory the edge may use for data that slow
  visitors haven't taken yet. It defaults to half of the machine's memory.
- New metrics: `beam_transport_stream_waits_total`,
  `beam_transport_stream_wait_seconds_total`, `beam_transport_streams_waiting`
  and `beam_credential_rechecks_total`.
- `scripts/perf-edge.sh` load-tests an edge on a virtual machine shaped like the
  hosted server. Results are in `test/perf/results/`.

### Changed

- **Higher default limits:** 64 connected clients (was 8), 256 requests in
  flight (was 128) and 128 per client (was 64). They fit a server with 512 MB of
  memory. The old maximums of 8 clients and 256 requests are gone.
- **Windows are sized from memory.** Each request gets the largest receive window
  that fits `transport_memory_mb`: up to 4 MiB over TCP and 16 MiB over QUIC. It
  depends on `max_streams_total`, not on how many clients are connected. On an
  edge that allows many requests at once, a single large long-distance download
  can be slower than before. `BEAMD_YAMUX_STREAM_WINDOW_BYTES` still overrides
  the TCP window.
- The number of connected clients no longer counts toward the QUIC memory check.
- `over_limit` and `bad_token` messages name the workspace, the limit and what
  to do. The codes are the same.
- When the control plane can't be reached, a new connection is refused with
  `auth_unavailable` instead of `bad_token`. A `404` from `verify-token` now
  counts as unreachable too. Only a `200` with no workspace is a refusal.
- **Slow visitors no longer freeze a tunnel over QUIC.** A few visitors who
  stopped reading a large download could use up a client's whole receive window,
  and every other visitor of that client got a 502. Requests no longer share a
  window, so any number of them can stall without holding up the rest.
- Over TCP, a refused client could sometimes report a closed session instead of
  the edge's reason. It now shows the reason.
- The edge accepts 512 TLS handshakes at a time (was 128), so a page that opens
  hundreds of connections at once is no longer cut short.

### Security

- `X-Forwarded-Port` and `X-Forwarded-Prefix` sent by a visitor are removed
  before a request reaches the tunneled app, like the other forwarding headers.
  Apps that build redirects or links from them could be steered by a visitor.
  The edge sets neither.

## [0.0.11] and earlier

### Added

- **Agent skill:** `skills/beamd/SKILL.md`, installable with
  `npx skills add dynamismlabs/beamd`. Teaches agents the CLI workflow
  (login check, `open -d --json`, `run` for dev servers that reject the tunnel
  host, list/close, team scopes, API keys for CI).

- **Transport (Part B, default-off): QUIC tunnel path with tuned TCP fallback.**
  The edge can listen on `443/udp`, the agent supports `auto|quic|tcp`,
  diagnostics report the selected transport/fallback reason, and either
  `BEAMD_DISABLE_QUIC=true` or `BEAMD_TRANSPORT=tcp` restores the old path.
  Self-hosted/token clients and edges remain TCP/QUIC-disabled by default;
  hosted/session clients use `auto`, with hosted edge activation gated on the
  B4 synthetic suite and production pilot.

### Changed

- **TCP fallback correctness:** restore yamux's five-minute graceful-close
  fallback. The former five-second timer could reset a healthy lossy transfer
  and discard an unread buffered response tail, producing `unexpected EOF`.
- **Shutdown close classification:** the edge no longer sends a competing
  control-stream FIN after claiming a session close, and a parsed shutdown
  notice remains authoritative on the client. This prevents intentional QUIC
  shutdowns from intermittently appearing as local protocol failures during
  automatic TCP rollback.
- **Tunnel liveness diagnostics:** application heartbeat expiry is now
  classified as `idle` instead of `protocol`, and suspend/resume recovery is
  covered over both TCP and QUIC.
- **Transport (A1): tuned yamux stream window.** The yamux per-stream receive
  window now defaults to 4 MiB (up from the 256 KiB library default), lifting the
  `256 KiB / RTT` ceiling on solo transfers. It is set process-wide via the
  `BEAMD_YAMUX_STREAM_WINDOW_BYTES` environment variable (base-10 bytes,
  `262144`–`16777216`) on both the edge and the agent — there is no YAML,
  profile, or account setting. A present-but-invalid value is a fatal startup
  error, and the effective value is logged at edge and agent startup. Deploy the
  edge first, then `beamd reload` the agent. See
  [`docs/transport-performance-spec.md`](docs/transport-performance-spec.md)
  Part A.
