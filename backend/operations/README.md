# Prosody application operations composition (SERVICE-PLAN step 2)

Application-owned composition of the submit -> generate -> listen groundwork
against the landed AMOS public B/C surface at **exact revision
`9a44fad1d132e2527317946e4dfe4aa295e121d0`** (main, 2026-12-17):

- `app/queueconsumption` (#571): seven-table continuation declaration +
  same-transaction witness consumption (provisional completion facts only).
- `app/workresolve` (#575): claim-bound stage continuation and the fail-closed
  `AdmitNextStageTxV1` seam.
- `app/paiddispatch` (#574): Execute-only external-effect dispatch admission,
  settlement-only reconciliation under the ORIGINAL journaled identity, one-use
  succeeded/UNKNOWN/no-effect settlements.
- `app/publicationtx` (#576): completion FIRST, then fenced publication UPDATE,
  in ONE borrowed transaction; `StageReadyReceiptV1`.
- `backend/provider` (#86, prosody main): the application-owned BYOK OpenRouter
  transport, budget ledger and durable artifact store this composition wraps.

No AMOS internal import, no private authority table, no second scheduler, no
alternate settlement path. The pinned `backend/authhost` adapter's AMOS pin is
NOT migrated; this module composes against 9a44fad1 explicitly through its own
workspace (below).

## The one remaining dependency: AMOS #563 (fail-visible)

`workresolve.AdmitNextStageTxV1` ALWAYS refuses `ErrNextStageUnsupported` at the
pinned revision: the native queue-COMMIT marker/finality/recovery owner and
next-stage journal admission are the OPEN AMOS draft **#563**. This composition:

- composes the plan lane (`prosody.briefing.plan`) up to exactly that seam:
  guarded continuation write + one-use witness consumption + app-declared
  same-transaction checkpoint write, then the admission refusal;
- returns `ErrStageAdvanceBlocked` (wraps `workresolve.ErrNextStageUnsupported`,
  `errors.Is` matches both), rolls back the WHOLE borrowed transaction
  (continuation AND checkpoint), and reports a safe retry that adds nothing
  beyond the claim's own fence/attempt advance;
- never fakes stage progress, never substitutes a generic queue settlement for
  the missing native admission, and treats an unexpected admission SUCCESS as
  a fail-closed error requiring review (the composition must be revisited when
  #563 lands, not coasted).

### Precise #563 dependency map

| Blocked until #563 | Composed today (provisional until caller-known COMMIT) |
| --- | --- |
| Second-stage advancement (`plan` -> `narrate`) | Submit intake + frozen declarations (checkpoint selection, paid stage, publication) |
| Native queue-COMMIT marker / finality (F) proof | Guarded continuation + witness consumption facts |
| Record-family Worker Resolve / settlement | Paid dispatch admission around the budgeted BYOK transport |
| Durable native checkpoint/continuation receipts | App-owned durable settlement journal (identity BEFORE transport) |
| Narrate/audio stage, published media reads | One-use UNKNOWN settlement; same-identity Reconcile (no-effect / stay-UNKNOWN / artifact recovery) |
| Full submit -> generate -> listen journey | Completion + fenced publication transaction; committed receipt journal; published script read |

A full end-to-end submit-to-listen journey is NOT claimed and is not possible
until #563 lands.

## Lanes

**`prosody.briefing.script`** (external effect, paid): `SubmitScript` creates an
unpublished resource row and enqueues one job whose payload carries the exact
canonical request bytes (base64: the queue's jsonb re-formats raw JSON, so only
a string encoding keeps the admission digest byte-stable). The sole-worker
`RunOne`:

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

A Reconcile claim rebinds the ORIGINAL journaled attempt
(`AdmitReconciliationTxV1` recomputes the canonical digest from the journaled
bytes; a mismatch refuses). A durable journaled artifact publishes under the
original identity with NO second paid call (crash recovery). Otherwise a free
probe observes; only an explicit application no-effect attestation requeues
(`SettleNoEffectTxV1`); absence of evidence is NOT no-effect proof, and the
default probe never attests. Without attestation the job stays UNKNOWN under
the same identity until the reconciliation budget routes to manual review. A
fresh Execute after a committed no-effect admits a NEW original identity; a
prior may-have-acted attempt is never re-dispatched blindly.

**`prosody.briefing.plan`** (local checkpoint family): `SubmitPlan` enqueues the
stage-zero plan job; `RunOne` composes `ContinueStageTxV1` + `FactsV1` +
app-declared checkpoint write + `AdmitNextStageTxV1` and refuses at the seam as
above. The checkpoint selection is local-only (zero external effects) exactly
as the seven-table family requires; the paid stage is a separate registration.

**Read path**: `ReadPublished` serves verified durable script bytes only for
rows whose declared publication column is non-NULL, tombstone-free, finite
whole-microsecond UTC, workspace-scoped; missing/foreign/tombstoned/unpublished/
corrupt cases refuse uniformly with `ErrUnpublished`. This is the
application-owned read against the same publication-column contract; the
native feed/media closure (`internal/consumptionresources`, #572) is internal
and NOT composed here. Audio reads await the blocked narrate stage.

## Ownership boundaries

- Tables `app_briefing_resources`, `app_paid_attempts`, `app_stage_checkpoints`
  are application-owned (`ApplySchema`); no AMOS table, grant, role or authority
  is installed. The jobs fragment stays operator/AMOS-owned.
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

The module pins `github.com/ajent-social/amos v0.0.0-20261217194540-9a44fad1d132`,
resolved through a local workspace replace (the revision is fetched, not
published). From a fresh clone:

1. Fetch the exact source into `.local/amos-9a44fad1`
   (`gh api repos/ajent-social/AMOS/tarball/9a44fad1d132e2527317946e4dfe4aa295e121d0`,
   extract with `--strip-components=1`).
2. Create `.local/operations.work`:

   ```
   go 1.27.0

   use (
   	../backend/operations
   	./amos-9a44fad1
   )

   replace github.com/ajent-social/amos v0.0.0-20261217194540-9a44fad1d132 => ./amos-9a44fad1
   ```

3. In `backend/operations` with ABSOLUTE `GOWORK`,
   `GOPRIVATE='github.com/ajent-social/*' GOTOOLCHAIN=go1.27.0`:
   `go test ./...` (hermetic), `go vet ./...`, `golangci-lint run ./...`.
   `go list -m -f '{{.Dir}}' github.com/ajent-social/amos` must show the local
   `.local/amos-9a44fad1` dir.
4. Real-DB suite: set `PROSODY_OPERATIONS_TEST_DATABASE_URL` to a disposable
   PostgreSQL server whose role may CREATE/DROP DATABASE; each test creates and
   drops its own database, applies the pinned checkout's jobs fragment plus
   `ApplySchema`. Without the env the real-DB tests skip loudly. The transport
   is a stub in tests: no live paid call is made or qualified here (live
   qualification remains the provider module's operator gate).

Executed verification is recorded in the pull request. It is local
composition evidence, not native runtime acceptance, not deployment, and not
the joint submit-to-listen journey (step 6), which remains blocked at #563.
