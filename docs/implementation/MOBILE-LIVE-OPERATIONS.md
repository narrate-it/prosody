# Mobile wired to the live briefing operations (sign-in + submit + listen)

Status: source landed on `feat/mobile-live-operations`; hermetic suite green;
server-side live integration PASS (`integration/briefingslive/result.json`).
No iOS device acceptance is claimed by this document.

## What the app now does (full-service build)

The production entry point `BriefingsApp` (`mobile/lib/main.dart`) composes the
LIVE session-protected briefing operations against `https://api.prosody.chat`:

- **Sign-in** (`BriefingsSession`, `mobile/lib/data/briefings_session.dart`):
  native passwordless magic-link. `POST /magic-link {email}` (Origin) -> `202` +
  `__Host-amos_magic_<challenge>` flow cookie; the person pastes the emailed link
  back into the app; `POST /magic-link/confirm {challenge_id, token,
  confirm_different_device:true}` -> `200` + `__Host-amos_session` cookie, which
  is persisted in a bounded Keychain slot named by the exact origin binding and
  restored only after a live `GET /briefings/session` validation. Sign-out clears
  local access first, then best-effort `POST /signout`.
- **Submit** (`BriefingsApi.submit`): `POST /briefings/submit` with the session
  cookie + `X-CSRF-Token` + Origin and the exact bounded intake body (script
  rewrite + chained audio intent) using the reviewed catalog figures.
- **Read** (`publishedScript` / `publishedAudioMeta`): `GET /briefings/published`
  and `GET /briefings/audio/published` (headers read, body cancelled). The audio
  route is **GET-only** — a `HEAD` request is not routed (live-verified `404`), so
  the meta read uses GET headers, not HEAD. A `404` is the server's uniform
  *unpublished* truth (shown as "Preparing…"), never a fabricated briefing.
- **Listen** (`publishedAudio`): `GET /briefings/audio/published` streams the
  PRIVATE mp3 with the session credential, verifies the bytes against the served
  `X-Artifact-SHA256`, caches them in an app-private file named by the hash, and
  plays them through the existing `ProsodyPlayback` handler via a `file://`
  segment. Lock-screen/now-playing, queue navigation, interruption resume and
  local progress persistence are owned by the handler + `LocalProgressRecorder`.

The live operations surface exposes **no list or progress route**, so the app
keeps a local per-workspace/person journal (`BriefingsJournal`) of the resource
ids it submitted and re-reads each published state from the server. Listening
position is local truth. Cached audio is deleted on sign-out.

## Why a cookie session (and what is preserved)

The native `/briefings/*` routes are `RequireSession` (AMOS native
`__Host-amos_session` cookie + CSRF + Origin), **not** Bearer. The #88/#89 PKCE
`NativeSession` issues an opaque Bearer token for `/prosody/v1/*`, which the live
issuer answers with `404` (the B/C feed pipeline is not the operations surface).
A Bearer token cannot authenticate to the cookie-protected operations, so the
full-service build signs in with the native magic-link cookie flow — the only
supported path that yields operations access.

Preserved intact:
- `NativeSession` (PKCE) and its dedicated unit/recovery tests.
- `ProsodyApp` (the #88/#89 `ProsodyApi` + `FeedScreen` composition) and its
  `bootstrap_journey_test.dart` qualification (12 cases green).
- The debug preview path (`preview_main.dart`, `PreviewApi`, sample feeds).

`ServiceConfiguration` keeps `createSession()` (PKCE) and adds
`createBriefingsSession()` (cookie). `main()` runs `BriefingsApp`; `ProsodyApp`
remains the qualified `/prosody/v1` composition.

## Playback changes

`ProsodyPlayback.select` plays a `file://` segment via `setFilePath` (a private
artifact already fetched with the session credential); `https` segments still
load by URL. Interruption handling now resumes playback when an interruption that
paused active playback ends (`handleInterruption`, visible for testing); a manual
pause stays paused. Existing visual/queue/decoder tests remain green.

## Verification

- `dart analyze`: zero issues.
- `flutter test`: **502 passed / 0 failed**, including the preserved 12-case
  bootstrap journey and new hermetic coverage: models, cookie session
  (request/confirm/restore/sign-out/denial), operations API (exact body/headers,
  404 unpublished truth, SHA-256 verification + mismatch refusal, HEAD meta),
  journal persistence/scoping/corruption refusal + published-update progress
  preservation, local progress, local-media playback + interruption resume
  (incl. manual-pause-during-interruption), home widget (empty/ready/compose/
  refresh-after-listen no-clobber), and the `BriefingsApp` magic-link journey
  (accepted/denied/config gating).
- Live integration (`integration/briefingslive/qualify.py`, real provider,
  merged-main server): magic-link request `202`; credential session `200`;
  `GET /briefings/session` `200`; submit `202`; real OpenRouter script published
  (version 5, 28 micro-USD actual); private mp3 `200` (150927 bytes) with
  SHA-256 match and `ffprobe` playable (mp3, 9.43s). Tiny spend, <= $50/month.

## Exact on-device acceptance steps (NOT claimed here)

1. Install the full-service TestFlight build (service=full binding).
2. Sign in: enter the account email -> "Email me a link" -> copy the emailed
   `https://api.prosody.chat/magic-link?…` link -> paste -> Continue. Verify the
   session restores across relaunch and sign-out clears it.
3. Submit a briefing (title + text + optional instructions, audio on). Observe
   "Preparing…" then "Ready to listen" once the sole worker publishes.
4. Tap to listen: the private mp3 plays; play to completion; scrub; skip.
5. Lock-screen now-playing metadata + controls; interrupt with a call/Siri and
   confirm resume; background/foreground and confirm progress persists.
6. Confirm private media: audio is fetched only with the signed-in session and is
   gone after sign-out; a signed-out/foreign session cannot read it.

Each device step keeps its own acceptance gate; this runbook records the path,
not a claimed result.

## Full-service TestFlight beta delivery (2026-12-18)

Uploaded from merged main `8e30f3369079c6ad517c61a28da0088a7cf5d5c6` (PR #93)
via the established mechanism (`scripts/testflight-preview.py`,
`PREVIEW_SERVICE=full`, `prosody-asc` environment, self-hosted macOS runner,
keychain custody, exact canonical build-lease). Run 50223875664.

Receipt (private runner cache `prosody-testflight-t9xo8fgt`):
- version **1.1.0**, build **46**; service **full**.
- dart-defines (complete reviewed triple):
  `PROSODY_ORIGIN=https://api.prosody.chat`,
  `PROSODY_ISSUER_ORIGIN=https://api.prosody.chat`,
  `PROSODY_RESOURCE_AUDIENCE=https://api.prosody.chat/`.
- signing probe **PASSED**; archive identity `run.sire.prosody` (device ARM64
  profile); export **SUCCEEDED**; IPA SHA-256
  `40ff3e4208001a658be1e5126c5ea8d3d6945600b80c131f4f91feb28952d6d3`.
- Apple upload tool: **VERIFY SUCCEEDED**, no errors, 1 informational warning
  (iOS 26.0 SDK; iOS 27 SDK required from April 2027 — not blocking).
- upload state **ACCEPTED** (transport accepted; processing verified separately).

Apple processing verification (`asc-build-status` workflow, run 50225930155,
exact read of 1.1.0 / build 46): **processing state VALID; expired NO**.

Tester assignment / export compliance / TestFlight visibility and on-device
installation remain separate gates; no device acceptance is claimed. The
build-lease was claimed for the heavy phase and released on completion.
