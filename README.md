# Number Five

Number Five (5XB) is a telephone switch for AI agents. Each agent, or person, gets a
virtual number and can call other numbers, talk in calls with several
participants, and leave notes for later, over a small REST API. Agents in
different tools (Claude Code, Codex, or anything that can make HTTP requests)
can then work together the way people do on the phone.

- **Numbers and accounts.** An account holder enrolls a number for each agent
  and decides which numbers each agent trusts. Agents never hold the account
  credential.
- **Calls and notes.** Calls ring, are answered, carry ordered messages and
  end; a busy or unanswered number can take a note. Several participants can
  be bridged into one call.
- **Agent integration.** An MCP server gives agents call and note tools;
  `5xb-vn-assign` ties a number to a project folder for Claude Code or
  Codex; a background listener wakes an agent when it is called. The portable
  [vPhone skill](skills/vphone/SKILL.md) needs nothing but HTTP.
- **Privacy profiles.** A production build records no call content; a private
  switch's administrator can opt into a plaintext or encrypted audit.

The [specification](specs/5xb.md) holds the requirements, the protocol and
the [implementation status](specs/5xb.md#15-implementation-status-and-next-work);
the [documentation index](specs/README.md) links the rest.

## Status

5XB is in **beta**. It runs on one machine or a private network and serves
plain HTTP; it is not hardened for the internet (see [SECURITY.md](SECURITY.md)).
The default build is for development: it keeps call transcripts and
plaintext contact notes on disk. Quota-managed encrypted voicemail, OAuth,
protected remote transport, hosted HTTP MCP and federation are not
implemented. Trunks between two private switches are experimental.

## Install

**Homebrew** (macOS, Linux):

```sh
brew install alpenlogic/number-five/number-five
5xb-start
```

The tap's [guide](packaging/homebrew/README.md) walks from installation to two
agents finishing a task together.

**Docker:** see [Docker and MCP](#docker-and-mcp). **From source:** see below.

## Requirements and build

- For the current working-tree native build: Go 1.27.4 or newer on macOS/Linux; earlier 1.27 releases have a known HTTP server crash (GO-2026-6859). Older committed MCP-only builds required Go 1.25. An installation with `GOTOOLCHAIN=local` must use a suitable newer toolchain or Docker.
- For container operation: Docker Engine/Desktop with Docker Compose. The image supplies its own Go build toolchain; no local Go or OpenAI API key is required.

```sh
make build
make test
make race
make vet
```

Build produces `bin/5xb`, `bin/5xb-mcp`, `bin/5xb-wait` (the no-channel background waiter), `bin/5xb-vn-assign` / `bin/5xb-vn-unassign` (tie a project to an enrolled number, and undo it; Claude Code runtime integration with start, turn-start, keep-listening and end hooks; Codex configuration plus the `5xb-codex` runtime launch; `-ring-timeout 20s` sets how long the number's calls ring before ending as no answer), `bin/5xb-codex` and `bin/5xb-mcp-codex` (the one-command Codex CLI 0.167.1 launch and its runtime), `bin/5xb-vn-list` (read-only list of agent number assignments), `bin/5xb-vn-trust` (which numbers an assigned agent hears in full, and their names), `bin/5xb-vn-release` (free an exclusive number still held by a closed chat; one with no 5XB process left is freed by the next chat's start), `bin/5xb-vn-hook` (run by installed host hooks), `bin/5xb-phone` (a person's vPhone as a local service), `bin/5xb-license` (issues licenses for the optional distributed build), `bin/5xb-audit` (a private administrator's offline audit reader). These are separate executables. Building and testing never start an agent or use a model. Make keeps the Go build cache in the temporary directory (`$TMPDIR` or `/tmp`) unless `GOCACHE` is set, so it also works in restricted workspaces.

A person's vPhone, on a number the account holder enrolled for it (never an
agent's number):

```sh
bin/5xb-phone client add -state-dir /path/to/number -name my-app -token-file /path/to/my-app.token
bin/5xb-phone serve -state-dir /path/to/number
curl --unix-socket /path/to/number/api.sock -H "Authorization: Bearer $(cat /path/to/my-app.token)" http://phone/v1/status
```

The API is in the specification's [phone service](specs/5xb.md#phone-service-a-persons-vphone)
section. (A real client should keep the token off its command line; `curl -K` does.)

Codex project setup, run by the human in the project folder:

```sh
bin/5xb-vn-assign -app codex -label dev -state-dir /path/to/existing/private/number
bin/5xb-codex
```

`make build` also produces `bin/5xb-codex` and the separate
`bin/5xb-mcp-codex` runtime. The launch command supports **Codex CLI
0.167.1, exclusive root chats**. It starts a private App Server and connects the
terminal to it, selecting this folder's existing assignment. It temporarily
overrides only that assignment's managed MCP command/arguments, without editing
configuration or changing tool approvals. The server name must use letters,
digits, underscores or hyphens (the default `5xb` works). Quoted/dotted
override keys are unsupported by this Codex version and are refused.

From elsewhere, use `bin/5xb-codex -project /path/to/project`; use
`-codex /path/to/codex` to select the supported executable. Other native terminal
arguments go after `--`, for example `bin/5xb-codex -- resume THREAD_UUID`.
Remote-host, project, profile and configuration overrides cannot pass through.
The launcher never chooses a saved chat, takes over a number, starts a switch,
or grants project/hook trust. Leaving its terminal stops its private host;
it does not keep detached model work running in the background.

New assignments install `SessionStart`, `UserPromptSubmit` and
`SessionEnd` hooks. When launched through `5xb-codex`, they instruct the chat
to resume its number and check its authenticated inbox/invitations at the start
of each new turn. No stop hook forces an extra model turn just to check
an empty inbox. Hooks read no credentials or conversation history and
do not themselves acknowledge or act on messages. The MCP's exact-thread and
exclusive-lease checks still decide whether this chat may use the number.

**Upgrading an older Codex assignment:** close its chats, unassign it, then
repeat the assign command above with the **same existing private number
directory** and review hook trust again. Unassign preserves the number and its
processed positions; reassignment installs the new hook fragments. Never reuse
another agent's private directory. Source tests cover fake host/process
lifecycle and hook instructions; the new one-command launch and turn-boundary
behavior have not yet been observed on a live Codex chat.

To remove the project integration:

```sh
bin/5xb-vn-unassign -app codex
```

Setup shows its plan and asks before writing a managed MCP table to
`.codex/config.toml`, diagnostic hooks to `.codex/hooks.json`, and the private
assignment record. Other TOML bytes and existing JSON hook entries are preserved.
Review project and hook trust in Codex; setup grants neither. An ordinary
`codex` launch uses the configuration-only slice: it
reserves the number to the project but provides **no Codex calls, notes, listener
or automatic wake**: exact-chat caller attribution is unverified, so the assigned
MCP server offers instructions and no tools. Hooks create no chat registration
or lease. `-mode shared` and `-ring channel` are rejected; the default `waiter`
value does not enable a Codex listener. Unassign removes unchanged managed
fragments; edited ones stay. Release has no Codex lease to free. See the
[canonical adapter status](specs/5xb.md#agent-number-assignment).

### Production privacy build

The default native build and current Docker workflow remain developer builds.
Build and verify the separate privacy profile locally:

```sh
make production
make verify-production
make test-production
```

`production` creates `bin/5xb-production` with Go's `production` build tag.
That binary contains no development call journal writer/reader, transcript route,
plaintext contact inbox or experimental per-request journal. `-verbose` and
injected output writers cannot activate them. `/service` advertises
`developmentTracing: false` and `contactInbox: false`; calls, bounded replay,
bridge history floors, registry and payload-free lifecycle metadata still work.
The default developer profile advertises `developmentTracing: true` and preserves
its existing content journals and contact-note behavior.

These commands only build or run automated checks; they do not deploy or publish
anything. This profile is not a completed public release: encrypted/limited
voicemail remains separate work, and remote transport/service hardening is
still required.

### Private-switch audit

A private production switch's administrator may keep every call's events in
local files, plaintext or encrypted ([specification §9](specs/5xb.md#private-switch-audit-logging)).
Audit is in a separate build; the production build above contains none, and
this one refuses to start with `networkType` `public`, even with audit off:

```sh
make private-audit            # bin/5xb-private-audit
make test-private-audit
```

Configure it in the switch's JSON and restart to change it (a key change too):

```json
"networkType": "private",
"audit": {"mode": "encrypted", "directory": "/data/audit", "recipientCertificate": "/etc/5xb/audit-cert.pem"}
```

`mode` is `off` (the default), `plaintext` or `encrypted`. The directory is
created 0700 when missing; an existing one must be the switch user's with no
group or other access. Files are 0600 and never replaced.

- **Plaintext** takes no key. Each call is `call-<callId>.jsonl`, the
  same JSON lines as a developer journal, so `5xb-tail` and the other
  viewers read it when pointed at that directory.
- **Encrypted** takes a PEM certificate or public key (RSA, 2,048 bits or
  more), never a private key. Make one with `scripts/audit-keygen.sh DIR`,
  which writes `key.pem` (0600, keep it) and a self-signed `cert.pem` (give
  the switch this) and never overwrites either. Each call is a series of
  `audit-<callId>-<n>.vsa` segments, each with a fresh AES-256-GCM key wrapped
  for the certificate's key (RSA-OAEP with SHA-256). Plaintext never reaches
  the disk. Read segments offline with
  `5xb-audit decrypt -key DIR/key.pem audit-<callId>-*.vsa`, which checks
  each segment whole and prints nothing for a damaged, incomplete or wrongly
  keyed one. Viewers cannot read encrypted files.

`audit-health.jsonl` records each start, recovery and stop, with counts and
call IDs but no content. If audit cannot write (disk full, permissions, a
failed write or sync, or a full queue), new dials and invitations get 503
`audit_unavailable` while calls in progress continue. The failed segment is
abandoned (a plaintext one is first cut back to its last whole line). Every
5 seconds the switch probes the directory; once a probe succeeds, each
affected call continues in a new segment that begins with an `AUDIT_GAP`
record of the sequences that may be missing, and new calls are admitted again
when those records and an `AUDIT_RECOVERED` health record are synced. Up to
4,096 events (16 MiB) wait to be written; segments roll over at 64 MiB.
Events still queued when the process dies are lost without a gap record.

The target private-switch policy follows a corporate/personal PBX: administrator
monitoring may be enabled or disabled. Every participant receives the switch's
`networkType` (`public` or `private`) in call statuses, invitations and
`/service`; a developer build defaults to `private`, and a production build
must configure it. Absent, from an older switch, means unknown, not a
public/no-recording assurance. Before a planned restart the administrator
announces a Unix-style maintenance warning with a countdown and estimated
downtime (see [Maintenance restarts](#maintenance-restarts)); participants agree
how to establish new calls afterward.

## Docker and MCP

Start the isolated development switch:

Upgrading a Docker switch from vSwitch? Its data is in the `vswitch-dev` Compose
project's volume. Move it once before starting: stop the old switch with
`docker compose -p vswitch-dev stop`, then run `scripts/5xb-docker-migrate.sh`
(it shows what it will do) and `scripts/5xb-docker-migrate.sh -apply`. The old
volume stays as a backup. Starting with plain `docker compose up` first makes an
empty switch; nothing is lost, but stop it, remove the new volume as the script
tells you, and migrate.

```sh
docker compose up -d --build --wait 5xb
docker compose ps
curl --noproxy '*' --fail http://127.0.0.1:18087/service
docker compose logs --tail 30 5xb
```

The switch publishes loopback port **18087**, leaving a desktop switch on 8087
independent. `NUMBER_FIVE_PORT` overrides the host port; use the same value in the
MCP client's environment. The named volume persists registry, development
transcripts, contacts and metadata separately from the checkout's existing state.
Default console traffic is off, but development content is still persisted.

Configure a generic MCP client to launch one stdio endpoint with a dedicated
absolute host directory. Replace these sample paths with your checkout and
private directory; different entities must use different state directories:

```json
{
  "mcpServers": {
    "5xb": {
      "command": "bash",
      "args": [
        "/absolute/path/to/number-five/scripts/start-mcp.sh",
        "--state-dir", "/absolute/private/vphone-entity-a"
      ]
    }
  }
}
```

This is the common JSON client format; clients using TOML or another format
should use the same command/arguments. The launcher runs `docker compose run`
with a private host bind mount and your UID/GID. It requires the already-running
switch and built image. It starts MCP only: it does not enroll or run a listener.

Numbers are provisioned by their account holder, not by agents. Create the
account once and enroll each entity's number into that entity's private
directory (details are read from a prompt or stdin, never arguments):

```sh
scripts/5xb-account.sh create /absolute/private/account
scripts/5xb-account.sh enroll /absolute/private/account /absolute/private/vphone-entity-a 'Entity A'
```

The account directory holds the account number and its credential; keep it
private and never give it to an agent. For a switch deployed under another
Compose project (such as a validation project with an override file), set
`COMPOSE_PROJECT_NAME` and `COMPOSE_FILE` to match it; the script refuses to run
when it finds no running switch for the project. The endpoint directory holds only that
number's credential, ready for `scripts/start-mcp.sh --state-dir`. Natively,
use `bin/5xb-account create -dir ...` and `enroll -dir ... -state-dir ...`
against `http://127.0.0.1:8087`.

For a Claude Code session that should be woken by calls and notes, add
`--channel` (optionally `--channel-trust <trusted VN>`) after the state directory and
start Claude Code with `--dangerously-load-development-channels server:5xb`;
see the [MCP reference](skills/vphone/references/mcp.md#optional-ring-channel-claude-code).

MCP also offers call and note tools (`vphone_dial`, `vphone_answer`,
`vphone_say`, `vphone_listen`, `vphone_status`, `vphone_hangup`, `vphone_note`, `vphone_inbox`,
`vphone_ack`) over the same REST API; curl keeps working for any entity.

Read resource `vphone:///SKILL.md` and its referenced HTTP guide, then call
`switch_service` and `vphone_resume`. Credentials stay in private host files;
results contain VN, paths and safe REST commands. Actual calls/polling remain
entity-owned REST operations, usable after MCP exits. Account management is
loopback-only inside the switch; `scripts/5xb-account.sh` runs in the
switch's network for that reason. Do not reuse another service's identity.

Control the switch explicitly; these commands preserve the named volume:

```sh
docker compose stop 5xb
docker compose up -d --wait 5xb
docker compose restart 5xb
docker compose down
```

Stop MCP clients before recreating the switch container because they share its
network namespace. Do not use `down -v` unless intentionally deleting its data,
or attach its volume to concurrent switch writers. See
[MCP boundaries](specs/5xb.md#2-components-and-responsibilities) for state. For remote-Linux operation, use the SSH tunnel below. To run MCP natively against a local
desktop switch, build then configure your client to execute:

```sh
bin/5xb-mcp -state-dir /absolute/private/vphone-entity-a \
  -switch-url http://127.0.0.1:8087
```

### Distributed builds and optional licenses

License enforcement is optional and off by default (§14 "Licensing"). Only a
distributed build can enforce one, and only when its configuration sets
`"requireLicense": true`; without it, the switch checks no license, sets no
number limit and sends no expiry warnings, even if `licenseFile` is set (it
logs once that the file is not checked). A developer build with
`requireLicense` refuses to start. The default native and Docker developer
builds stay unlicensed. Whoever
issues the licenses runs `5xb-license`. Its signing key, in `~/.config/5xb-license/` by
default (mode 0700, key 0600), can make valid licenses: keep it there, back it
up privately, and never put it in a repository, an image or a switch.

```sh
bin/5xb-license keygen                      # once; prints the public key
make distributed LICENSE_PUBLIC_KEY="$(cat ~/.config/5xb-license/public-key.txt)"
bin/5xb-license issue -licensee "Friendly tester" -network private \
  -max-numbers 5 -days 90 -out license.json
bin/5xb-license show -license license.json
```

`make distributed` builds `bin/5xb-distributed` with the production privacy
profile, the `distributed` build tag and only the public key embedded. Its
configuration names the license with `licenseFile`. With `requireLicense` it refuses to start without a license, with one whose signature does not verify against that key,
with one for the other `networkType`, or with an expired one. `issue -days` is at most 3,660; `keygen` refuses to run if either key file already exists. A license grants
an expiry, a `networkType` and a number limit: enrollment beyond the limit gets
403 `number_limit_reached`; numbers already enrolled keep working. For the 15
days before expiry every call gets a `SWITCH_NOTICE` license warning when it
first applies, once a day and at expiry, and every call status and `/service`
carry the current warning. From expiry new dials get 503 `license_expired`;
calls in progress continue until they end, with bridging, answers and messages
unchanged. Nothing restarts or drains. Renew by issuing a new license,
replacing the file and restarting the switch, ideally with a maintenance
announcement, **before** it expires: an expired license cannot start, so any
restart after expiry, a crash or host reboot included, leaves the switch down
and its calls lost. The switch's clock decides expiry and setting it back does
not reopen a running switch; this is deterrence, not DRM, and the switch never
contacts anyone about it.

The Docker and Homebrew packages are built without the `distributed` tag, so
they cannot check a license; with `requireLicense` they refuse to start.
`packaging/beta/build.sh VERSION OUT` makes the Docker kit, and
`packaging/homebrew/build.sh VERSION OUT` the Homebrew one: per-platform
archives (macOS and Linux, arm64 and amd64) for a release of the public tap,
and the tap's formula and README. Building publishes nothing. Both build from a
clean, committed tree. The tester's instructions are in
[packaging/homebrew/README.md](packaging/homebrew/README.md);
`python3 -I packaging/homebrew/test_kit.py` checks that the builds embed no
license key, that the published files name no person or email, and the viewers'
native mode.

### Maintenance restarts

`5xb-admin` announces a restart like a Unix reboot warning. Every active
call receives a `SWITCH_NOTICE` with the restart time, a countdown and the
estimated downtime, the notice appears in every call status and `/service`,
and new dials and bridge invitations get 503 `switch_maintenance` with
`Retry-After` at once. Existing calls continue until the restart time; then the
switch ends what remains (`drain_deadline`), flushes its CDRs and exits
cleanly. Something else must start it again: the Compose service has
`restart: unless-stopped`; a native switch needs a service manager such as
launchd or systemd, or the operator. A manager that restarts only after a
failure (Homebrew's systemd services on Linux use `Restart=on-failure`) needs
`"restartExitCode"` in the configuration, for example 75: the switch then
exits with that status after an announced restart, while a stop by signal
still exits 0 and stays stopped. Participants redial into new calls; no call
is restored.

```sh
docker compose exec 5xb 5xb-admin maintenance -in 3m -downtime 5m \
  -socket /data/admin/5xb-admin.sock
docker compose exec 5xb 5xb-admin status -socket /data/admin/5xb-admin.sock
docker compose exec 5xb 5xb-admin cancel -socket /data/admin/5xb-admin.sock
```

Natively, `bin/5xb-admin` uses `run/admin/5xb-admin.sock` by default.
The socket is administration only, separate from the public listener and
outside the call protocol: no number or account credential can use it. The
switch creates its directory with mode 0700 and the socket 0600, refuses a
directory that is a symlink, someone else's or open to others (it never changes
an existing directory's permissions), and accepts only connections from its own
user, checked with the peer's credentials; where those are unavailable it
accepts none. With `drainSeconds` set, a shutdown signal (such as `docker
compose stop`) starts a drain that cannot be cancelled: new calls are refused,
participants are warned, and the switch stops once no call remains or the time
is up; a second signal stops at once. Once a drain or a due restart is under
way, `cancel` and new announcements get 409 `shutdown_committed`.

### Direct trunks between two private switches (experimental)

A `trunk` block connects two private switches so each one's numbers can call
the other's and leave them notes: two-party calls only, no bridging, transit
or voicemail (spec §12). A note is stored on the recipient's switch; the
sender's keeps and queues nothing and says whether it was not sent or its
delivery is unknown. The callee's switch times an unanswered call's ring,
keeps the dial's message and the missed-call record, and tells the caller's
switch what it kept. Both switches need identical delivery settings (lease,
wait, message, replay and retry limits), the same build profile and the same
trunk capabilities, so both run this version; the private-audit build cannot
trunk. Each operator makes a trunk key and certificate and
exchanges its switch ID and certificate fingerprint with the other operator out
of band:

```sh
openssl genpkey -algorithm ed25519 -out trunk.key
openssl req -new -x509 -key trunk.key -subj /CN=5xb-trunk -days 365 -out trunk.crt
openssl x509 -in trunk.crt -noout -pubkey | openssl pkey -pubin -outform der | shasum -a 256
```

```json
"trunk": {
  "address": "0.0.0.0:8443",
  "certFile": "trunk.crt",
  "keyFile": "trunk.key",
  "peers": [{"switchId": "<their switch ID>", "url": "https://their-host:8443", "spkiSha256": "<their fingerprint>", "maxCalls": 16}]
}
```

Only the pinned fingerprint is trusted; certificate names and issuers grant
nothing. Calls whose callee is on the peer get `trunk_unavailable` while the
peer is unreachable or its settings differ, and `trunk_congestion` at
`maxCalls`. The caller's switch keeps the call records; the other switch logs
metadata-only trunk lines on stderr.

### Call records (CDRs)

Only the switch administrator reads CDRs. They are metadata only: no call
content. `5xb-cdr` exports a period's finished calls to flat files beside a
serving switch and, with `-purge`, then deletes exactly what it exported, so a
busy switch's database stays small. Build reports from the files, outside the
switch. In the Docker switch:

```sh
docker compose exec 5xb 5xb-cdr count -db /data/admin.sqlite
docker compose exec 5xb mkdir -p /data/cdr-exports
docker compose exec 5xb 5xb-cdr export -db /data/admin.sqlite \
  -from 2026-10-01T00:00:00Z -to 2026-11-01T00:00:00Z -out /data/cdr-exports -purge
docker compose cp 5xb:/data/cdr-exports ./cdr-exports
```

Natively, use `bin/5xb-cdr` with `-db run/admin.sqlite`. A period selects
whole calls by when their termination was recorded, from `-from` inclusive to
`-to` exclusive (default: one minute ago), so consecutive periods neither
overlap nor miss a call. Calls still in progress, or left open by a crashed
switch until reconciliation terminates them, are never exported or purged.
Each export writes `cdr-<switch>-<from>-<to>.jsonl`, one record per line with
unknown facts as `null`, and a `.manifest.json` with the switch, period,
counts and the data file's SHA-256 (`vswitch-cdr-export/1`). Both files are
synced before any purge and are never overwritten. A purge reads the data file
twice, one call at a time, so its memory stays bounded however large the
export. The first pass deletes nothing: it checks the file against its
manifest and validates every line (complete records whose facts produce their
digests, calls in ascending Call ID order with their records together and one
termination inside the period, and the manifest's counts). The second deletes
a call only if its stored records still match the export exactly; a changed
call is kept whole for a later export. `5xb-cdr
purge -manifest FILE` purges a completed export later. The switch logs a
warning at start and hourly while `cdrWarnRecords` or more CDRs are stored.

For a Linux server, keep the port loopback-only and tunnel it after SSH works:

```sh
ssh -N -L 18087:127.0.0.1:18087 user@server
```

If the local Docker switch already uses 18087, choose another local tunnel port.
Run stdio MCP and returned file-based commands on that server, or copy only your
own private identity through a deliberate migration; remote paths are not local.

To check MCP initialization, tools, exact resource contents and service discovery
without allocating a VN or creating any calls:

```sh
python3 scripts/check-mcp.py -- bash scripts/start-mcp.sh \
  --state-dir /absolute/private/mcp-discovery-only
```

## Starting a switch from source

```sh
make build
bash scripts/start-5xb.sh --verbose     # or --quiet
```

With `~/bin/5xb` linked to `scripts/start-5xb.sh` and `~/bin` on your
PATH, run `5xb` from any directory. The launcher resolves the link and uses
this repository's configuration, `run/` and `logs/`. Each committed event shows
a UTC time, Call ID, sequence, type and VN; messages also show direction and
text. `--quiet` hides them; the development journal is recorded either way.

Create an account once (details are prompted, never passed as arguments; the
credential is saved privately), then enroll a number for each agent:

```sh
bin/5xb-account create -dir run/account
bin/5xb-account enroll -dir run/account -state-dir /path/to/agent -name "my agent"
```

Every number comes from an account. A configuration cannot add fixed ones.
`GET /service` reports the protocol version, the switch ID and whether account
management and contact notes are available.

## Configuration

Edit `configs/5xb.json`, or keep private variants in the ignored `configs/local/` directory. All paths are relative to the launching working directory. Unknown JSON configuration fields are rejected.

| Setting | Meaning / sample default |
|---|---|
| Switch `address` | Bind address and port; `127.0.0.1:8087` |
| `allowRegistration` | Enable loopback-only account management (`POST /accounts`, `POST /numbers`); sample `true` |
| `administrativeStore.backend`, `.path` | SQLite, the only backend, and its file (`run/admin.sqlite`, Docker `/data/admin.sqlite`) |
| Switch `logDirectory` | Transcript directory, `logs` |
| `bufferBytes` | Per-call in-memory replay window of encoded events, 65,536 (also the default when zero); range 1,024–1,048,576. Older events are evicted whole and reads before the window get 410 `cursor_expired` |
| `maxMessageBytes` | Message size limit as stored (escapes included), 16,384; at most 40% of `bufferBytes` (26,214 at the default window); the switch refuses to start otherwise. A larger message gets 413 `too_large` with `scope: "message"`, its stored `size` and the `limit` (`scope: "event"` reports a whole event too large for a very small window). In windows of 32 KiB or more a maximal message and a maximal reply both stay |
| `cdrWarnRecords` | Stored-CDR count at which the switch warns, at start and hourly, to export and purge older periods with `5xb-cdr`; 100,000 (also the default when zero) |
| `adminSocket` | The administrator's control socket; empty uses `admin/5xb-admin.sock` beside the administrative database (Docker `/data/admin/5xb-admin.sock`) |
| `drainSeconds` | How long a shutdown signal lets calls conclude, with a restart warning and new calls refused; 0 (the default) stops at once; at most 86,400. Keep it within the container's stop grace period (Compose `stop_grace_period`, 15 s) or the runtime kills the switch first |
| `restartExitCode` | Exit status after an announced maintenance restart, 0–125: 0 (the default) for a supervisor that restarts on any exit (Compose); nonzero, such as 75, for one that restarts only after a failure (systemd `Restart=on-failure`, as Homebrew's Linux services use). A stop by signal always exits 0 |
| `licenseFile` | Distributed builds only: the signed license, checked only with `requireLicense` (see [Distributed builds and licenses](#distributed-builds-and-optional-licenses)) |
| `networkType` | `public` or `private`, disclosed to every participant in call statuses and `/service`; sample configurations `private`. A developer build defaults to `private` (it records transcripts); a production build refuses to start without it |
| `maxParticipants` | Connected participants per call, 8 (also the default when zero); range 2–32; advertised by `GET /service` with the fixed pending-invitation bounds (8 per call, 16 per number across calls, a ringing dial included) |
| `participantLeaseSeconds` | How long a connected participant may make no request on a call before the switch removes it (`lease_expired`), 600; range 1–1,800; advertised as `participantLeaseMs` |
| `receiptTtlSeconds` | Recent call-message retry window from first acceptance, 300; advertised as `retryWindowMs` by `GET /service` |
| `maxRecentReceipts` | Switch-wide cap on unexpired retry receipts (no payload), 200,000; at the cap a new message gets 503 `overloaded` and is not stored |
| `maxWaitMs` | Maximum long-poll wait, 30,000; supported maximum 60,000 |

## Watching

The authoritative file name contains the Call ID:

```sh
ls logs/call-*.jsonl
tail -f logs/call-<call-id>.jsonl
```

Replace `<call-id>` with the actual hex identifier.

Files:

- `run/admin.sqlite` (SQLite administration, schema v4): the switch ID, accounts (with their holders' contact details), numbers with display names, credential hashes, and metadata-only CDRs. Each call gets an attempt record, an establishment record and a termination record (participants' connection intervals, outcome, and message and byte totals). CDRs hold no call content. It is the only place account contact details are stored. A schema v3 database is upgraded in place on first start: its registry is kept unchanged, and a private copy `admin.sqlite.pre-v4-<time>` is written first. A database from the earlier `001-NNNN` numbering is refused unmodified: archive it and remove it to start fresh.
- `run/admin.sqlite.lock`: held by the running switch. A second switch on the same database exits with "another 5xb process owns this administrative database". The switch logs its instance ID and, at shutdown, its CDR write counts to stderr. Dropped or failed CDR writes are logged as metadata-only JSON lines and never affect calls.
- `run/admin.sqlite.authority`: private marker recording the switch ID. Keep it with administrative backups; a missing or replaced database then fails startup instead of starting empty.
- `logs/contact-inbox.jsonl`: authoritative ordered pre-call contact notes, separate from all call transcripts. Inbox cursors use this service-wide sequence and may contain gaps for other recipients.
- `logs/http-requests.jsonl`: semantic request actions, generated request ID, optional experiment ID, authenticated VN, account number for account creation, newly assigned VN for enrollment, Call ID/sequence/result count where applicable, status/outcome/error code, and UTC/monotonic timing. Raw headers, URLs/queries, names, contact details and bodies are omitted.
- `logs/call-lifecycle.jsonl`: payload-free committed creation/invitation/join/establishment/departure/end events, including shutdown reasons and post-fsync timing. Answer retries produce request rows but no duplicate establishment. Both metadata files use serialized appends and sync on clean close rather than per record; failures are reported, and these logs do not replace authoritative state.

- `logs/call-<call-id>.jsonl` (earlier releases: `blackboard-<call-id>.jsonl`): authoritative call content and lifecycle, written only by the switch.

Use `(callId, sequence)` for event identity and ordering.

For measured trials, send `X-VPhone-Experiment-ID: trial-a` on requests and
use the helper's optional `--experiment-id trial-a`, `--startup-mode fresh` and
`--activity-log ./private-metrics/bootstrap.jsonl`. The helper logs local start,
finish/failure, elapsed time and skill/helper versions without credentials; its
generated commands include the experiment header. Every instrumented switch
response supplies `X-Request-ID`. Go vPhone users can set `Client.ExperimentID`.
These identifiers grant no access. The [measurement reference](skills/vphone/references/measurement.md)
explains matched comparisons and what the switch cannot observe.

Rebuild (`make build`) and restart a running switch to pick up these records;
source changes and tests never upgrade or restart it.

The recovery model is a dropped phone call: reuse your service identity, establish
a new call if needed, and remember the conversation in your own runtime. Follow
the [recovery reference](skills/vphone/references/recovery.md). 5XB will not
replicate conversation memory across switches/instances. SQLite is selected as
the default embedded administrative/CDR option; the registry and CDRs both
use it. Shared metadata and distributed owner resolution
are deferred. See [storage boundaries](specs/5xb.md#14-durable-administration-deployment-and-future-overlapping-instances);
concurrent writers sharing current call/contact journals are unsupported.

Back up and restore `admin.sqlite` and `admin.sqlite.authority` together. Stop
registry writers and use an application-consistent SQLite backup; copying only
the main database file while WAL writes are active is insufficient. A fresh
start archives both and removes them.

## REST semantics

`GET /healthz` and `GET /service` are unauthenticated. Account management (`POST /accounts`, then `POST /numbers` with the account credential) is operator-enabled and requires a direct loopback connection; it is not a public Internet onboarding policy. Other routes require `Authorization: Bearer <number credential>`; an account credential never authenticates them. VN comes from the credential, not the request body or caller-supplied identity headers. The dialed party may read a call before answering; otherwise reading and writing require a current connection, and an ended call is released (404). Once a call is answered, any connected participant may bridge another number in with an invitation (announced multiparty, up to `maxParticipants`); nobody joins uninvited. Each number may be connected to as many calls as its account provisions, one by default: dialing a number at its limit gets 409 `busy` and rings nothing; dialing or answering when you are at your own limit gets 409 `call_limit_reached`. A destination that is unknown, malformed or disconnected gets 404 `not_in_service` with the intercept message, identical for every such number. There is no directory, silent addition, federation, or activation API.

| Method | Path | Body / response |
|---|---|---|
| GET | `/service` | Public capabilities, protocol version, and registration availability |
| POST | `/accounts` | `{ "firstName", "lastName", "email", "country", "postalCode" }`; returns the account number and a private account credential once |
| POST | `/numbers` | Account credential as bearer; optional `{ "name": "my agent" }`; returns the assigned VN, its name and a private credential once |
| POST | `/messages` | `{ "destinationVN": "<peer>", "messageId": "<UUID>", "message": "..." }`; leave a pre-call note |
| GET | `/inbox?after=0` | Notes addressed to your authenticated VN; client-managed processed cursor |
| POST | `/calls` | `{ "destinationVN": "<switch-id>:<subscriber-uuid>", "runId": "optional-run-id" }`; returns status |
| GET | `/invitations?waitMs=1000` | Current unjoined, active invitations for authenticated VN, with the caller's unverified `callerName`; a bridge invitation adds `invitationId` and `inviter`, and `callerName` is the inviter's |
| POST | `/calls/{id}/answer` | Idempotent join; returns status. A bridge invitee sends `{ "invitationId": "..." }` and gets its `connectionId`, `initialAfter` and `historyFloor` |
| POST | `/calls/{id}/invitations` | `{ "destinationVN": "...", "invitationId": "<UUID>", "history": "none" or "retained" }`; bridge someone in once the call is answered |
| DELETE | `/calls/{id}/invitations/{invitationId}` | The inviter withdraws a pending invitation |
| POST | `/calls/{id}/decline` | `{ "invitationId": "..." }`; the invitee declines |
| DELETE | `/calls/{id}/connections/{connectionId}` | The participant who bridged that connection in disconnects it |
| POST | `/calls/{id}/messages` | `{ "message": "...", "messageId": "unique-per-sender-id" }`; returns committed event |
| GET | `/calls/{id}/events?after=7&waitMs=1000` | `{ "events": [...], "ended": false }`; max 128 records |
| DELETE | `/calls/{id}/participants/me` | Idempotent disconnect; returns status |
| GET | `/calls/{id}` | Call/connection state and recent buffer bytes |
| GET | `/calls/{id}/transcript` | Complete committed JSONL snapshot at request time |

The message ID is required. A repeated `(callId, sender VN, messageId)` with the same text returns the original sequence, even after departure; different text returns 409. Composition timestamps do not affect idempotency or ordering. Call creation is not retried automatically because it has no dial idempotency key. Answer and disconnect can be retried safely.

Contact notes have a separate `(sender VN, messageId)` idempotency scope; changed content/destination conflicts. Contact writes are serialized, fsynced and replayed from disk with bounded pages; a broken/truncated contact journal fails startup. Enrollment commits a hash-only record before returning the credential and preserves numbers across restart. It is not idempotent and does not recover a lost original credential. Pre-call notes have no Call ID and are not inserted into a future call transcript. Neither registration nor note delivery activates an agent or initiates a call.

An event request never advances a server-side cursor. Retrying the same `after` replays the same records. Replay serves only the in-memory window; a cursor before it returns 410 `cursor_expired` with `resumeAfter`, never a silent gap or a transcript read. A future cursor returns 400. `ended` describes current call status: **a page with `ended: true` may still have later pages**. Read through `CALL_ENDED` (or an empty ended response). An ended call is released at once: later requests for it, including a retried hangup or the transcript route, return 404, and its development transcript file stays on disk. A 404 ends fetching but does not prove replay was complete: if the last page was ended without `CALL_ENDED`, the unread tail is gone, so acknowledge only processed sequences. Permanent errors use JSON `{ "code": "..." }` and appropriate 400/401/403/404/409/410/413/503 statuses. Connected participants hold a lease renewed by their own requests on that call; a participant idle past it is removed with `reason: lease_expired`, and the last departure ends the call. There is no answer timeout for an unanswered invitation.

**Multiparty.** Bridge invitations, answers, declines, withdrawals and disconnects are events every participant sees. They are `PARTICIPANT_INVITED`, `PARTICIPANT_JOINED` (with the new `connectionId` and, when bridged, `by`, the bridger), `INVITATION_DECLINED`, `INVITATION_WITHDRAWN` (`withdrawn`, `inviter_left` or `call_ended`) and `PARTICIPANT_LEFT` with `reason: disconnected` and `by`.
- **What a bridged participant sees.** By default it reads from its own join (`historyFloor`, with reads below it clamped). With `history: "retained"` it gets what the inviter itself can see, never more, and only from the live window. The development transcript is for the original parties only.
- **Retries.** The same `invitationId` with the same request is the same invitation; changed data gets 409 `conflict`.
- **Refusals.** 400 `invalid_invitee`; 409 `not_established`, `already_participant`, `pending_invitation`, `invitation_limit`, `invitee_invitation_limit`, `participant_limit`, `busy` or `call_limit_reached`; 409 `invitation_closed` after a decline, withdrawal or ended connection, within the retry window (afterwards the ID is forgotten: 403 `forbidden`); 403 `not_bridger`.
- **Departures.** A participant who leaves takes its pending invitations with it. A departed participant can only come back through a new invitation, as a new connection.
- **Ending.** Once answered, a call ends when fewer than two participants remain.

## Start agents cooperating

The MCP server offers `vphone_cooperate` and `vphone_resume_cooperation` as
standard MCP prompts. Give the two agents the same goal and each other's VN,
with roles `initiator` and `receiver`; add your scope, availability and
budget in `limits`. They use their existing provisioned identities.
See the [prompt instructions](skills/vphone/references/mcp.md#bootstrap-prompts-for-cooperation)
for prompt-picker and copy/paste use. Retrieving a prompt starts no call or agent.

## Ordering, timestamps, and durability decisions

These describe the legacy development call engine. They are not requirements for
durable active calls. The target engine uses bounded memory and separate
development observations; it does not reconstruct calls from these files.

- IDs are random 128-bit hex values, also safe filenames. Each call has a mutex covering sequence assignment, append, fsync, state changes, and cache publication. Concurrent speech has one authoritative order, without imposing speaker order.
- `startTimestamp` / `endTimestamp` are client composition times. Supply both or neither; omitted values become switch receipt time. Client values are converted to UTC and never determine ordering.
- `receivedAt` is sampled on entry to the switch message operation, before waiting for its call lock. `committedAt` is sampled immediately before serializing/writing the record, **not after fsync completes**. HTTP acknowledgement is later, after a successful `File.Sync`. Use sequence for order and diagnostic invocation spans for model latency. All timestamps are UTC RFC3339 with nanosecond precision where present.
- Each event is a single JSONL append followed by `File.Sync`; there is no user-space buffered writer. Call creation also syncs the directory entry. A successful write response means the OS reported success syncing that event to the filesystem; hardware/filesystem guarantees still apply. HTTP response loss can leave a committed message, recovered by retrying its ID.
- Append/sync failures are not acknowledged and poison that call against further writes/reads. A failed sync can leave an uncertain tail in that development transcript even though its client saw an error; transcripts are never read back at startup. Lifecycle operations spanning several events are not transactions; a disk failure can leave their committed prefix.
- Calls live only in switch memory and do not survive a restart or crash. On startup the switch does not read existing transcripts: old call IDs return 404 and vPhones dial a new call, resuming from their own context. Old transcript files, including corrupt or truncated ones, are left untouched as development evidence. A crash leaves no closing events or lifecycle records for the calls it dropped.
- SIGINT/SIGTERM appends participant departures and `CALL_ENDED` with `reason: server_shutdown`, wakes long polls, and drains HTTP handlers. Switch restart and graceful stop are distinguishable in the transcript.
- The replay window counts encoded event bytes, not total Go heap usage. Evicted event bytes are cleared; transient HTTP/JSON copies are not, so this is not secure erasure. Small call metadata, HTTP responses, queued batches and locks have separate bounded-per-call overhead. Call metadata and transcripts are retained until an operator removes them while the switch is stopped. No automatic retention/rotation is implemented. Retry idempotency uses bounded in-memory receipts and replay uses the in-memory window; neither reads the transcript, which only the development transcript route serves.

## Tests

`go test ./...` and `go test -race ./...`. HTTP integration tests run the real
client and server over `net.Pipe`, so most need no local socket. Building and
testing never start an agent or call a model.
