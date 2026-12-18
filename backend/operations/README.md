# Prosody application operations composition (SERVICE-PLAN steps 2/5/6)

Application-owned composition of the submit -> generate -> listen pipeline
against the landed AMOS public B/C surface at **exact revision
`9975526e17cfe5ca53c18aa3710e9207f6357638`** (main, 2026-12-17, #563 merged):

- `app/queueconsumption` (#571): seven-table continuation declaration +
  same-transaction witness consumption (provisional completion facts only).
- `app/workresolve` (#575 + #563): claim-bound stage continuation, the
  fail-closed provisional `AdmitNextStageTxV1` seam, and the NEW settled origin
  `ContinueSettledStageTxV1` carrying a genuine native next-stage admission.
- `app/paiddispatch` (#574): Execute-only external-effect dispatch admission,
  settlement-only reconciliation under the ORIGINAL journaled identity, one-use
  succeeded/UNKNOWN/no-effect settlements.
- `app/publicationtx` (#576): completion FIRST, then fenced publication UPDATE,
  in ONE borrowed transaction; `StageReadyReceiptV1`.
- `backend/provider` (#86, prosody main): the application-owned BYOK OpenRouter
  transport (rewrite + speech), budget ledger and durable artifact store this
  composition wraps.

No AMOS internal import, no private authority table, no second scheduler, no
alternate settlement path. The pinned `backend/authhost` adapter's AMOS pin is
NOT migrated by this module; this module composes against 9975526e explicitly
through its own workspace (below).

## What #563 changed here (fail-visible, not coasted)

AMOS #563 landed the native queue-COMMIT marker/finality/recovery owner, the
sole-Worker continuation settlement, and next-stage journal admission. At this
pin `AdmitNextStageTxV1` ADMITS for a genuine settled handle from
`ContinueSettledStageTxV1` (verified higher-fence observation of an
already-settled continuation). **But the settled admission handle is minted
only inside AMOS**: the public settled constructor's signature carries the
repo-internal `internal/applicationwork.RecordNextStageAdmissionV1` type, which
external modules cannot construct (see the AMOS qualification record
`docs/evidence/native-continuation-admission-local-20261217.md`, "Remaining
work"). The provisional `ContinueStageTxV1` origin still fail-closes
`ErrNextStageUnsupported` BY DESIGN.

Therefore the checkpoint-family `prosody.briefing.plan` lane still refuses with
`ErrStageAdvanceBlocked` (wraps `workresolve.ErrNextStageUnsupported`), rolls
back the WHOLE borrowed transaction (continuation AND checkpoint), and reports
a safe retry. It never fakes stage progress and never substitutes a generic
settlement for the native admission. A supported checkpoint-family advance
requires a public settled-admission handoff and a reviewed revisit.

## The submit -> generate -> listen journey (paid single-stage lanes)

The joint journey does NOT need the checkpoint-family next-stage admission. It
is composed from two paid single-stage lanes, each using the exact reviewed
`paiddispatch` + `publicationtx` pattern (one original dispatch identity, one
settlement atomic with publication):

**`prosody.briefing.script`** (external effect, paid rewrite): `SubmitScript`
creates an unpublished resource row and enqueues one job whose payload carries
the exact canonical request bytes (base64: the queue's jsonb re-formats raw
JSON, so only a string encoding keeps the admission digest byte-stable). The
sole-worker `RunOne`:

1. locks the lease and samples the DB clock in a borrowed transaction;
2. admits ONE original dispatch (`AdmitDispatchTxV1`, Execute-only,
   external-effect-only, before the persisted dispatch deadline);
3. durably journals the disclosed `AttemptIdentityV1` + request bytes on its
   own committed connection BEFORE transport;
4. dispatches through the budgeted provider transport (no unbudgeted path);
5. on usable output: fsynced artifact `Put`, journal artifact binding, app
   resource content write, then `CompleteHeldWithPublicationTxV1` (the mandatory
   held completion is the same guarded success write; the admission handle is
   left unconsumed so exactly ONE settlement occurs, atomic with publication);
   after the caller's own COMMIT the `StageReadyReceiptV1` is journaled as the
   application's committed receipt (caller-known COMMIT, NOT native F);
6. on may-have-acted: one-use `SettleUnknownTxV1` commits UNKNOWN;
7. on not-dispatched (budget/key/local refusal): rollback loses the admission
   (disclosed contract) and the legacy generic safe retry requeues;
8. on complete-but-unusable output: KNOWN failure, legacy generic terminal
   settlement, journal evidence kept.

**`prosody.briefing.audio`** (external effect, paid speech/mp3): the SAME
composition around `provider.Synthesize`. `SubmitAudio` binds the exact
verified PUBLISHED script bytes (refuses before script publication, after audio
publication, or on a tombstoned/foreign row) and fences at the observed row
version; its publication declares the app-owned `audio_published_at` column and
requires the script publication first. Speech reports no token usage, so the
full conservative reservation is always charged. A script intake may declare an
`AudioIntent`; the sole worker then submits the audio job as a FRESH application
intake ONLY AFTER the script publication's known COMMIT (application-owned
chaining of two single-stage paid jobs — NOT a checkpoint-family stage advance
and NOT a native next-stage admission). A chaining failure never unpublishes the
script; the manual audio intake remains available.

A Reconcile claim on either lane rebinds the ORIGINAL journaled attempt
(`AdmitReconciliationTxV1` recomputes the canonical digest from the journaled
bytes; a mismatch refuses). A durable journaled artifact publishes under the
original identity with NO second paid call (crash recovery). Otherwise a free
probe observes; only an explicit application no-effect attestation requeues
(`SettleNoEffectTxV1`); absence of evidence is NOT no-effect proof, and the
default probe never attests. Without attestation the job stays UNKNOWN under
the same identity until the reconciliation budget routes to manual review. A
fresh Execute after a committed no-effect admits a NEW original identity; a
prior may-have-acted attempt is never re-dispatched blindly.

**Read path**: `ReadPublished` / `ReadPublishedAudio` serve verified durable
script/mp3 bytes only for rows whose declared publication column is non-NULL,
tombstone-free, finite whole-microsecond UTC, workspace-scoped; missing/foreign/
tombstoned/unpublished/corrupt cases refuse uniformly with `ErrUnpublished`.
These are application-owned reads against the same publication-column contract;
the native feed/media closure (`internal/consumptionresources`, #572) is
internal and NOT composed here. On-device playback acceptance is a separate
gate.

## Ownership boundaries

- Tables `app_briefing_resources` (incl. `audio_sha256`/`audio_published_at`),
  `app_paid_attempts`, `app_stage_checkpoints` are application-owned
  (`ApplySchema`); no AMOS table, grant, role or authority is installed. The jobs
  fragment stays operator/AMOS-owned. `SchemaSQL()` exposes the DDL for operator
  tooling; the host runtime never installs or repairs schema.
- `RunOne` claims at most one job per call through the public repository; the
  caller drives repetition. `jobs.Worker.RunOne` is deliberately not used for
  settled paths: its unconditional post-consumer `Resolve` conflicts with
  caller-committed held settlements (AMOS's own durable tests drive borrowed
  transactions directly). Generic repository resolutions appear only on
  rollback paths and are the legacy settlement, not a record-family Resolve.
- Every persistence fact is provisional until the caller's own known COMMIT;
  nothing here is native finality (F), COMMIT proof or a durable AMOS receipt.
- The provider key is supplied per call by the custody owner (`KeySource`); it
  is never logged, embedded in errors or persisted.

## Reproducing verification

The module pins `github.com/ajent-social/amos v0.0.0-20261218002331-9975526e17cf`,
resolved through a local workspace (the revision is fetched, not published).
From a fresh clone:

1. Fetch the exact source into `.local/amos-9975526e`
   (`git -C <AMOS clone> archive 9975526e17cfe5ca53c18aa3710e9207f6357638`,
   extract into that directory).
2. Create `.local/operations.work`:

   ```
   go 1.27.0

   use (
   	../backend/operations
   	../backend/provider
   	./amos-9975526e
   )
   ```

3. In `backend/operations` with ABSOLUTE `GOWORK`,
   `GOPRIVATE='github.com/ajent-social/*' GOTOOLCHAIN=local`:
   `go test ./...` (hermetic), `go vet ./...`.
   `go list -m -f '{{.Dir}}' github.com/ajent-social/amos` must show the local
   `.local/amos-9975526e` dir.
4. Real-DB suite: set `PROSODY_OPERATIONS_TEST_DATABASE_URL` to a disposable
   PostgreSQL server whose role may CREATE/DROP DATABASE; each test creates and
   drops its own database, applies the pinned checkout's jobs fragment plus
   `ApplySchema`. Without the env the real-DB tests skip loudly. The transport
   is a stub in tests: no live paid call is made or qualified here (live
   qualification remains the provider module's operator gate).

Executed verification is recorded in the pull request. It is local
composition evidence, not native runtime acceptance, not deployment, and not
on-device playback acceptance.
