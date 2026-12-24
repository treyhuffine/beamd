---
name: beamd
description: Share a locally running app at a public HTTPS URL with the Beamd CLI. Use when the user wants a preview or share link for a local dev server, needs to test webhooks or OAuth callbacks against localhost, wants to open the app on a phone or another machine, or mentions beamd, a tunnel, or a public URL for localhost.
---

# Beamd

Beamd turns a local port into a stable public HTTPS URL. One login covers the
user's personal workspace and any team workspaces they belong to. Where a command
below has `--json`, it prints one JSON value on stdout when it succeeds, so parse
that instead of scraping text. When it fails, it exits with a non-zero code and
puts a plain-text message on stderr.

## 1. Check the CLI and the login

```bash
beamd version
beamd whoami --json    # {"loggedIn":false} means there is no login yet
```

- **Not installed:** ask the user to run `npm install -g @beamd/cli`. For a
  one-off without installing, prefix commands with `npx @beamd/cli@latest`.
- **Not logged in:** ask the user to run `beamd login`. It prints a link and a
  code. They open the link in any browser and approve this machine, which a
  person has to do. Wait for them to confirm, then continue.
- To prove the credentials work against the server without opening a tunnel:
  `beamd check --json` returns `{"ok":true,...}`.

## 2. Open a tunnel

Decide how long the preview needs to work. A detached tunnel forwards
traffic to an app. It cannot start or restart that app.

- For a handoff, prefer the host's managed preview. In Ri, copy the
  `preview` entry returned by `get_handoff_context` into `try_it` when
  available. Ri can restart the configured app when the person opens it.
  For a standalone demo in Ri, attach the self-contained HTML file.
- For a direct public URL, confirm the app is intended to be public. Use
  an existing durable service or run the app under a process supervisor
  independent of the chat. A terminal job, including one started with
  `&` or `nohup`, can disappear when the session is cleaned up. Keep
  private files and unrelated services out of the serving directory.
- In a fresh command, open the exact local page on `127.0.0.1` and check
  that it serves the intended app. Use `beamd list --json` to reuse an
  existing tunnel only if its destination and scope match.

For a new tunnel to a running app:

```bash
beamd open 3000 --as web -d --json
# {"url":"https://...","name":"web","port":3000,"slug":"...","baseDomain":"..."}
```

- Always use `-d` for a link that has to outlive this command. It returns
  immediately, and the link stays open until `beamd close`, also after your
  session ends or the computer restarts. Without `-d` the link closes when the
  command ends, and a command you run in the background ends with your session.
- Never reopen a link on a timer. If one opened with `-d` is gone, run
  `beamd status` to find out why.
- Give the user the `url` field exactly as printed. Never build a Beamd URL
  yourself.
- `--as` sets the subdomain label (one lowercase DNS label). It defaults to the
  port. When several copies of a project run at once (worktrees, branches), use
  `--from worktree` or `--from branch` so each gets its own URL.
- If the repo has a `beamd.yaml` with `services:`, open a service by name:
  `beamd open api -d --json`.
- Once the launching command has returned, load the same page through
  the returned HTTPS URL. Check the page content as well as the status.
  Before sharing, say when the app will stop if its lifetime is limited.
  If you cannot keep the app running, share a saved copy or explain that
  the link is temporary.

## 3. Dev servers that reject the tunnel host

Vite, Next.js and similar dev servers can refuse requests for an unknown Host
(Vite says "Blocked request. This host is not allowed"). Use `beamd run`, which
starts the command with `PORT`, `HOST` and `BEAMD_URL` set, adds the allowed-host
settings and `--port` for frameworks that ignore `$PORT`, and tears everything
down when the command exits:

```bash
beamd run web --json -- npx vite        # Vite: name the framework itself
beamd run web --json -- npm run dev     # Next.js and servers that read $PORT
```

Beamd recognizes the framework from the command, and it can't see inside
`npm run dev`. Vite ignores `$PORT`, so behind a script it starts on its own port
and `run` gives up after 30 seconds with `didn't listen on port`. When you see
that, call the framework directly, as in the first line.

`run` stays in the foreground for as long as the dev server runs. For a
handoff, supervise the whole command outside the chat. Read the first
line of stdout for the JSON with the `url` and verify both pages as above.

## 4. List and close

```bash
beamd list --json    # [{"name":"web","port":3000,"url":"https://...","healthy":true}]
beamd close web
```

`healthy` describes the connection to the edge. A healthy tunnel can still
lead to a stopped app.

From 0.0.13 on, the list also has tunnels held by `beamd open` or `beamd run` in a
terminal, with `"foreground": true`. Closing one of those stops its command, and
for `beamd run` the dev server too.

Detached tunnels keep running after you finish. When the user is done with a
link you opened, close it, unless they asked to keep it up. Leave tunnels you
did not open alone.

## 5. Team workspaces

Tunnels land in the login's default workspace, which is the personal one unless
the user changed it.

- `beamd orgs --json` lists the workspaces this login can use, as of the last
  `beamd login`. If a team the user just joined is missing, they need to run
  `beamd login` again.
- `--scope <team>` on `open` or `run` puts that tunnel in a team workspace.
- `beamd default <team>` changes the default. It is the user's setting, so ask
  before changing it.
- `beamd link --scope <team>` writes a `beamd.yaml` that pins the repo to a
  team. It holds no secrets and is meant to be committed.

If it is unclear which workspace a tunnel belongs in, ask. Do not guess.

## 6. CI and headless agents

Where no person can log in, use a workspace API key. A workspace admin creates
one in the Beamd dashboard under API Keys. Put it in a config file and pass it
to every command:

```yaml
# beamd-ci.yaml
server: <edge address>
token: <workspace API key>
```

```bash
beamd open 3000 --as ci -d --json --config beamd-ci.yaml
```

Never print, log or commit an API key.

## 7. Troubleshooting

- For a 502, check the exact page locally first. If the server stopped,
  restart it on the same port under a supervisor. Retry the original
  HTTPS URL before changing the tunnel. If the local page works, compare
  the listed port and scope, check host restrictions and connection
  status, then retry the public page. Leave unrelated tunnels alone.
- `beamd status --json` shows the account, workspace, background agent and
  connection state. If it has `accessProblem`, the key or login was revoked, the
  workspace is paused, or access was removed. Tell the user what it says instead
  of retrying: the agent reconnects by itself once access is back.
- An error that starts with `over_limit` names the limit. Close tunnels you
  opened and no longer need, or ask the user which to close.
- After a new `beamd login` or an update of Beamd, `beamd reload` restarts the
  background agent. Its tunnels come back with the same URLs. With `--config`
  they don't, so reopen those afterwards.
- In a container the agent isn't a service. If the container restarted,
  `beamd reload` brings the tunnels back, as long as `~/.beamd` was kept.

## MCP

If the Beamd MCP server (`beamd mcp`) is already configured, its tools
(`expose_port`, `list_tunnels`, `remove_tunnel`, `whoami`) do the same things as
`open -d`, `list`, `close` and `whoami`. Use whichever is available.
