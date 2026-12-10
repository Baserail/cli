# brctl

`brctl` is Baserail's command-line tool: managed PostgreSQL and object
storage from your terminal, scripts and CI. Full documentation:
<https://baserail.dev/docs/cli> (`brctl --help` / `brctl <command> --help`
works offline too).

## Install

```bash
curl -fsSL https://raw.githubusercontent.com/Baserail/cli/main/cmd/brctl/install.sh | sh
```

macOS and Linux, amd64 and arm64. The script downloads the matching
release archive from [GitHub Releases](https://github.com/Baserail/cli/releases),
verifies it against `checksums.txt`, and — when the GitHub CLI is
installed and authenticated — verifies the build provenance attestation
(`gh attestation verify`). Pin a version with `BRCTL_VERSION=v0.1.0`;
override the repo with `BRCTL_REPO`, the directory with
`BRCTL_INSTALL_DIR`. Windows: download the `.zip` from the release page.

Then sign in with a token from **Account → API tokens** in the console:

```bash
brctl login --token brt_...   # or export BASERAIL_TOKEN=brt_...
brctl token                   # what this token may do and reach
```

Homebrew (macOS/Linux):

```bash
brew install baserail/tap/brctl
```

npm (Node ≥18; postinstall downloads the checksum-verified release
binary for your platform):

```bash
npm install -g @baserail/cli
```

(The npm package is named `@baserail/cli`; the binary it installs is
`brctl`.)

## What it can do

- **Databases** — list/create/show, connection strings (`db url`), psql,
  allow-list, users, extensions, replicas, disk, standby/failover,
  upgrade, sleep/wake/auto-sleep, expiry, delete/restore-deleted
- **Backups, copies, exports** — backups + backup-now, copies
  (`db copy`, incl. `--from-copy` disaster recovery), previews per pull
  request (`db preview create/url/delete/list`), pg_dump exports,
  scheduled bucket dumps
- **Schema changes** — `db propose` (tried on a copy first), `db
  proposals`/`proposal`, `db approve-proposal`/`reject-proposal`; the
  trial's locks, timings and before/after plans come back with `--json`
- **Restore proofs** — `db restore-proofs` and `db test-restore`
- **Monitoring and SQL** — logs, metrics, health, schema + column stats,
  read-only SQL/EXPLAIN, saved queries, deploy markers, and query
  insights: history, regressions, waits, slow plans and per-query
  history/plans (`db insights*`), maintenance windows (`db maintenance`,
  `db maintenance-window`)
- **Log drains** — `db drains`, `drain-create` (https/datadog/
  betterstack/syslog/bucket; API keys via env vars), `drain-test`,
  `drain-delete`
- **Object storage** — buckets, keys, files (parts upload/download),
  share links, usage, imports; plus webhooks, custom domains, website
  hosting, version recovery (`recovery`, `recovery-set`,
  `recovery-restore`) and bucket copy
- **Migrations** — `migrate check` / `migrate create` a database copying
  from another Postgres, then `db migration` (show/cutover/retry/cancel)
- **Team overview** — `approvals` (pending AI-client actions),
  `activity`, `pulse`, `prices`, team members/invites/roles
- **Billing & uptime** — `billing` (balance, daily spend, country,
  auto-top-up, spending alerts), `topup` (create/show/pay/check/cancel
  by bank transfer), `uptime` monitors (create/show/update/delete/share)
- **Sandboxes** — instant no-account databases (`brctl sandbox`, with
  list/url/delete/keep)

Every command takes `--team SLUG` and `--json`; destructive ones ask
first (`--yes` skips). Exit codes distinguish usage (2), auth (3),
not-found (4), conflict (5) and server/network (6) failures for scripts.

## AI clients (MCP)

```bash
brctl mcp login        # once, in the browser
```

then in Claude Desktop/Cursor/etc.:

```json
{ "mcpServers": { "brctl": { "command": "brctl", "args": ["mcp"] } } }
```

`brctl mcp` serves MCP over stdio by proxying the hosted Baserail MCP
server, so its tools track the API automatically: operations marked
exposed in the OpenAPI (`x-baserail-tool`) appear as tools, filtered by
your token's scopes (secrets, billing payments and approvals are never
MCP tools; changes wait for a person's approval in the console, and
schema changes are always tried on a copy first via `proposeChange`).

## Build from source

```bash
go build -o brctl ./cmd/brctl
go vet ./... && go test ./...
```

Settings: `BASERAIL_TOKEN` and `BASERAIL_API` override the saved login
(`~/.config/baserail/config.json`).

## Releases

Push a `v…` tag: `.github/workflows/release.yml` tests, then GoReleaser
(`.goreleaser.yml`) builds darwin/linux/windows × amd64/arm64 archives
with `checksums.txt`, updates the Homebrew formula in
`Baserail/homebrew-tap` (when `HOMEBREW_TAP_GITHUB_TOKEN` is set), and
the workflow attests their provenance. A follow-on job publishes the
npm package (`@baserail/cli`, version taken from the tag) when
`NPM_TOKEN` is set; its postinstall fetches the GitHub release binary
above and verifies its checksum.
Verify a download with:

```bash
gh attestation verify brctl_<version>_<os>_<arch>.tar.gz --repo Baserail/cli
```

This repository is the canonical, public home of the `brctl` source
and its releases; the private `Baserail/api` repo carries an internal
copy under `cmd/brctl` for the control-plane's own builds.
