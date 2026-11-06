---
id: 127
title: "Local test storage server that simulates a slow cloud backend, with configurable slowness, for race tests in the VM"
status: backlog
priority: high
type: tooling
created: 2026-11-06
updated: 2026-11-06
tags: [testing, vm, storage, latency, tooling]
blocks: [124]
---

Terms as in design.md §0.

## Goal

A storage server on the VM guest that a kopia repo can live on, whose
slowness is configurable (per-request latency, bandwidth, both
directions), and changeable while a test runs. It makes commits take
as long as they do against the production cloud backend, so races
between commits show up in live runs instead of hiding inside a
sub-second upload.

Blocks [[124-subpath-slice-concurrent-commit-lost-update]]'s live test
(124 action A). Also used by [[126-rebase-before-commit-simplify-rebase]].

## Context

- `make vm-fixture` builds the fixture repo on filesystem storage
  (`/tmp/kopiabrowser-testrepo`). Uploads there take milliseconds, so the
  "read latest → save" window that 124 is about is almost never open
  long enough to hit.
- Production is S3-compatible cloud storage (B2, Storj via `cdnread`),
  where one commit can take minutes.
- design.md §8 limits the first version to `cdnread` and plain S3 with
  static keys (`RepositoryPolicy`), so the test server has to look like
  one of those to the Provider. Plain S3 is the straightforward fit.
- Provider.appex has `network.client`, so connecting to a server on
  `127.0.0.1` on the guest is allowed. kopia's S3 backend can turn off TLS
  (`--disable-tls`); check that `RepositoryPolicy` and the Keychain
  connection record accept that.
- The guest has no Xcode and doesn't build anything (123). A pure-Go
  server cross-compiles on the host (`GOOS=darwin GOARCH=arm64`) and
  deploys with the rest of `make vm-deploy`.

## Task

1. **Choose the server**, then confirm it with the user:
   - **(recommended)** A small Go program, `tools/slowstore` (or
     `gokopiafp/cmd/slowstore`), serving S3 from a directory through an
     in-process S3 implementation (e.g. `gofakes3` with a file-backed
     backend), wrapped in a delay/throttle middleware. One binary, no
     daemons to install, slowness controlled in code.
   - MinIO behind a latency proxy (toxiproxy). That's more realistic S3,
     but two extra binaries on the guest and two control surfaces.
   - kopia's own client-side throttle (`kopia repository throttle set`).
     That limits bandwidth only, not per-request latency, and it's a
     setting of each client, not of the storage. Not enough on its own.
2. **Knobs:** per-request latency (fixed + jitter), upload and download
   bytes/s, optional per-operation overrides (PUT / GET / LIST), and a
   way to make one request hang until released. A small HTTP control
   endpoint (`/_ctl`) changes them at runtime. Log every request with
   timing, so a test can show when each commit's writes landed.
   - Optional: delay keyed by object prefix (`p…` pack blobs vs `m…`
     manifest blobs), so a test can hold back one client's manifest
     write in particular.
3. **Tooling:**
   - `make vm-slowstore ARGS=…` starts or reconfigures the server on the
     guest.
   - `make vm-fixture` gets an option that creates the fixture repo on it
     instead of the filesystem, and adds the S3 connection the guest app
     uses.
   - Never point it at, or copy credentials from, the production repo.
4. **Check it:** a commit of a 50 MB file at a setting that targets
   ~2 minutes takes about that long. The server's request log shows the
   writes spread across that time. A change through `/_ctl` takes effect
   without a restart.
5. Runbook §10: how to start it, the knobs, and the fixture option.

## Acceptance criteria

- The server builds on the host and runs on the guest. `make vm-fixture`
  can create a repo on it, and the guest's Provider mounts that repo
  through the normal S3 path.
- Latency and bandwidth settings measurably change commit duration, and
  can be changed during a run.
- Runbook §10 updated.
