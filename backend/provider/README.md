# Application-owned BYOK OpenRouter provider module

SERVICE-PLAN step 5 groundwork: budgeted rewrite/synthesis, usable output and
artifact durability, owned by the Prosody application. This is an isolated Go
module (`github.com/narrate-it/prosody/backend/provider`) with no dependency on
AMOS, the pinned `integration/amos` adapter, or the preview `internal/`
packages. It adds no scheduler, no retry loop, no authority tables and no B/C
bridge; pipeline integration awaits the AMOS public handoff (PR #514).

## What it provides

- `Client` — one bounded HTTP request per call against the real
  `https://openrouter.ai/api/v1` origin. Redirects are refused so the customer
  credential cannot leave that origin. The key is supplied per call by the
  custody owner (environment reference `OPENROUTER_API_KEY`); the module never
  discovers, logs or embeds it in errors. Invalid credentials, invalid UTF-8,
  empty or oversized inputs are refused before transport.
- `Ledger` / `Admission` — explicit cumulative token and micro-USD cost caps.
  Every paid call reserves its worst-case cost before dispatch and is refused
  with `ErrBudgetExhausted` when the remaining budget (including outstanding
  reservations) cannot cover it. Prices are explicit caller-supplied integer
  micro-USD per million tokens from the current catalog; there is no guessed
  price and no default. Costs round up per component. Settlement is
  conservative: complete provider usage settles actual cost; missing usage,
  speech responses and may-have-acted failures charge the full reservation. A
  not-dispatched attempt refunds. Provider-reported overage is charged, never
  hidden, and refuses later admissions. `Records()` is the caller-owned journal
  for durable native reconciliation.
- `Provider` — the budgeted entry point binding one client to one ledger.
  There is no unbudgeted paid path. Charge basis (`actual`, `reserved`,
  `released`) and amounts are returned with every result.
- Request shaping — rewrite is one non-streaming chat completion (system
  policy + untrusted user source, hard `max_tokens` cap ≤ 8192); synthesis is
  one `/audio/speech` request with `response_format=mp3` and bounded text.
- Usable-output validation — rewrite requires exactly one choice, finish
  reason `stop`, non-empty bounded content and lossless Unicode: raw invalid
  UTF-8 and unpaired surrogate escapes are refused, never silently repaired.
  Speech requires non-empty `audio/*` bytes within the 64 MiB bound; codec and
  measured-duration validation remain separate publication stages. Rejected
  output keeps request/generation references and usage as observations.
- Attempt outcomes — `not_dispatched`, `response_received`, `may_have_acted`
  with the same obligations as the paid-attempt observation contract: a
  may-have-acted attempt must be reconciled before another paid attempt.
  `AttemptError` renders only the state label; causes keep identity for
  `errors.Is`/`errors.As` and must not be logged.
- `Store` — durable content-addressed artifact storage (see below).
- `GenerationCost` — free generation-metadata read for reconciling one paid
  attempt against the provider's own cost figure. Observation, not invoice.

## Artifact durability design

`Store` keeps payload and manifest under `root/<kind>/<digest[:2]>/<digest>`
with SHA-256 content addressing and kind isolation (a script digest can never
be served as audio). Each file is written to a temporary file in the
destination directory, fsynced, atomically renamed, and the directory is
fsynced: a crash leaves either the previous complete state or the new complete
file, never a truncated one. A crash between payload and manifest leaves an
orphaned payload that a repeated `Put` heals idempotently. The first accepted
manifest observation wins and is never silently re-attributed. `Get` verifies
digest and size before returning bytes; corrupted content is refused, and a
repeat `Put` refuses to bless corruption. The manifest binds the exact bytes
to model, generation/request references, token usage, charge and basis; it is
accounting evidence for native reconciliation, not settlement proof,
authority or a publication receipt. The store detects corruption but does not
replicate; off-host backup remains an operator obligation. Ledger state is
in-memory per job; durable accounting remains the host's AMOS-owned
obligation.

## Live qualification (operator-run, not a test)

`qualify/` is a guarded command making ONE bounded real call: a tiny fixed
probe, 32-token output cap, explicit prices, and a hard cost ceiling (default
$0.02, maximum accepted $0.05). It requires `OPENROUTER_API_KEY` in the
environment, never prints it, stores the accepted text as a verified durable
artifact, and reads the free generation-metadata endpoint for the provider's
own cost figure. Hermetic fixture tests never qualify the live provider; only
an executed `qualify` run with recorded evidence does.

## Verification

Recorded in the pull request: scoped hermetic package tests, vet, and one
bounded live qualification receipt. Fixtures are harness evidence only; this
module establishes no native authority, financial settlement, publication or
end-to-end submit-to-listen acceptance.
