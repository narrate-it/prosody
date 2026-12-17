# Current-preview TestFlight delivery

The owner authorizes a TestFlight preview of current functionality without waiting
for full RFC/backend completion. This does not enable unfinished production auth,
backend endpoints or paid generation. The stable app identity remains
`run.sire.prosody`. Existing distribution setup is owner-managed.

## Service binding (preview default; explicit full selection)

The manual workflow takes a `service` choice, default `preview`. Preview passes
no dart-defines, so released previews keep sign-in visibly disabled exactly as
before. The explicit `full` selection appends one reviewed complete triple to
the Flutter release build:

- `PROSODY_ORIGIN=https://api.prosody.chat`
- `PROSODY_ISSUER_ORIGIN=https://api.prosody.chat`
- `PROSODY_RESOURCE_AUDIENCE=https://api.prosody.chat/`

These are the LIVE deployed issuer's composed constants
(`backend/authhost/host.go`: Origin/Audience, registered native client
`prosody-ios`, private-use return `run.prosody.prosody:/oauth/callback`). The
triple is a single reviewed constant in `scripts/testflight-preview.py`; it is
supplied complete or not at all, and mobile's `ServiceConfiguration.parse`
still refuses any partial or malformed binding without preview fallback. The
receipt records the selected service and exact defines; archive resume refuses
a service mismatch against the original receipt (absent field means preview).
The signing probe carries no service binding.

`full` enables native account sign-in against the deployed issuer only. The
B/C briefing pipeline is NOT landed (AMOS PR #514); the issuer serves account
routes and answers `/prosody/v1/*` with 404 (`route.not_found`, observed live
2026-12-17). The feed screen treats a 404 directory as that truth: it shows
"Briefings haven’t launched yet." with a signed-in account explanation, never
sample feeds or fabricated briefings. Any newer directory outcome replaces
that claim: success shows real content (and clears stale errors), while other
failures keep the ordinary retryable error.
Real-iPhone browser-return, expiry and revocation acceptance remains a separate
owner gate; a full-binding upload does not qualify the full-service beta
(SERVICE-PLAN steps 5–7).

## Invocation and scope

After exact-source review and guarded main merge, dispatch the manual
`TestFlight preview upload` workflow on trusted main. It uses only the existing
approved self-hosted macOS runner and `prosody-asc` environment. Upload defaults
to false; set `upload=true` only for an owner-authorized delivery. Never dispatch
an active-review branch or bypass an environment, capacity or signing refusal.

The job reads the existing app, complete bounded build inventory and iOS store
versions with exact GET-scoped tokens. It chooses a higher numeric build and, if
needed, the next patch marketing version. Unsupported history, pagination or
rollover refuses rather than guessing. This is observation, not a server-side
build-number reservation; a concurrent release can still invalidate selection.

The runner must already contain the owner's `prosody-ci` identity and one current
matching App Store profile. An owner-supplied PROSODY_KEYCHAIN_PASSWORD environment secret authorizes one
initial native unlock if status is locked. It is never passed in command
arguments or inherited by child tools. The script does not prompt for passwords,
change the default/search list, broaden key access or retry a failed unlock.
An owner may need to answer a new-identity signing prompt locally; a failure stops
that phase. Preserve existing identities and private recovery material.

Fresh sampled capacity and an exact canonical build lease precede the heavy
phase. Installed Flutter and iOS26 SDK are used; no hosted Mac fallback or tool
installation occurs. The script builds unsigned Flutter output, creates a manually
signed archive, checks metadata and signature, exports an IPA and optionally
validates/uploads once through the installed Apple upload tool. Tracked source
mutation stops upload. No permanent source version rewrite is required.

## Evidence and recovery

Private logs, archive/export and receipt stay in a unique permission-restricted
`prosody-testflight-*` runner cache directory. They are not uploaded as public
workflow artifacts. Individual phase logs are capped at16MiB; IPA hashing is
streamed through a bounded non-symlink regular descriptor. Child phases have finite
watchdogs. Their owned process groups are stopped even after leader failure;
unconfirmed cleanup records the group and retains its lease for reconciliation.
Receipt-write failures cannot silently skip exact-token release after cleanup.

The upload state is atomically written/fsynced as UNKNOWN before entering the
external call. Failed final updates do not truncate the prior receipt. Timeout,
cancellation, response loss or ambiguous outcome requires checking the SAME
version/build and Apple processing history before any new upload. No automatic
retry or alternate build number is authorized by an uncertain response.

A successful upload-tool response means accepted transport, not completed Apple
processing or availability in the TestFlight app. Verify processing, export
compliance and existing tester/group access separately. Do not invite testers or
send notifications without the applicable authority. Full backend/provider/device
qualification remains independent of this preview delivery.

## Source verification

Twenty named hermetic roots pass with zero failures/skips. They cover version
selection, exact JWT/transport, bounded inventory, workflow mutation controls,
profile/identity negatives, streamed artifact/FIFO/symlink refusal, actual bounded
synthetic child cleanup/log caps and atomic UNKNOWN ordering/failure controls.
The first14-root run had two macOS process-observation errors; those remain failed
historical evidence. Corrected17/18/19-root results are superseded by the final20.
Synthetic process and mocked Apple/Keychain controls do not establish native
archive, signing, upload, Apple processing or TestFlight acceptance. Independent
source review is clear; required hook and hosted review evidence are separate.

## Locked keychain refusal

After actual CodeSign failure with prosody-ci confirmed locked, release admission
checks native keychain lock metadata before ASC credential validation, heavy work and lease
acquisition, and again before archive/export signing. The original read-only guard is retained at archive/export boundaries. With the
subsequent explicit owner-provided protected credential, initial admission may
make one native unlock attempt if locked; later checks never unlock again.
Authentication failure or unconfirmed status stops; no automatic retry occurs. An unlocked observation can become stale and does not
prove private-key access permissions or actual signing acceptance.

## Protected runner unlock credential

Only the dedicated keychain password belongs in PROSODY_KEYCHAIN_PASSWORD in the
main-only prosody-asc environment. Do not put it at repository/organization scope,
in source, chat, logs, command arguments or public artifacts. One initial native
SecKeychainUnlock call uses a bounded UTF-8 password buffer and explicit password
length; temporary native buffer clearing is best effort and does not promise
Python process-memory zeroization. No unlock occurs if already unlocked, so a
successful metadata check cannot verify the supplied password. A later relock
stops the phase rather than retrying authentication or relaxing auto-lock policy.
