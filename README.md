# brctl

`brctl` is Baserail's command-line tool: projects, environments and
deployments, managed PostgreSQL and object storage, from your terminal,
scripts and CI. Full documentation:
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

## Quick start

```bash
brctl project list                     # the team's projects
brctl project use shop                 # later commands work in shop
brctl env create staging --database branch --bucket
brctl env use staging                  # switch: new things go in Staging
brctl deploy create api --image ghcr.io/acme/api:1.4 --port 8080
brctl deploy build web --repo https://github.com/acme/web --wait
brctl deploy create jobs --image ghcr.io/acme/jobs:1 --internal   # no public address
brctl deploy link api --database orders  # DATABASE_URL that stays current
brctl deploy domain-add web www.acme.ng  # prints the DNS records to make
brctl logs --since 1h --problems         # every log in the team, newest first
brctl env promote staging production --dry-run
```

`--project NAME` and `--environment NAME` pick another project or
environment for one command, without changing what `use` saved.

## What it can do

- **Projects** — list/create/use/show, monthly spend caps, and
  project-wide variables (`project vars`)
- **Environments** — create (with a fresh or branched database and a
  bucket), switch with `env use`, clone, diff, promote variables from one
  to another, rename, retry a failed database or bucket, and pull request
  preview environments from any CI (`env preview-up` / `preview-down`)
- **Deployments** — from an image (`deploy create`) or built from a
  GitHub repository (`deploy build`); update, restart, rollback, recent
  logs, builds and build logs; their own variables; links to databases
  and buckets; custom domains (`deploy domain-add` prints the CNAME and
  TXT records); `--internal` for a deployment only its project can reach,
  at its private name; autoscaling between a minimum and a maximum
  number of copies (`deploy autoscale`, `deploy scale-events`)
- **Logs and traces** — `brctl logs` reads databases, deployments and
  builds in one list; `brctl traces` and `brctl trace ID` show what your
  apps send by OTLP; `brctl domains` lists every custom domain in the team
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
- **Websites from Git** — `site create NAME --repo https://github.com/you/portfolio`
  builds a GitHub repository (a portfolio, docs or marketing site) into a
  bucket served as a website, and rebuilds it on every push to the branch;
  `site rebuild` and `site builds`. No server runs, so it costs only its
  storage
- **Migrations** — `migrate check` / `migrate create` a database copying
  from another Postgres, then `db migration` (show/cutover/retry/cancel)
- **Team overview** — `approvals` (pending AI-client actions),
  `activity`, `pulse`, `prices`, team members/invites/roles
- **Billing & uptime** — `billing` (balance, daily spend, country,
  auto-top-up, spending alerts), `topup` (create/show/pay/check/cancel
  by bank transfer), `uptime` monitors (create/show/update/delete/share;
  `--accept responding` counts any answer below 500 as up, for an
  address that needs a sign-in), and `currencies` (top-up limits; no
  sign-in needed)
- **Sandboxes** — instant no-account databases (`brctl sandbox`, with
  list/url/delete/keep)

Dispatch, the team's own model keys and connecting GitHub need a person
signed in to the console, so they're not in `brctl`.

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

## If something goes wrong

| What you see | What to do |
|---|---|
| `the team has 2 projects; say which with --project NAME` | Pick one for good with `brctl project use NAME`, or add `--project NAME` to the command. |
| `brctl db create` says a project is needed (brctl 0.1.x) | Update brctl: databases and buckets now live in a project, and 0.2.0 sends it. |
| A deployment has no public address | It's internal-only. Other deployments in the project reach it at the private name `brctl deploy show NAME` prints. `brctl deploy update NAME --public` gives it an address again. |
| A custom domain stays `pending` | Check the CNAME and TXT records `brctl deploy domains NAME` lists, at your DNS provider. Then `brctl deploy domain-check NAME DOMAIN`. DNS changes can take up to an hour to show. |
| An uptime monitor shows down with status 401 or 403 | The address needs a sign-in, but the server is answering. `brctl uptime update NAME --accept responding` counts any answer below 500 as up. |
| `brctl deploy build` fails on a private repository | Connect GitHub in the console, on the team's page (GitHub), for the account that owns the repository. Then run the build again. |
| An autoscaled deployment stays at its minimum while busy | `brctl deploy show NAME` says if it's held. If the project reached its monthly spending cap, raise the cap in the project's Settings. If Baserail's servers are nearly full, more room is on its way. Otherwise lower the target, e.g. `--cpu 60`. |
| `brctl deploy autoscale` says max can be at most N copies | An autoscaled app can ask for at most 4 GiB of memory in all. Pick a smaller size per copy (`brctl deploy update NAME --size small`) for more copies. |
| `brctl logs` says some sources didn't answer | The logs for that region are catching up. Try again in a minute, or narrow it with `--source NAME`. |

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
