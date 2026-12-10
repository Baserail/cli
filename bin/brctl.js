#!/usr/bin/env node
const { spawnSync } = require("child_process");
const fs = require("fs");
const path = require("path");

const binary = path.join(__dirname, process.platform === "win32" ? "brctl.exe" : "brctl");
if (!fs.existsSync(binary)) {
  console.error(
    "brctl: the binary was not downloaded during install.\n" +
      "Reinstall with: npm install -g @baserail/cli\n" +
      "or download it manually: https://github.com/Baserail/cli/releases"
  );
  process.exit(1);
}

const result = spawnSync(binary, process.argv.slice(2), { stdio: "inherit" });
if (result.error) {
  console.error(`brctl: failed to run ${binary}: ${result.error.message}`);
  process.exit(1);
}
if (result.signal) {
  process.kill(process.pid, result.signal);
} else {
  process.exit(result.status === null ? 1 : result.status);
}
