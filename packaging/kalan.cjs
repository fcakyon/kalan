#!/usr/bin/env node
const { spawnSync } = require("node:child_process");
const { join } = require("node:path");

const windows = process.platform === "win32";
const os = windows ? "windows" : process.platform;
const arch = process.arch === "x64" ? "amd64" : process.arch;
const exe = join(__dirname, `${os}-${arch}`, windows ? "kalan.exe" : "kalan");
const result = spawnSync(exe, process.argv.slice(2), { stdio: "inherit" });
if (result.error) throw result.error;
process.exitCode = result.status ?? 1;
