#!/usr/bin/env node
"use strict";

// Entry point for the `@beamd/cli` npm package. The real binary ships in a
// per-platform optional dependency (@beamd/cli-<os>-<cpu>); npm installs only
// the one matching the host. This shim resolves it and becomes it, so whatever
// stops the command stops Beamd itself and the tunnel closes.

const { spawn } = require("node:child_process");
const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");

function binaryPath() {
  const pkg = `@beamd/cli-${process.platform}-${process.arch}`;
  let pkgJson;
  try {
    // Resolve via the package's manifest (always resolvable), then join
    // the binary path — more robust than resolving an extension-less file.
    pkgJson = require.resolve(`${pkg}/package.json`);
  } catch {
    throw new Error(
      `beamd: no prebuilt binary for ${process.platform}-${process.arch}.\n` +
        `Expected optional dependency "${pkg}" to be installed.\n` +
        `If your platform isn't supported, build from source:\n` +
        `  https://github.com/treyhuffine/beamd`
    );
  }
  return path.join(path.dirname(pkgJson), "bin", "beamd");
}

let bin;
try {
  bin = binaryPath();
} catch (err) {
  console.error(err.message);
  process.exit(1);
}

const args = process.argv.slice(2);

// Node 22.15 and later can replace this process with the binary. There is then
// no launcher left between the caller and the tunnel. Node aborts if execve
// fails, so check the binary first.
if (typeof process.execve === "function") {
  try {
    fs.accessSync(bin, fs.constants.X_OK);
    process.execve(bin, [bin, ...args], process.env);
  } catch {
    // Not allowed here (a worker, a permission policy). Run it as a child.
  }
}

// Older Node: stay as the parent and pass every stop signal on. A tunnel must
// never outlive the command that opened it.
const child = spawn(bin, args, { stdio: "inherit" });
const signals = ["SIGINT", "SIGTERM", "SIGHUP", "SIGQUIT"];
for (const signal of signals) process.on(signal, () => child.kill(signal));
child.on("error", (err) => {
  console.error(`beamd: ${err.message}`);
  process.exit(1);
});
child.on("exit", (code, signal) => {
  process.exit(signal ? 128 + os.constants.signals[signal] : code);
});
