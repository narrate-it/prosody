# Linux base packaging (selected custody base)

AMOS ADR 108 selects a standard POSIX-enforcing Linux base for the native
account host. The Nanos/TFS unikernel packaging (`packaging/nanos/`) is
superseded for the issuer host: TFS reports `mode=0777`, `nlink=0`, `mtime=0`
and enforces no Unix permissions, so the AMOS recovery-key custody boundary
refuses it (`open key store: recovery key provider unavailable`). A real
unikernel boot of the public `recovery/filestore.ProbeCustodyBase` diagnostic
reports `Compatible:false`; on Linux it reports `Compatible:true` and the same
store opens and admits. See the AMOS qualification record
(`docs/evidence/recovery-custody-base-20261216.md` in the AMOS repository) and
the session sitrep.

## Base requirements

- Standard Linux kernel + filesystem that reports and enforces POSIX metadata
  (ext4/xfs on a normal VM disk qualify; the colima qualification used ext4).
- **Qualify the base before provisioning custody**: run the operator probe
  `backend/baseprobe` (public AMOS `filestore.ProbeCustodyBase`) on a scratch
  directory of the target filesystem. Proceed only on `Compatible:true`.
- Co-locate the host with the database region. The AMOS production host has a
  fixed two-second aggregate runtime-binding/readiness budget; the
  qualification measured ~1 s for three sequential verified-TLS pool opens at
  ~50 ms RTT, which exhausts the budget from a distant vantage point. Same-
  region deployment (Linode us-west ↔ managed PG us-west) is the operating
  configuration.

## Provisioning (operator, reviewed)

1. Build `backend/host` for linux/amd64 from the reviewed commit; install at
   `/opt/prosody/bin/host` (root-owned, 0755).
2. Create the `prosody` service user. Create `/var/lib/prosody-custody` owned
   by `prosody`, mode 0700.
3. Deliver operator custody into `/var/lib/prosody-custody` (owner `prosody`):
   `db/` (installation.json with `storeDir` rewritten to
   `/var/lib/prosody-custody/keys/store`, roles.json — including the dedicated
   `prosody_events` journal role, never the issuer runtime role, for the SNS
   envelope journal — ssl.json), `keys/store`
   (0700 dirs, 0600 key files), `tls/` (cert.pem/key.pem 0600), `ses.json`,
   `cursor.key` (0600, persistent), `aws/` (prosody-ses profile only, 0600).
   Secrets never enter the host binary, image or unit file.
4. Install `prosody-host.service` and `systemctl enable --now prosody-host`.
5. Verify: journal shows `serving native account host on :443`; HTTPS readiness
   responds with the operating certificate; `backend/sesqualify` reaches
   VERIFIED ACCEPTED against real SES/SNS.

## Linode staging adaptation (operator apply, separate gate)

`infra/linode` currently stages the Nanos app image + TFS custody volume. For
the Linux base: replace the app image with a standard Linux image carrying the
host binary + unit (or provision via cloud-init/SSH after first boot), replace
the TFS custody volume with an ext4 custody disk (or SSH-delivered custody),
keep the `booted=false` gate, the ≤512 MB custody-disk bound and the secret
rootPass, and add the instance IPv4/IPv6 to the prosody-db allow-list before
boot. The existing preview-reviewed cost ceiling (g6-standard-1 us-west,
≤ $12/mo) is unchanged. No instance is created by this packaging.

## TLS renewal

Let's Encrypt custody in `.private/acme/` (lego). Renew before ~2027-01-12,
re-copy to `tls/`, restart the service. Renewal remains an operating task.

## Application operations (submit -> generate -> listen)

The host composition (`backend/host`) mounts the `backend/operations` paid lanes
(`prosody.briefing.script` rewrite, `prosody.briefing.audio` mp3 synthesis) as
session-protected business routes beside the native account/issuer graph, driven
by ONE application sole-worker loop. It is enabled only when operator
`ops.json` custody is present; absent config serves the account graph alone,
visibly. The AMOS host worker claims only `delivery.Kind`; the application
worker claims only `prosody.briefing.*` (via `sqlstore.Config.ClaimKinds`), so
there is no second scheduler and no claim contention.

Operator provisioning (reviewed, separate gate; the host never installs schema):

1. Create a DEDICATED operations database role (never the issuer runtime role):
   `CREATE ROLE prosody_operations LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE
   NOREPLICATION NOBYPASSRLS PASSWORD '<generated>';` and add its password to
   custody `db/roles.json`. AMOS native readiness pins the issuer runtime role's
   grant inventory EXACTLY (`apphost/production_readiness.go`), so app-table
   grants on `prosody_runtime` would refuse host startup; the operations role
   keeps the runtime inventory untouched. The host refuses an `operationsRole`
   equal to the runtime role.
2. Apply the app-owned schema + operations grants as the installation owner:
   `psql ... -U prosody_owner -d prosody -f packaging/linux/operations-schema.sql`
   (generated from `operations.SchemaSQL()`; creates `app_briefing_resources`
   incl. `audio_sha256`/`audio_published_at`, `app_paid_attempts`,
   `app_stage_checkpoints`; grants SELECT/INSERT/UPDATE on those plus `amos_jobs`
   to `prosody_operations`, and SELECT on `workspaces`/`identity_persons` for
   personal-workspace scoping). The `amos_jobs` fragment is already installed by
   the native host. The role must exist before the grants run.
3. Deliver `ops.json` (from `ops.json.template`, incl. `operationsRole`) into
   `/var/lib/prosody-custody` (owner `prosody`, 0600). Budget caps are explicit;
   the BYOK key file path it names is delivered separately.
4. Deliver the BYOK OpenRouter key to the `openRouterKeyFile` path
   (owner `prosody`, 0600). The key never enters the binary, image, unit or logs.
5. Create the artifacts dir (`artifactsDir`, owner `prosody`, 0700). It MUST live
   under the unit's `ReadWritePaths` (`/var/lib/prosody-custody`); the template
   uses `/var/lib/prosody-custody/artifacts` because `ProtectSystem=strict` makes
   other paths read-only. The host's `OpenStore` creates it 0700 on first start.
6. Restart `prosody-host`; the journal shows
   `application operations worker enabled (prosody.briefing lanes)`.

Routes (all `RequireSession`; native session + CSRF middleware; unsafe methods
require the `X-CSRF-Token` header and an allowed `Origin`):

- `GET  /briefings/session` → `{csrf, workspace_id, person_id}`.
- `POST /briefings/submit` → script intake (optional `audio` intent chains
  the synthesis after the script publication's known COMMIT).
- `GET  /briefings/published?resource=<uuid>` → published script JSON.
- `POST /briefings/audio/submit` → manual audio intake for a published script.
- `GET  /briefings/audio/published?resource=<uuid>` → `audio/mpeg` bytes.

The personal workspace is resolved with a plain SELECT (operations role holds
SELECT on `workspaces`/`identity_persons`); this is application-owned scoping,
not a native current-workspace authority assertion. On-device playback
acceptance remains a separate gate.

Operating notes / disclosed limits:

- **Budget caps are per-process.** The provider ledger is in-memory and does not
  survive restarts; `budgetTokens`/`budgetCostMicroUSD` bound cumulative spend
  for one host process lifetime, and a restart resets them. They are a runtime
  safety ceiling, not a durable monthly invoice. Durable charge evidence lives in
  `app_paid_attempts` (per-attempt `charged_micro_usd`/`charge_basis`); reconcile
  monthly spend from that journal against the ≤ $50/month operating budget.
- **Audio chaining is best-effort after the script COMMIT.** A declared audio
  intent is submitted right after the script publication's known COMMIT; a crash
  in that window or a transient intake error leaves the script published and the
  intent not auto-retried (fail-visible, stderr). The manual audio intake
  (`POST /briefings/audio/submit`) remains available and is admitted again
  after a terminal audio failure (fresh idempotency key + pending-job guard).
- **Audio intake concurrency.** The default audio idempotency key is fresh per
  intake; a row lock + pending-job guard in one transaction serializes concurrent
  intakes so a still-pending attempt is never raced into a second paid dispatch.
  Retry after a terminal (dead) attempt is admitted under a new original identity.

## Verified email enrollment

This release requires combined19 and the additional table in
[email-enrollment.sql](email-enrollment.sql). Back up the running host and
confirm that the table is absent on first install. Stop the old host before
granting the runtime access. Its exact privilege check rejects the new grant.
Run the script once using the identity schema owner with
`psql -X -v ON_ERROR_STOP=1 -v runtime_role=prosody_runtime -f email-enrollment.sql`.
Install the matching host, restart and verify HTTPS readiness before distributing
the app. For rollback stop the host and revoke SELECT and INSERT on
`public.identity_email_enrollments` from the runtime before restoring the old
binary. Preserve the table and existing rows. Regrant those privileges when
resuming this release. The older host cannot sign in email-only accounts.

New users and returning users enter their email and a six-digit code on the
same device. A first successful verification creates a personal account.
Outstanding codes require the original server process. Request a fresh code
after a restart. All accounts share the deployment spending limit.

## Agent submissions

The remote Streamable HTTP endpoint is `https://api.prosody.chat/mcp` on
installations with agent access enabled. Choose an OAuth client with a public
HTTPS client ID metadata document (CIMD), an exact HTTPS callback, and PKCE
S256. Loopback callbacks and dynamic registration are unsupported. Sign in
to the account host in the browser used for authorization. Approve only
`prosody.messages.submit-text` for the personal workspace. A phone login does not
sign in that browser. Disconnect through the client to revoke its token.
For account-side revocation, the session-authenticated API returns JSON at
`GET /mcp/oauth/grants`. Form POST to the same path with the selected
`grant_id` and the session's `_csrf` value returns 204 on success. There
is no in-app grant manager yet.

Call `prosody_submit_text` with an object like this.

```json
{"idempotencyKey":"morning-2026-12-23-001","title":"Morning update","text":"The build finished. All inbox tests passed."}
```

Text can contain up to 4096 characters. The optional title allows 160
characters within 512 UTF-8 bytes. Use a fresh key of up to 256 UTF-8 bytes
per message and retry uncertain submissions with the same key and content.
The accepted receipt gives itemId, workId and acceptedAt. Prosody condenses
the source and generates speech asynchronously using the existing provider
budget. Open the iPhone inbox after publication. Agents have no inbox read
tool and cannot specify a recipient, provider or voice. Source text is stored
in the private application database and sent for processing. Avoid secrets.

### Operator activation

Use this only on an existing combined19 installation with email enrollment,
the operations schema, roles and worker custody already configured. Back up
the database and verify restore capability before the maintenance window.
From backend/host run `go run ./cmd/agent-schema > agent.sql` and review
the generated ledger suffix. Test on an isolated copy first. Drain writes and
stop the host. Apply agent.sql once as the database owner with psql
`-X -v ON_ERROR_STOP=1`, then apply packaging/linux/agent-capacity.sql.
Use a systemd drop-in with the following service setting for the new binary.

```ini
[Service]
Environment=PROSODY_AGENT_MCP=1
```

Reload systemd, start the host and check /readyz, unauthenticated /mcp
(401), /.well-known/oauth-protected-resource/mcp and
/.well-known/oauth-authorization-server. Confirm native login remains available.
The ledger now ends at 22. Reverting only the binary or flag is unsafe.
Before reopening writes restore the snapshot and prior unit together if
verification fails. After reopening writes preserve accepted jobs and repair
forward.

Repeat agent-capacity.sql as owner after new registrations to enable their
first submission. It reserves 4 MiB of logical replay metadata per personal
account within 16 GiB installation capacity. OAuth storage starts at 4096
records. Monitor both limits separately from paid usage. Never give the web
role allocation rights. The older integration/amos prototype is independent
of this host.
