"use strict";
// postinstall: download the brctl binary for this platform from the
// matching GitHub release, verify it against checksums.txt, and place
// it next to bin/brctl.js. No dependencies beyond Node itself (+ tar).
const crypto = require("crypto");
const { execFileSync } = require("child_process");
const fs = require("fs");
const https = require("https");
const os = require("os");
const path = require("path");

const OS = { darwin: "darwin", linux: "linux", win32: "windows" }[process.platform];
const ARCH = { x64: "amd64", arm64: "arm64" }[process.arch];

function releaseVersion() {
  const raw =
    process.env.BRCTL_RELEASE_VERSION ||
    require("./package.json").version ||
    "";
  return String(raw).replace(/^v/, "");
}

function archiveName(version) {
  const ext = OS === "windows" ? "zip" : "tar.gz";
  return `brctl_${version}_${OS}_${ARCH}.${ext}`;
}

function download(url, redirects = 10) {
  return new Promise((resolve, reject) => {
    https
      .get(url, { headers: { "User-Agent": "baserail-cli-installer" } }, (res) => {
        if (res.statusCode >= 300 && res.statusCode < 400 && res.headers.location) {
          res.resume();
          if (redirects <= 0) return reject(new Error(`too many redirects for ${url}`));
          return resolve(download(res.headers.location, redirects - 1));
        }
        if (res.statusCode !== 200) {
          res.resume();
          return reject(new Error(`GET ${url} -> ${res.statusCode}`));
        }
        const chunks = [];
        res.on("data", (c) => chunks.push(c));
        res.on("end", () => resolve(Buffer.concat(chunks)));
        res.on("error", reject);
      })
      .on("error", reject);
  });
}

async function main() {
  if (!OS || !ARCH) {
    throw new Error(
      `no brctl build for ${process.platform}/${process.arch}; ` +
        `download one manually: https://github.com/Baserail/cli/releases`
    );
  }
  const version = releaseVersion();
  const archive = archiveName(version);
  const base = `https://github.com/Baserail/cli/releases/download/v${version}`;
  const binDir = path.join(__dirname, "bin");
  const binaryName = OS === "windows" ? "brctl.exe" : "brctl";
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "brctl-"));
  try {
    console.error(`brctl: downloading ${archive} (release v${version})`);
    const [archiveBuf, checksums] = await Promise.all([
      download(`${base}/${archive}`),
      download(`${base}/checksums.txt`),
    ]);
    const want = checksums
      .toString("utf8")
      .split("\n")
      .map((l) => l.trim().split(/\s+/))
      .find((parts) => parts[1] === archive)?.[0];
    if (!want) throw new Error(`${archive} is not listed in checksums.txt`);
    const got = crypto.createHash("sha256").update(archiveBuf).digest("hex");
    if (got !== want) {
      throw new Error(`checksum mismatch for ${archive} (got ${got}, want ${want}); try reinstalling`);
    }
    const archivePath = path.join(tmp, archive);
    fs.writeFileSync(archivePath, archiveBuf);
    fs.mkdirSync(binDir, { recursive: true });
    execFileSync("tar", ["-xf", archivePath, "-C", binDir, binaryName], {
      stdio: "inherit",
    });
    if (OS !== "windows") fs.chmodSync(path.join(binDir, binaryName), 0o755);
    console.error(`brctl: installed v${version} to ${path.join(binDir, binaryName)}`);
  } finally {
    fs.rmSync(tmp, { recursive: true, force: true });
  }
}

if (require.main === module) {
  main().catch((err) => {
    console.error(`brctl: install failed: ${err.message}`);
    console.error("Download manually: https://github.com/Baserail/cli/releases");
    process.exit(1);
  });
}

module.exports = { archiveName, releaseVersion };
