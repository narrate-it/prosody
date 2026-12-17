# Linux custody base (selected)

Status: selected 2026-12-16 by AMOS ADR 108 (contract amendment v1.71).
Supersedes [NANOS.md](NANOS.md) for the issuer host; the Nanos packaging is
retained as history and for any future non-custody workload.

## Why

The AMOS recovery-key custody boundary requires a filesystem that reports and
enforces owner-only modes (0700 dirs / 0600 keys), nonzero link counts,
effective-user ownership and stamp-equality change detection. Nanos/TFS
reports `mode=0777`, `nlink=0`, `mtime=0` for volume files and enforces no Unix
permissions — the filesystem model, not a version artifact (2026-11-13 boot
diagnostic; re-confirmed 2026-12-16 with the public AMOS probe on a real
unikernel boot: `Compatible:false`, admission refuses). A unikernel custody
profile would have to remove the boundary's checks; AMOS rejected it. A
standard Linux base keeps the reviewed boundary intact.

## Evidence

- AMOS `docs/evidence/recovery-custody-base-20261216.md`: probe compatible on
  Linux (root + unprivileged race suites), incompatible on the real unikernel
  boot; the real host loaded its key store and admitted the native set on Linux
  with real custody against the real managed database.
- The host's fixed two-second aggregate runtime-binding/readiness budget is
  exhausted from a ~50 ms-RTT vantage point (measured ~1 s for three sequential
  verified-TLS pool opens). Deploy co-located with the database region.
- SES verified-event reconciliation reached VERIFIED ACCEPTED against real
  SNS/SES the same day (topic SignatureVersion=2; see sitrep 2026-12-16).

## How

Provision per [packaging/linux/README.md](../../packaging/linux/README.md):
qualify the base with `backend/baseprobe`, deliver owner-only custody, install
the systemd unit, verify readiness and the real SES journey. Linode staging
adaptation (Linux image + ext4 custody disk) is specified there; apply remains
an operator gate. No deployment or operational readiness is claimed by this
document.
