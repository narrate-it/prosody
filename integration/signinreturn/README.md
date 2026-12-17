# Native sign-in browser return: local qualification harness

`signinreturn` is disposable operator qualification tooling for the native
sign-in browser return fix. It is not a runtime host, installer, or deployment.
It provisions a fresh `company18 + combined19` installation on an
operator-provided disposable TLS PostgreSQL cluster, starts the Prosody
account-host composition (private-use issuer return, native passwordless
methods, account-home return fallback) on a local HTTPS listener, creates one
verified synthetic account through captured local mail, and prints the origin
plus credentials so the full journey can be exercised with an external
cookie-jar client (curl).

It never touches a non-fixture database: the target database name must begin
with `amos_identity_test_`. Database role passwords are read from a private
roles file and never printed; the harness does print the synthetic fixture
account email/password (a constant, public-safe qualification credential) so an
external client can sign in. It performs no deployment, signing, or paid-provider
action. The host serves until interrupted (Ctrl-C); the provisioning timeout
does not bound the qualification session.

## Prerequisites

- A disposable TLS PostgreSQL 16 cluster (for example the AMOS
  `scripts/test-tls-postgres.sh` fixture). The server certificate must include a
  DNS name that resolves on the operator host (the AMOS storage runtime rejects
  IP literals as `Host`); `localhost` with a `DNS:localhost` SAN works.
- Pre-created restricted roles `signin_owner`, `signin_runtime`,
  `signin_founder`, `signin_labels` (each `LOGIN NOINHERIT NOSUPERUSER
  NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS`), and an empty database
  named `amos_identity_test_…` owned by `signin_owner`. The runtime role needs
  `search_path = pg_catalog,public`.
- A private roles JSON mapping those role names to their passwords.

## Run

```sh
go build -o signinreturn .
./signinreturn -host localhost -port 55432 -ca "$FIXTURE_CA" \
  -roles "$PRIVATE/roles.json" -dir "$PRIVATE/qual" \
  -database amos_identity_test_signinreturn
```

The harness writes the host certificate to `$PRIVATE/qual/host.crt` and prints
`ORIGIN`, `EMAIL`, `PASSWORD`. Exercise the journey with curl trusting that
certificate:

1. `GET /oauth/authorize?response_type=code&client_id=prosody-ios&redirect_uri=run.prosody.prosody%3A%2Foauth%2Fcallback&scope=personal&state=…&code_challenge_method=S256&code_challenge=…`
   → `303 /oauth/consent`, sets `__Host-amos-issuer-flow`.
2. `GET /oauth/consent` (no session) → `401` sign-in link.
3. `GET /signin` (flow cookie) → form; passwordless links present.
4. `POST /auth` (email/password/next) → `303 /oauth/consent` (issuer continuation).
5. `GET /oauth/consent` (session) → `200` consent form; CSP
   `form-action 'self' run.prosody.prosody:`.
6. `POST /oauth/consent` (approve) → `303 run.prosody.prosody:/oauth/callback?code=…&iss=…&state=…`.
7. `POST /oauth/token` (PKCE) → `200` Bearer token; code reuse → `400 invalid_grant`.

Passwordless: `POST /magic-link` → captured mail link → `GET /magic-link?…`
preview → `POST /magic-link/confirm` (JSON) returns `next=/oauth/consent` →
consent → app callback. Without a pending flow, sign-in returns `303 /` and the
account home serves `200` (no `/todos` dead-end).

## Existing installation (operator runbook)

The installer provisions a *fresh* installation (`InstallFresh` then
`EnableNativeMethods`); it regenerates scope/keys and refuses an already-installed
database. An existing installation (for example the live account host) reaches
`combined19` by running `identitybootstrap.EnableNativeMethods` once as a separate
operator action under the installation's original custody (its persisted scope,
recovery key set, and organization capacity binding), before deploying a host
composition that selects `NativeMethods`. Host readiness fails closed if the
`combined19` schema is absent, so deploying the composition early is refused
rather than silently degraded. This runbook step is deployment authority and is
not performed by this source change or the harness.

## Obtained result (2026-12-17)

Against the pinned AMOS (`595d8360`) and against the lane AMOS with the sign-in
resume hook, on real PostgreSQL 16.16 verified TLS and native HTTPS:

- Credential journey steps 1–6 passed; final `303` to
  `run.prosody.prosody:/oauth/callback` with a code, matching state, no error.
- PKCE token exchange `200` (Bearer, 900s); code reuse `400 invalid_grant`.
- Magic-link journey returned `next=/oauth/consent` and completed to the app
  callback with a code.
- No-flow fallback returned `303 /`; `GET /` served `200`; `GET /todos` served
  `404 route.not_found` (the prior dead-end).
- With the lane AMOS hook, `GET /signin` with a valid flow cookie auto-filled
  `next=/oauth/consent` and the resume message.

This is local protocol evidence on a disposable fixture. It is not iOS
ASWebAuthenticationSession device acceptance, deployment, real mail delivery, or
operating readiness. See the qualification receipt for exact commands.
