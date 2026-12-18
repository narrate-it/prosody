# Mobile live-operations integration pass

`qualify.py` exercises the EXACT routes and request shapes the iOS app's
`BriefingsSession` / `BriefingsApi` use against the live issuer
`https://api.prosody.chat`:

1. `POST /magic-link` (Origin) -> `202` + `__Host-amos_magic_*` flow cookie: the
   app's sign-in REQUEST admission path.
2. `POST /auth` (verified qualification account, credential in operator custody)
   -> `200 {"authenticated":true}` + `__Host-amos_session` cookie. This establishes
   the same native session cookie the app's jar holds after a magic-link confirm;
   the operations routes are identical regardless of how the session was minted.
3. `GET /briefings/session` (cookie) -> `{csrf, workspace_id, person_id}`.
4. `POST /briefings/submit` (cookie + `X-CSRF-Token` + Origin) with the app's exact
   catalog body (`mobile/lib/data/briefings_models.dart`): script rewrite +
   chained audio intent -> `202 {resource_id, job_id}`.
5. `GET /briefings/published?resource=…` -> published script read (sole-worker
   real OpenRouter rewrite -> settlement -> publication).
6. `GET /briefings/audio/published?resource=…` -> private mp3, verified
   byte-for-byte against `X-Artifact-SHA256` and probed playable with `ffprobe`.
   The route is **GET-only**: a `HEAD` request is not routed (live-verified `404`),
   so the app's refresh reads the GET artifact headers and cancels the body
   (`publishedAudioMeta`) rather than using HEAD.

Full magic-link email DELIVERY + confirm against the live issuer was qualified
separately (qual-20261217: captured SES-signed `.eml` + `magic-confirm`
`authenticated:true`; see `docs/implementation/OPERATIONS-QUALIFICATION.md`).
This pass re-verifies the request admission and the complete
submit -> read -> stream journey the signed-in app performs.

## Obtained result (2026-12-18, real provider, merged main 60b1f00)

See `result.json` (public-safe; no credentials). Summary:

- magic-link request `202`, flow cookie set.
- credential sign-in `200 authenticated:true`.
- session `200`, workspace `01a28632-1312-7546-b289-c73a51fd5837`.
- submit `202`, resource `01a2873e-fd30-7f3a-9bd5-2e7771c2f602`.
- script published version 5, real `openai/gpt-4o-mini` rewrite, cost 28 micro-USD
  (basis `actual`), generation `gen-1797565382-HQX8du9UsGzmxfL7STbU`.
- audio chains AFTER the script publication's known COMMIT; `GET 200`: 150927
  bytes, `audio/mpeg`, SHA-256 `b33b32f7…40f99` matched the served
  `X-Artifact-SHA256` exactly. `HEAD` probe `404` (GET-only route, not served).
  GET-meta path (status + artifact headers) re-qualified `200` against the
  published artifact with no new spend (`curl -o /dev/null`). Body cancellation is
  an app-source property (`publishedAudioMeta` cancels the stream).
- `ffprobe`: `mp3`, duration `9.430188`s, bit_rate `128037` — playable.

Provider spend is tiny (one small rewrite + one short speech), within the
<= $50/month budget. The audio ledger is a per-process conservative reservation
cap ($1 / 500000 tokens); after several qualification submissions the audio lane
refused further dispatch (`provider attempt failed: not_dispatched`) — the budget
guard working as designed. The committed PASS is the first admitted journey. The session cookie jar (`jar.txt`), the mp3 and raw audio
headers are private/bulky and are git-ignored; only `result.json` is committed.

This is server-side integration evidence. It is NOT iOS device acceptance; the
on-device steps remain a separate gate (see the PR / OPERATIONS-QUALIFICATION.md).

## Run

```sh
python3 integration/briefingslive/qualify.py
```

Requires `curl` and `ffprobe`, and read access to the operator qualification
account custody (`prosody-deploy/.private/qual-20261217/account.json`). The
password is never echoed or committed.
