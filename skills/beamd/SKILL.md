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

## 1. The first time on a computer

`beamd version` tells you whether the CLI is installed. If it isn't, ask the user
to run `curl -fsSL https://www.beamd.ai/install.sh | sh` (macOS and Linux) or
`npm install -g @beamd/cli`, or prefix commands with `npx @beamd/cli@latest` for a
one-off.

There is no separate login step. Open the tunnel as in section 2. On a computer
nobody has approved, the command exits 2 and prints this on stderr:

```text
A person has to approve this computer once. Send them this link:

  https://www.beamd.ai/device?user_code=ABCD-2345

Check that the page shows ABCD-2345. The link works for 30 more minutes, on any device.
When they've approved it, run this same command again.
```

- Send the user the link and the code exactly as printed. Only they can approve
  it, on any device. New users create their account on the same page.
- When they say it's approved, run the same command again. It finishes the login
  and opens the tunnel. Running it earlier gives the same link, so don't loop.
- If there is a browser on the computer, the page opens there and the command
  waits up to 45 seconds first, so it may just succeed. Give it at least 60
  seconds before you stop it.
- If it says to run `beamd login` instead, the CLI is an old version. Update it
  with `npm install -g @beamd/cli@latest`.
- A command the user copied from the website can have `--code` with a one-time code.
  Run it as it is: it logs the computer in without an approval. Each code works
  once, and only for an hour.
- `beamd check --json` returns `{"ok":true,...}` when the login works, without
  opening a tunnel.

## 2. Open a tunnel

Decide how long the preview needs to work. A detached tunnel forwards
traffic to an app. It cannot start or restart that app.

- The URL is public, so confirm the app is meant to be. Keep private files
  and unrelated services out of the serving directory.
- For a link that has to outlive this chat, use an existing durable service
  or run the app under a process supervisor independent of the chat. A
  terminal job, including one started with `&` or `nohup`, can disappear
  when the session is cleaned up.
- In a fresh command, open the exact local page on `localhost` and check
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
- `--as` names the link, which becomes the start of its address. Without it the
  link is called after the project's folder, with the package in a monorepo and the
  branch in a git worktree, so several copies of a project each get their own URL.
- Without a port, `beamd open -d --json` opens the app that runs from the current
  folder. If there are several, or it only finds apps in other folders, it exits 2 and
  lists the command for each.
- If the repo has a `beamd.yaml` with `services:`, open a service by name:
  `beamd open api -d --json`.
- Once the launching command has returned, load the same page through
  the returned HTTPS URL. Check the page content as well as the status.
  Before sharing, say when the app will stop if its lifetime is limited.
  If you cannot keep the app running, share a saved copy or explain that
  the link is temporary.

## 3. Start the app with Beamd

Vite, Next.js and similar dev servers can refuse requests for an unknown Host
(Vite says "Blocked request. This host is not allowed"). Use `beamd run`, which
starts the app with the right settings and closes the link when the app stops:

```bash
beamd run --json                       # the dev script in package.json
beamd run --as web --json npx vite     # any command
```

It finds the port the app opened, whichever that is, and sets `BEAMD_URL` to the
public URL. If the app needs a certain port, pass `--port`. With `--json` it gives up
after 30 seconds without a website, so leave `--json` out for an app that takes
longer to start.

Versions before 0.0.17 need `beamd run --json -- npx vite`, with the framework
itself after the `--`: behind `npm run dev` they don't find Vite's port.

If a project's own `dev` script has `beamd run` in it, `npm run dev` prints the link.
`BEAMD=0 npm run dev` starts the app without one.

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

`beamd logs web --json` prints the last visits, one JSON object per line with `at`,
`method`, `path`, `status` and `ms`. Use it to see if a webhook arrived or what a
visitor's browser got back. It leaves out scripts, styles, images and fonts that
loaded fine, and it needs 0.0.17.

From 0.0.20 on, both reach further with a hosted account. `beamd list --all --json`
adds links open on other computers, marked `"elsewhere": true`. `beamd logs web
--since 2d --json` has past visits, also after the link was closed, and `--all`
covers every link in the workspace.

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

## 6. Data and plans

`beamd usage --json` (0.0.20 and later, hosted accounts) shows `totalBytes` of
`includedBytes` for this month, when it starts over (`periodEnd`), and what each link
used.

- A `notice` in the JSON of `open`, `run`, `status` or `usage` is for the user. It
  says, for example, that Free data is running low. Tell them once.
- When Free data has run out, links are closed until the date in the message, and
  opening one fails with that message. Don't retry. Tell the user what it says.
- `beamd plan --json` lists the plans and prices. If the user wants one, run
  `beamd plan basic --json` or `beamd plan pro --json`, with `--yearly` to pay once a
  year, and send them the `url`. They pay on Stripe's page themselves. Never pick a
  plan or open the page for them. Once they've paid, `beamd reload` brings links in
  the background back at once.

## 7. CI and headless agents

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

## 8. Troubleshooting

- When a link shows "The app behind this link isn't answering" or a 502, check
  the exact page locally first. If the server stopped,
  restart it on the same port under a supervisor. Retry the original
  HTTPS URL before changing the tunnel. If the local page works, compare
  the listed port and scope, check host restrictions and connection
  status, then retry the public page. Leave unrelated tunnels alone.
- `beamd status --json` shows the account, workspace, background agent and
  connection state. If it has `accessProblem`, the key or login was revoked, access
  was removed, or Free data has run out. Tell the user what it says instead
  of retrying: the agent reconnects by itself once access is back.
- An error that starts with `over_limit` names the limit. Close tunnels you
  opened and no longer need, or ask the user which to close.
- After a new `beamd login`, `beamd reload` restarts the background agent. Its
  tunnels come back with the same URLs. With `--config` they don't, so reopen
  those afterwards.
- In a container the agent isn't a service. If the container restarted,
  `beamd reload` brings the tunnels back, as long as `~/.beamd` was kept.

## 9. Updates

When a newer version is out, `open` and `run` say so on stderr once a day. With
`--json`, they and `status` have it every time:

```json
{"url":"https://...","update":{"version":"0.0.17","command":"beamd upgrade"}}
```

The link you just opened works, so finish the task first. Then tell the user, and
run the command if they say yes. `beamd upgrade` installs the new version the way
Beamd was installed. Every link in the background is unreachable for a few seconds
meanwhile, so don't run it while something depends on one. Versions before 0.0.16
don't have the command: use `npm install -g @beamd/cli@latest`, then
`beamd reload`.

`npx skills update beamd -g` updates these instructions, or without `-g` when they
are in the project.

## MCP

If the Beamd MCP server (`beamd mcp`) is already configured, its tools
(`expose_port`, `list_tunnels`, `remove_tunnel`, `whoami`) do the same things as
`open -d`, `list`, `close` and `whoami`. Use whichever is available. On a computer
nobody has approved, a tool returns the same link as an error. Send it to the user
and call the tool again once they've approved it.
