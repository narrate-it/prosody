# Mobile wired to the live briefing operations (sign in, receive, read and listen)

Build 46 used pasted links. Its qualification below applies only to that build.
Build 48 added verified enrollment. Deploy the inbox endpoint before distributing the receiver-only client.

## Release prerequisites

- Pin the reviewed issuer revision with code confirmation and exact GET support for
  `/.well-known/apple-app-site-association` before releasing the client.
- Configure `PROSODY_IOS_APP_PREFIX` on the host from the signed application
  identifier prefix. Verify the public association response matches the app,
  allows only `/magic-link` for links and includes web credentials.
- Use a distribution profile with Associated Domains on the approved macOS
  runner. Test with an existing passkey. Enrollment remains account-managed.
- The issuer limits codes to five attempts and ten minutes. A restart loses
  pending codes. The original email link remains valid until used or expired.

## What the app now does (full-service build)

The production entry point `BriefingsApp` (`mobile/lib/main.dart`) composes the
LIVE session-protected briefing operations against `https://api.prosody.chat`:

- **Sign-in** (`BriefingsSession`, `mobile/lib/data/briefings_session.dart`):
  `POST /magic-link` establishes a challenge and a device cookie. AutoFill
  or manual entry of six digits submits the code to `/magic-link/confirm`.
  A tapped associated link requires the matching pending Keychain record.
  Existing passkeys use the issuer's login begin and finish endpoints.
  Both methods return a session cookie, which
  is persisted in a bounded Keychain slot named by the exact origin binding and
  restored only after a live `GET /briefings/session` validation. Sign-out clears
  local access first, then best-effort `POST /signout`.
- **Debug submission only** (debug mode with `--dart-define=PROSODY_DEV_COMPOSE=true`) (`BriefingsApi.submit`): `POST /briefings/submit` with the session
  cookie + `X-CSRF-Token` + Origin and the exact bounded intake body (script
  rewrite + chained audio intent) using the reviewed catalog figures.
- **Read** (`publishedScript` / `publishedAudioMeta`): `GET /briefings/published`
  and `GET /briefings/audio/published` (headers read, body cancelled). The audio
  route is **GET-only** — a `HEAD` request is not routed (live-verified `404`), so
  the meta read uses GET headers, not HEAD. A `404` is the server's uniform
  *unpublished* response. The inbox requests only published metadata.
- **Listen** (`publishedAudio`): `GET /briefings/audio/published` streams the
  PRIVATE mp3 with the session credential, verifies the bytes against the served
  `X-Artifact-SHA256`, caches them in an app-private file named by the hash, and
  plays them through the existing `ProsodyPlayback` handler via a `file://`
  segment. Lock-screen/now-playing, queue navigation, interruption resume and
  local progress persistence are owned by the handler + `LocalProgressRecorder`.

The app reads `GET /briefings/inbox` on sign-in and refresh. The host resolves
the session's personal workspace and returns up to 500 published, non-deleted
briefings, newest first. The phone checks the workspace and person before
replacing the snapshot. Playback progress stays local to each recording.
Sign-out clears cached audio. Agent authorization and submission over MCP
remain separate work.

## Why a cookie session (and what is preserved)

The native `/briefings/*` routes are `RequireSession` (AMOS native
`__Host-amos_session` cookie + CSRF + Origin), **not** Bearer. The #88/#89 PKCE
`NativeSession` issues an opaque Bearer token for `/prosody/v1/*`, which the live
issuer answers with `404` (the B/C feed pipeline is not the operations surface).
A Bearer token cannot authenticate to the cookie-protected operations, so the
full-service build uses the native issuer cookie session.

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
2. Request an email code and use AutoFill. Verify the inbox opens without a
   browser or extra tap. Check manual entry, incorrect code, resend, restoration
   after relaunch and sign-out. Repeat with a tapped email link after closing the
   app and with an existing passkey. Check cancellation leaves email available.
3. Confirm the production inbox has no compose button. Publish from an authorized
   test client in the same workspace. Refresh on the phone and verify the title,
   readable script and audio when ready.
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
