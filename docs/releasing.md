# Releasing beamd

A practical runbook for cutting a release. The **local path** is the
default (no GitHub config, nothing extra to install for the common case);
**CI** is an optional hands-off alternative. Both produce the same result.

---

## What a release publishes

| Channel | Install command | Mechanism | Needs |
|---|---|---|---|
| **npm** | `npm i -g @beamd/cli` / `npx @beamd/cli` | `make publish-npm` (or CI) | `npm login` locally, trusted publishing in CI |
| **Go** | `go install github.com/dynamismlabs/beamd/cmd/beamd@vX.Y.Z` | **automatic from the git tag** | nothing — just push the tag |
| **Binaries** | download from Releases | goreleaser | goreleaser + `GITHUB_TOKEN` |
| **Docker** | `docker pull ghcr.io/treyhuffine/beamd:X.Y.Z` | goreleaser | goreleaser + `docker login ghcr.io` |

The single `beamd` binary is both the edge (`beamd serve`) and the client
(`beamd open`/`run`/`close`/…). The npm package is **`@beamd/cli`** (the bare
`beamd` name is blocked by npm's name-similarity guard); it installs the
`beamd` command. It ships a tiny JS shim plus a per-platform binary
(`@beamd/cli-{darwin,linux}-{arm64,x64}`) installed as `optionalDependencies`,
so `npm i @beamd/cli` pulls only the host's binary.

The Docker image declares and the example compose publishes both `443/tcp` and
`443/udp`. Every platform package must contain the binary built from the same
tag as the edge image; transport behavior does not belong in the npm shim.

The source repository is `treyhuffine/beamd`. Existing install addresses stay
unchanged: the Go module is `github.com/dynamismlabs/beamd`, the npm packages
remain under `@beamd`, and the image is `ghcr.io/treyhuffine/beamd`.
GitHub redirects the old Git repository address to the personal repository.
Do not create a replacement repository at `dynamismlabs/beamd`, which would
remove that redirect.

---

## Versioning

- Semver, tags shaped `vX.Y.Z` (e.g. `v0.0.1`). The leading `v` is in the
  git tag; npm gets the bare `X.Y.Z`.
- **Never reuse a version.** npm refuses to republish an existing version;
  if you need a fix, bump the patch.
- Start: `0.0.1`.

---

## One-time setup

### npm (required for the npm channel)
```
npm login          # browser auth, once per machine
```
The **first** publish claims `@beamd/cli` and the four
`@beamd/cli-{darwin,linux}-{arm64,x64}` platform packages (all under the
`@beamd` org) — make sure you're publishing under the account/org you want to
own them.

### Binaries + Docker image (optional — only if you want them)
```
brew install goreleaser
export GITHUB_TOKEN=<a GitHub PAT with 'repo' scope>      # for the GitHub release
echo <a GitHub PAT with 'write:packages'> | docker login ghcr.io -u <you> --password-stdin
```

> npm + `go install` need **none** of this — you already have node + go.

---

## Release — local path (recommended)

For any release that activates hosted QUIC or changes the product-aware
transport resolution policy, also require:

- the complete dual-transport functional matrix;
- a passing, immutable B4 netem result from `scripts/perf-netem.sh run`;
- the production-link `auto` pilot;
- rehearsal of `BEAMD_TRANSPORT=tcp` and `BEAMD_DISABLE_QUIC=true`;
- review of RSS, capacity, handshake, session-close, and stream-open metrics.

The release workflow runs the npm/package smoke before GoReleaser publishes
anything. Do not bypass that ordering for a local release.

From a clean working tree on `main`, with tests green (`make test`):

Use the patched toolchain pinned by `go.mod` (Go 1.26.12, or a newer patched
Go release), and treat `govulncheck ./...` as a hard release gate. The Go 1.26
minimum comes from the patched `golang.org/x/net` dependency. The toolchain
and Docker builder use the patch release that also fixes the corresponding
standard-library IDNA advisory.

```
# 1. (first time only) log in to npm
npm login

# 2. publish the npm package(s) — builds all 4 platforms, then publishes.
#    For the HOSTED CLI, bake in the control-plane host so a bare `beamd login`
#    targets it (omit for an OSS/self-host build → login requires --server):
BEAMD_DEFAULT_HOST=beamd.ai make publish-npm VERSION=0.0.1

# 3. tag + push — this is what makes `go install …@v0.0.1` work
git tag v0.0.1
git push origin v0.0.1

# 4. (optional) binaries + Docker image, if goreleaser is set up above
make publish-binaries
```

`make publish-binaries` runs `goreleaser release --clean`, which builds all
platforms, creates a **draft** GitHub release with the binaries +
checksums, and pushes `ghcr.io/treyhuffine/beamd:0.0.1` + `:latest`.
Publish the draft from the GitHub Releases UI when you're happy with it.

**Publish it last, once npm serves the new `@beamd/cli`.** GitHub's latest release
is what the update notice, `beamd upgrade` and `install.sh` go by. If it's ahead of
npm, people are told about a version they can't get yet.

> Inspect before publishing: `make npm-build VERSION=0.0.1` builds the
> packages into `npm/build/` without publishing. `cd npm/build/beamd &&
> npm publish --dry-run` shows exactly what would ship.

---

## Release — via CI (alternative, hands-off)

Run **Actions → Release rehearsal → Run workflow** before the first release or
after changing packaging. It runs the npm shim natively on all four supported
platforms, dry-runs all five new npm packages, and installs the published
pre-transfer `@beamd/cli@0.0.9` as a compatibility check. It also builds the
GoReleaser archives and Docker image, checks archive hashes and executes the
container's version command. The workflow has read-only repository permissions
and uses no publishing credentials. Its artifacts are test downloads, not a
public release.

The rehearsal does not validate npm's trusted publisher authorization or an
actual registry push. Those are confirmed by a successful intended release.

The workflow (`.github/workflows/release.yml`) is **manual** so it never
collides with local publishing.

1. Complete the account setup below before running a release.
2. Push the tag: `git tag v0.0.1 && git push origin v0.0.1`.
3. GitHub → **Actions → release → Run workflow**, and in the ref selector
   pick the **`v0.0.1` tag**. It runs goreleaser + npm publish from that tag.

npm can take several minutes to serve a new package. The publish step waits
until all four platform packages can be installed and only then publishes
`@beamd/cli`, so nobody gets a new version without its binary. If npm takes
longer than 45 minutes the step fails with nothing broken, and running it again
continues where it stopped.

### Account setup for the personal repository

The source and container image belong to `treyhuffine/beamd`; npm package names
stay under `@beamd`. The Go module keeps its legacy address for compatibility.
CI publishes the image with its built-in `GITHUB_TOKEN` and `packages: write`.
There is no `GHCR_TOKEN` repository secret or ongoing registry PAT to configure
for CI. Local Docker publishing still uses your own `docker login ghcr.io`.

After the first image push, open your personal GitHub profile's **Packages**,
select **beamd**, then **Package settings → Change visibility → Public** if
public pulls are not enabled yet. Package visibility is separate from source
repository visibility. No organization policy change is needed.

Use **Actions → Verify container registry access → Run workflow** on `main`
to pull and execute the published personal image with the repository's built-in
token. This check publishes nothing.

1. In GitHub **Settings → Environments**, create **`npm-publish`** before the
   first release and allow the release's `v*` tags.
2. Open each npm package's **Settings → Trusted publishing → Add trusted
   publisher** and select **GitHub Actions**. Each of the five packages needs
   its own connection:
   [@beamd/cli](https://www.npmjs.com/package/@beamd/cli/access),
   [@beamd/cli-darwin-arm64](https://www.npmjs.com/package/@beamd/cli-darwin-arm64/access),
   [@beamd/cli-darwin-x64](https://www.npmjs.com/package/@beamd/cli-darwin-x64/access),
   [@beamd/cli-linux-arm64](https://www.npmjs.com/package/@beamd/cli-linux-arm64/access),
   [@beamd/cli-linux-x64](https://www.npmjs.com/package/@beamd/cli-linux-x64/access).

   | Field | Value |
   | --- | --- |
   | Organization or user | `treyhuffine` |
   | Repository | `beamd` |
   | Workflow filename | `release.yml` |
   | Environment name | `npm-publish` |
   | Allowed actions | Enable direct `npm publish` |

   Create these connections near the release: each needs its first successful
   publish within two days, or it expires and needs recreating. The workflow
   uses Node 24, npm 11, and `id-token: write` for OIDC authentication.
   The `npm-publish` GitHub environment moves with the repository.

No container package existed before this migration. The personal image is the
canonical publication location; the old organization address is not a redirect.
The Go module address and npm package names remain compatible with existing
installations.

References: [GitHub Container registry authentication](https://docs.github.com/en/packages/working-with-a-github-packages-registry/working-with-the-container-registry),
[npm trusted publishing](https://docs.npmjs.com/trusted-publishers/).

To make CI fire automatically on every tag instead, change the trigger in
the workflow back to `on: { push: { tags: ["v*"] } }` — but then **don't
also publish locally** (you'd double-publish the same version).

---

## Verify

```
npx @beamd/cli@0.0.1 version            # → 0.0.1
npm view @beamd/cli version             # → 0.0.1
go install github.com/dynamismlabs/beamd/cmd/beamd@v0.0.1 && beamd version
docker pull ghcr.io/treyhuffine/beamd:0.0.1
docker inspect ghcr.io/treyhuffine/beamd:0.0.1 \
  --format '{{json .Config.ExposedPorts}}'   # must include 443/tcp + 443/udp
```

The GHCR image is **private by default** — make the package public in the
org's package settings for anonymous `docker pull`.

---

## Gotchas

- **Don't publish the same version both locally and via CI** — npm rejects
  the duplicate and goreleaser hits the existing release. Pick one path per
  version. (CI is manual by default specifically to avoid this.)
- **npm can't republish a version.** Botched a publish? Bump the patch.
- **`go install` needs nothing but the tag** on a public repo — there is no
  Go "publish" step; the module proxy serves it on first request.
- Keep the tag and the published versions identical (`vX.Y.Z` tag ↔
  `X.Y.Z` on npm / the image) so `go install …@vX.Y.Z` lines up.

---

## Fixing a bad release

- **npm:** within 72h and if nothing depends on it, `npm unpublish
  @beamd/cli@X.Y.Z` (and the `@beamd/cli-*` platform packages). Otherwise
  `npm deprecate @beamd/cli@X.Y.Z "use X.Y.Z+1"` and publish a fixed bump.
- **git tag:** `git tag -d vX.Y.Z && git push origin :refs/tags/vX.Y.Z` to
  remove it (only safe before anyone has fetched it — once it's on the Go
  proxy it's effectively permanent, so prefer a bump).
- **GitHub release:** delete the draft/release in the UI.
- **Rule of thumb:** don't fight a published version — ship the next patch.

---

## Future: Homebrew & other package managers

Not set up yet. goreleaser can add them via `.goreleaser.yaml` blocks:

- **Homebrew** (`brews:`) — needs a separate `dynamismlabs/homebrew-tap`
  repo + a PAT (`HOMEBREW_TAP_TOKEN`); then `brew install dynamismlabs/tap/beamd`.
- **.deb / .rpm / .apk** (`nfpms:`) — Linux packages attached to the release;
  full `apt`/`yum` repos need a host (Cloudsmith/packagecloud).
- **AUR** (`aurs:`), **Snap** (`snapcrafts:`) — niche; each needs its own credential.
- **Scoop / winget / Chocolatey** — Windows only; **N/A** until beamd has a
  Windows build (it's unix-only today: unix-domain agent socket + process
  groups in `run`).
