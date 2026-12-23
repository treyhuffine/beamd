#!/usr/bin/env node
// Checks that @beamd/cli is published only once npm serves all four platform
// packages. Run after build-npm.mjs. Uses a fake npm and a fake registry, so it
// publishes nothing.
//
//   node scripts/publish-order-test.mjs <version>

import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { chmodSync, existsSync, mkdtempSync, readFileSync, writeFileSync } from "node:fs";
import { createServer } from "node:http";
import { tmpdir } from "node:os";
import { delimiter, dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

const version = process.argv[2];
if (!version) {
  console.error("usage: node scripts/publish-order-test.mjs <version>");
  process.exit(2);
}
const late = "@beamd/cli-darwin-arm64";
const dir = mkdtempSync(join(tmpdir(), "beamd-publish-order-"));
const log = join(dir, "published");

// The fake npm notes which package it was asked to publish.
writeFileSync(
  join(dir, "npm"),
  `#!/bin/sh\nnode -p 'JSON.parse(require("fs").readFileSync("package.json")).name' >> "${log}"\n`,
);
chmodSync(join(dir, "npm"), 0o755);
const published = () => (existsSync(log) ? readFileSync(log, "utf8").trim().split("\n") : []);

// The fake registry serves the late package in two steps, like npm did for
// 0.0.13: first it lists the version, and only later can it be downloaded.
let listings = 0;
let downloads = 0;
let served = false;
const registry = createServer((req, res) => {
  const name = decodeURIComponent(req.url.slice(1)).replace(/\.tgz$/, "");
  assert.ok(!published().includes("@beamd/cli"), "@beamd/cli was published before the platform packages were ready");
  if (req.url.endsWith(".tgz")) {
    const ok = name !== late || ++downloads > 1;
    if (name === late && ok) served = true;
    res.writeHead(ok ? 200 : 404).end();
    return;
  }
  const listed = name !== late || ++listings > 1;
  const tarball = `http://${req.headers.host}/${name}.tgz`;
  res.end(JSON.stringify({ versions: listed ? { [version]: { dist: { tarball } } } : {} }));
});
await new Promise((resolve) => registry.listen(0, "127.0.0.1", resolve));

const script = join(dirname(fileURLToPath(import.meta.url)), "build-npm.mjs");
const child = spawn(process.execPath, [script, version, "--publish-existing"], {
  stdio: "inherit",
  env: {
    ...process.env,
    PATH: dir + delimiter + process.env.PATH,
    NPM_CONFIG_REGISTRY: `http://127.0.0.1:${registry.address().port}`,
  },
});
const code = await new Promise((resolve) => child.on("exit", resolve));
registry.close();

assert.equal(code, 0);
assert.ok(served, "the late package was never downloadable");
assert.equal(published().length, 5);
assert.equal(published().at(-1), "@beamd/cli");
console.log("publish order test passed");
