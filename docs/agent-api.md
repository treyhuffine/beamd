# Agent local API (v1)

`beamd`'s **detached** tunnels are owned by a background process — the
**agent** (`beamd agent`). The agent holds the long-lived connection to
the edge and exposes a small HTTP API over a **unix domain socket** so
the CLI and other local programs can drive it. This is the same API the
`beamd open -d` / `close` / `list` / `status` commands use under the hood.

> Most callers should just shell out to the CLI (`beamd open <port> --as
> <name> -d --json`, `beamd close <name> --json`, …) — it spawns the agent
> on demand and prints clean JSON. Talk to this socket directly only when
> you want to avoid the process hop or need an endpoint the CLI doesn't
> surface. **Treat the shapes below as a stable v1 contract.**

## Socket

| | |
|---|---|
| Path | `~/.beamd/agent.sock` (override the dir by running the agent with `--socket <path>`) |
| Permissions | `0600`, owned by the user — filesystem permissions are the only access control; there is no in-band auth |
| Transport | plain HTTP/1.1 over the unix socket (no TLS) |

**Lifecycle.** The agent is started on demand the first time you run
`beamd open <port> -d`. It is *not* started by the read-only commands (`list`,
`close`, `status`) or by connecting to the socket directly.

For an account from `beamd login`, the agent keeps its tunnels in
`~/.beamd/agents/<account>.json` and runs as a systemd user service
(`beamd-<account>.service`) or a LaunchAgent (`ai.beamd.agent.<account>`) where
it can. It comes back after a crash and starts with the computer for as long as
there are tunnels to keep open. While it isn't running, `beamd list` shows the
saved tunnels with `"healthy": false`.

With an explicit `--config` it does none of that: your app decides what to
reopen (see `docs/consuming-beamd.md`).

Foreground tunnels (`beamd open` without `-d`, and `beamd run`) live in their
own process and are **not** visible through this API. `beamd list --json` shows
them next to the agent's, marked `"foreground": true`, and `beamd close <name>`
closes them. Use those two commands if you need all of them.

## Endpoints

### `POST /open`
Bring a local port up as a public URL (idempotent per name). This is
what `beamd open <port> -d` calls.

Request:
```json
{ "port": 3000, "name": "api" }
```
`name` is optional; when omitted it's the port number. (The CLI names links after
the project's folder and always sends the name.) `host` is optional too: `127.0.0.1`
or `::1`, for when another app has the same port on the other one.

Response `200`:
```json
{
  "url": "https://api.turing.tunnel.dynami.sm",
  "name": "api",
  "port": 3000,
  "slug": "turing",
  "baseDomain": "tunnel.dynami.sm",
  "latestVersion": "0.0.16"
}
```
`latestVersion` is the newest version of beamd the edge knows of. Edges that don't
send one leave it out.

Errors: `400` (bad JSON / port out of range), `502` (edge rejected the
register, e.g. `name_taken` or `over_limit`, or access to the workspace ended).
See the error shape below.

### `POST /close`
Tear down one of the agent's tunnels by name. Idempotent. `beamd close <name>`
calls this first, then looks for a foreground tunnel by that name.

Request:
```json
{ "name": "api" }
```
Response `200`:
```json
{ "removed": true }
```
`removed` is `false` when no tunnel by that name was present (still a
success). Errors: `400` (missing `name`).

### `GET /list`
List the agent's detached tunnels.

Response `200`:
```json
[
  { "name": "api", "port": 3000, "url": "https://api.turing.tunnel.dynami.sm", "healthy": true }
]
```
`healthy` is true while the tunnel is registered on a live session to the edge.

### `GET /visits`
The last 200 visits to the agent's tunnels, oldest first. `?after=<seq>` returns only
the ones after that number, for polling. `beamd logs` calls this. They live in
memory, so a restarted agent starts over.

Response `200`:
```json
[
  { "seq": 1, "at": "2026-12-26T10:15:04.21Z", "name": "api", "method": "GET", "path": "/health", "status": 200, "ms": 12 }
]
```
`path` never includes the query string. Scripts, styles, images and fonts that
loaded fine are left out.

### `GET /healthz`
Agent + connection status.

Response `200`:
```json
{
  "status": "ok",
  "version": "0.0.16",
  "latestVersion": "0.0.16",
  "slug": "turing",
  "healthy": true,
  "transport": "quic",
  "configuredTransport": "auto",
  "fallbackCount": 0,
  "reconnectCount": 1
}
```

`version` is the agent's own, which stays the old one after an update until
`beamd reload`, which `beamd upgrade` does for you. Agents before 0.0.14 leave it
out. `latestVersion` is the newest version the edge knows of. `transport` is omitted while
disconnected. `configuredTransport` is always
`auto`, `quic`, or `tcp`. `fallbackCount` and `reconnectCount` are monotonic
for the current agent process. When present, `lastFallbackReason` is one of
`network`, `timeout`, or `handshake`; `lastCloseReason` is a fixed diagnostic
category rather than a raw error. Do not build automation around log text when
these fields are available.

`accessProblem` is present only while the edge refuses this login or key, for
example after it was revoked or the workspace was paused. It is a sentence for
people that says why and where to look:

```json
{
  "accessProblem": "access to workspace \"acme\" ended: the API key or login was revoked, the workspace is paused, or your access was removed. Check https://www.beamd.ai/dashboard"
}
```

The agent keeps checking back, up to five minutes apart, and the field goes away
when access returns.

## Error shape

Any non-`200` response carries:
```json
{ "error": "human-readable message" }
```

## Node example

```js
const http = require("http");
const os = require("os");
const path = require("path");

const socketPath = path.join(os.homedir(), ".beamd", "agent.sock");

function call(method, urlPath, body) {
  return new Promise((resolve, reject) => {
    const data = body ? JSON.stringify(body) : null;
    const req = http.request(
      {
        socketPath,
        method,
        path: urlPath,
        headers: data
          ? { "content-type": "application/json", "content-length": Buffer.byteLength(data) }
          : {},
      },
      (res) => {
        let buf = "";
        res.on("data", (c) => (buf += c));
        res.on("end", () => {
          const parsed = buf ? JSON.parse(buf) : null;
          if (res.statusCode >= 400) reject(new Error(parsed?.error ?? `HTTP ${res.statusCode}`));
          else resolve(parsed);
        });
      }
    );
    req.on("error", reject);
    if (data) req.write(data);
    req.end();
  });
}

// Ensure the agent exists first (spawns it, returns immediately):
//   $ beamd open 3000 --as api -d --json
const tunnel = await call("POST", "/open", { port: 3000, name: "api" });
console.log(tunnel.url); // https://api.turing.tunnel.dynami.sm

const tunnels = await call("GET", "/list");
await call("POST", "/close", { name: "api" });
```
