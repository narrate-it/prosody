# Submit -> generate -> listen: server-side qualification + device re-test

Status: prepared at AMOS pin 9975526e (#563 merged), PR #90. Live qualification
evidence is appended below once executed against the deployed host with the REAL
BYOK OpenRouter provider. No iOS device acceptance is claimed by this document.

## Architecture (what is activated)

Two paid single-stage lanes (`backend/operations`), each the reviewed
`app/paiddispatch` + `app/publicationtx` pattern (one original dispatch identity,
one settlement atomic with publication, journal-before-transport):

- `prosody.briefing.script` — budgeted OpenRouter rewrite, publishes `script_sha256`
  / `published_at`.
- `prosody.briefing.audio` — budgeted OpenRouter `/audio/speech` (mp3), binds the
  exact published script bytes, publishes `audio_sha256` / `audio_published_at`
  (requires the script publication first). A script intake with an `audio` intent
  chains the audio job AFTER the script publication's known COMMIT.

The checkpoint-family `prosody.briefing.plan` lane still fail-closes
(`ErrStageAdvanceBlocked`): #563's settled next-stage admission handle is
repo-internal in AMOS (external modules cannot mint it). The joint journey does
not need it.

ONE application sole-worker (`backend/host`) claims only `prosody.briefing.*`
(`ClaimKinds`); the AMOS host worker claims only `delivery.Kind`. No second
scheduler. Routes are `RequireSession` (native session + CSRF).

## Server-side qualification (curl/cookie-jar, real provider)

Prereqs: deployed host from the merged commit; operator applied
`packaging/linux/operations-schema.sql` + runtime grants; `ops.json` + BYOK key
file (0600) + artifacts dir delivered; `prosody-host` restarted, 0 restarts,
journal `serving native account host on :443` + `application operations worker
enabled`.

1. Sign in (existing qualification account, credential): `POST /auth` with
   `Origin: https://api.prosody.chat` and JSON `{email,password}` → `303`, sets
   `__Host-amos_session` cookie (cookie jar).
2. `GET /briefings/session` (cookie) → `{csrf, workspace_id, person_id}`.
3. `POST /briefings/submit` (cookie + `X-CSRF-Token` + `Origin`) with a tiny
   briefing `{title, source, instructions, model, max_tokens, prompt_tokens,
   prompt_price_micro_usd_per_million, completion_price_micro_usd_per_million,
   audio:{model, voice, prompt_tokens, max_completion_tokens, prices}}` → `202`
   `{resource_id, job_id}`. Spend bounded by the ledger caps + tiny caps.
4. Poll `GET /briefings/published?resource=<id>` → published script JSON
   (sole-worker rewrite dispatch → settlement → completion+publication).
5. Poll `GET /briefings/audio/published?resource=<id>` → `audio/mpeg` bytes
   (chained audio dispatch → settlement → completion+publication). Save the mp3;
   assert non-empty, `Content-Type: audio/mpeg`, valid MPEG frame sync, playable
   (ffprobe/afplay). Record `X-Artifact-SHA256`.
6. Reconcile evidence: query `app_paid_attempts` (journal: original identity,
   request digest, charge basis, settlement=`succeeded`, committed receipt) and
   the free generation-cost observation. Assert exactly one paid call per lane.

## Exact iOS device re-test steps (NOT claimed here)

1. Install the release-configured build bound to issuer origin
   `https://api.prosody.chat` / audience `https://api.prosody.chat/` (TestFlight
   beta gate separate from preview).
2. Sign in via ASWebAuthenticationSession: authorize → consent → native
   passwordless (magic-link/passkey) or credential → app callback
   `run.prosody.prosody:/oauth/callback` → PKCE token exchange. Verify expiry +
   revocation.
3. Submit a briefing from the app (script + audio intent). Observe sole-worker
   dispatch server-side; confirm the published script appears in the feed.
4. Confirm the published mp3 streams to the app player; play to completion.
5. Lock-screen queue / now-playing metadata; interruption (call/Siri) resume;
   progress persistence across background/foreground; private media access only
   for the signed-in workspace; team settings selection.
6. Re-test sign-in browser return on a real iPhone (the #577 fix): non-resumable
   sign-in lands on account home, resumable flow resumes `/oauth/consent`.

Each device step keeps its own acceptance gate; this runbook records the path,
not a claimed result.

## Obtained result (2026-12-18, REAL provider, merged commit 04ab6ee)

Deployed binary: linux/amd64 built from merged `04ab6eec596cafce78b0fdbd90614da769d82d76`
(PR #90 + #91), SHA-256
`db1d5c858cd4650d3a054cdda1f4ce411b9988fe93833095c1004bf0887c3a3a`, installed
`/opt/prosody/bin/host` (root 0755). Linode 113915900 (104.237.154.247).
`prosody-host` active, `NRestarts=0`, journal `application operations worker
enabled (prosody.briefing lanes)` + `serving native account host on :443`;
`GET /` and `GET /readyz` → 200; zero worker errors since start.

Operator custody applied: dedicated `prosody_operations` role created via the
managed-PG admin (CREATEROLE), granted CONNECT/USAGE + SELECT/INSERT/UPDATE on
`amos_jobs`/`app_*` + SELECT on `workspaces`/`identity_persons`; issuer
`prosody_runtime` grant inventory restored (no app grants); `ops.json` (0600),
BYOK key file (0600, 73 bytes, never echoed), artifacts dir (0700) under
`/var/lib/prosody-custody`.

Joint journey (curl/cookie-jar, existing qualification account
`qual-589ec1b3c345@qual.prosody.chat`, credential sign-in):

1. `POST /auth` → 200 `{"authenticated":true}`, `__Host-amos_session` cookie.
2. `GET /briefings/session` → 200, workspace `01a28632-1312-7546-b289-c73a51fd5837`,
   person `01a28632-1312-7534-a731-49f74f80f3c2`, CSRF token.
3. `POST /briefings/submit` (X-CSRF-Token + Origin) → 202, resource
   `01a28703-8817-72cb-b13e-50edfba285ca`, script job
   `01a28703-881a-70f0-ac88-2128dd1f0e16`. Tiny briefing + audio intent
   (rewrite `openai/gpt-4o-mini` max_tokens 120; speech
   `elevenlabs/eleven-turbo-v2` voice `9BWtsMINqrJLrRacOk9x`).
4. Sole-worker dispatch → REAL OpenRouter rewrite → settlement → completion +
   publication. `GET /briefings/published?resource=…` → 200, version 5,
   `published_at 2026-12-18T02:38:06.740823Z`, script text: "The Prosody service
   successfully converted a written briefing into a spoken audio version using
   OpenRouter and text-to-speech synthesis." Manifest: model `openai/gpt-4o-mini`,
   generation `gen-1797561486-Jqod7OkG6dg5xwT8Dtb8`, sha256
   `845a9bcb7680db3810097099b65f831f71876aa146574d60290326df0715ac9c`,
   prompt/completion tokens 72/24, cost 26 micro-USD, basis `actual`.
5. Audio auto-chained AFTER the script publication's known COMMIT → REAL
   ElevenLabs synthesis → settlement → completion + publication.
   `GET /briefings/audio/published?resource=…` → 200, `Content-Type: audio/mpeg`,
   134208 bytes, `X-Artifact-SHA256
   a23c12d35a3c6c507c9ea43bcfdb5b7a922bda54a2498403575f04b5ba5805da`.
6. Playable mp3 ASSERTED: `ffprobe` format_name `mp3`, duration `8.385250`s,
   bit_rate `128041`; `ffmpeg -f null` full decode exit 0 (no corruption).

Settlement / reconcile evidence (`app_paid_attempts` journal + `amos_jobs`):

| lane | action | outcome | settlement | basis | charged micro-USD | generation | attempt_count |
| --- | --- | --- | --- | --- | --- | --- | --- |
| script | execute | response_received | succeeded | actual | 26 | gen-1797561486-Jqod7OkG6dg5xwT8Dtb8 | 1 |
| audio | execute | response_received | succeeded | reserved | 300000 | gen-tts-1797561486-QbRJkekqXHS5lC3OUeHM | 1 |

Both jobs `succeeded`, `reconciliation_attempt_count=0`, `manual_review=false`;
committed receipts present (`committed_at`/`receipt` non-NULL). Exactly ONE paid
call per lane. Resource row version 5, `published_at` and `audio_published_at`
both non-NULL, script/audio sha256 match the served artifacts.

Free generation-cost observation (provider's own figures, settlement reconcile):
- rewrite `openai/gpt-4o-mini`: total_cost_usd `2.52e-05` (81 prompt / 34 completion).
- speech `elevenlabs/eleven-turbo-v2-20260930`: total_cost_usd `0.00544`.

**Total REAL spend ≈ $0.0055** (the audio ledger charge of 300000 micro-USD is the
documented conservative reservation; real provider cost is $0.00544). Within the
≤ $50/month operating budget; ledger caps ($1 / 500000 tokens per process) held.

This is server-side joint-journey qualification with the real BYOK provider. It
is NOT iOS device acceptance; the exact device re-test steps above remain a
separate gate.
