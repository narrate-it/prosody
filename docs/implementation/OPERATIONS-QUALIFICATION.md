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
2. `GET /api/briefings/session` (cookie) → `{csrf, workspace_id, person_id}`.
3. `POST /api/briefings/submit` (cookie + `X-CSRF-Token` + `Origin`) with a tiny
   briefing `{title, source, instructions, model, max_tokens, prompt_tokens,
   prompt_price_micro_usd_per_million, completion_price_micro_usd_per_million,
   audio:{model, voice, prompt_tokens, max_completion_tokens, prices}}` → `202`
   `{resource_id, job_id}`. Spend bounded by the ledger caps + tiny caps.
4. Poll `GET /api/briefings/published?resource=<id>` → published script JSON
   (sole-worker rewrite dispatch → settlement → completion+publication).
5. Poll `GET /api/briefings/audio/published?resource=<id>` → `audio/mpeg` bytes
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
