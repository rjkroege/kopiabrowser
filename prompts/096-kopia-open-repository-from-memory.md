---
id: 096
title: "Open a kopia repository from an in-memory config (no config file): kopia fork patch, re-vendoring, gokopiafp ops"
status: done
priority: medium
type: feature
created: 2026-09-20
updated: 2026-09-20
tags: [kopia-subtree, gokopiafp, keychain, security]
---

## Goal

Let the Go side open a repository from a configuration that exists only in
memory, so that [[095-sync-whole-repository-via-keychain]] can keep the
connection credentials in the (iCloud) Keychain and **never write a plaintext
config file**. Scope of this issue: the kopia change, the re-vendoring, and the
`gokopiafp` ops. The Swift side (`RepositoryStore`, UI, wipe/re-paste) is 095.

## Decisions from the 095 review (2026-09-20)

- One repository, permanently. Connection credentials + kopia password in one
  synced JSON Keychain item; device-bound secrets in a separate
  `AfterFirstUnlockThisDeviceOnly` item.
- **No plaintext config file at all** (the user, on 095 Q3: "you will do D").
- A new Mac **attaches the repository only**: mounts/slices are chosen manually,
  so the cost of a new device is predictable (reconciliation storms).
- Tests and CLI tools may keep using a config *file* — the path-based API stays.
- UI: the connect dialog gets a "try reconnecting from iCloud Keychain" button
  beside "enter token"; the app also reads the Keychain at start.
- Wipe and re-paste the token on this Mac; no migration code.
- A second real Mac is the fallback test machine if iCloud does not work in the VM.

## Findings from reading the kopia code (narsil + direct reads; kopia/ = `localisms`)

1. **`openWithConfig` is already file-free.** `repo/open.go` `openWithConfig(ctx,
   st blob.Storage, cliOpts, password, options, cacheOpts, configFile string)` has
   the comment "opens the repository with a given configuration, avoiding the need
   for a config file". `Open` is a thin wrapper: `LoadConfigFromFile` → `openDirect`
   (build storage from `lc.Storage`, `readonly` wrap, defaults) → `openWithConfig`.
   The only exported entry that takes a config is the path-based `Open`.
2. **Every config-file writer** (`LocalConfig.writeToFile` callers):
   `Connect` (`connect.go:60`), `SetClientOptions` (`connect.go:118`),
   `SetCachingOptions` (`caching.go:36`), `ConnectAPIServer`
   (`api_server_repository.go:32`), and **one runtime write-back**: the throttler's
   `OnUpdate` callback in `openWithConfig` (`open.go:289-296`), which reloads the
   file, sets `Throttling`, and rewrites it when throttling limits change. The
   first four are setup/CLI paths.
3. **`ConfigFilename()` consumers:** only the maintenance lock
   (`maintenance/maintenance_run.go:182`, `ConfigFilename()+".mlock"`) and the
   kopia server's status API. With an empty name the lock file would become the
   relative path `.mlock`. `gokopiafp` does not run maintenance today.
4. **Credentials are never rewritten by kopia.** For the S3 family (production is
   `cdnread`, which embeds `s3.Options` plus `cdnURL`), assume-role and
   web-identity credentials are minted and refreshed **in memory** by the minio
   `credentials` providers (`s3_storage.go:347-430`). `sessionToken`,
   `accessKeyID`, `secretAccessKey` in the config are static *inputs*. So there is
   no runtime credential write-back to capture, and the device-only token item
   holds only static device-bound inputs, not refreshed tokens (see open
   questions).
5. **Kopia tags its own secrets:** `kopia:"sensitive"` on `b2.Key`,
   `s3.{SecretAccessKey,SessionToken,WebIdentityToken}`,
   `azure.{StorageKey,SASToken,ClientSecret,ClientCertificate}`,
   `sftp.{Password,KeyData}`, `gdrive`/`gcs` `ServiceAccountCredentialJSON`,
   `webdav.Password` (consumer: `internal/scrubber/scrub_sensitive.go`).
   `AccessKeyID` is *not* tagged although it is a credential.
6. **Device-bound, path-valued options** (a path on Mac A means nothing on Mac B):
   `s3.WebIdentityTokenFile`, `azure.AzureFederatedTokenFile`,
   `gdrive`/`gcs` `ServiceAccountCredentialsFile` (`credentialsFile`),
   `sftp.Keyfile` and `KnownHostsFile`; also the `rclone` provider's external
   `rclone.conf`. These cannot be synced meaningfully.
7. **`gokopiafp` coupling is narrow:** every op goes through
   `gokopiafp.OpenRepository(ctx, configPath, password)` (`kopiafp.go:56`, which opens
   a read handle and an upload handle) or `repo.Connect` (`session/ops.go:198`, the
   filesystem connect). The `configPath` arg appears in `session/session.go:718` and
   `session/ops.go:173,214,279,338`.
8. **Portable content is `{storage, password}`.** The token has no client options;
   `hostname`/`username` are filled by defaults at open, per device. Syncing Mac A's
   `hostname`/`username` would make two Macs write snapshots under one identity —
   the two-writer hazard of 046/047 — so they must not travel.

## Plan

### Kopia (fork clone `/Users/rjkroege/tools/_builds/kopia`)

Branch `in-memory-config`, forked from `localisms` (not master; `localisms` carries
the `cdnread` provider the production repo uses):

- `repo.OpenWithLocalConfig(ctx, lc *LocalConfig, password, options)`: `Open` minus
  the file. `Open` and the new function share the post-load code, so no behaviour
  change for path-based callers.
- `openWithConfig`: register the throttler `OnUpdate` write-back only when
  `configFile != ""`.
- Maintenance: no local `.mlock` file when `ConfigFilename()` is empty (skip the
  local flock; the repository-level maintenance owner still serialises).
- Unit tests in kopia (no file is ever created; throttling update in memory).
- Not added: an in-memory `Connect` (nothing calls it; the token import validates
  by opening).

### Vendoring (this repo, `kopia/`)

`git subtree pull` is unusable (057: the rebase dropped the split point). Re-vendor
by the same clean tracked-tree replace as 057 (`git archive` of the branch's
committed content), record the branch and commit in the commit message and here.
Never patch `kopia/` in place in this repo — the fork clone is the source of truth.

### gokopiafp

- `gokopiafp.OpenRepositoryFromConfig(ctx, cfg *repo.LocalConfig, password)`;
  `OpenRepository(ctx, path, password)` stays.
- The ops that take `configPath` also accept a `config` object (LocalConfig JSON:
  `storage` + `caching`). `config` wins if both are present. Argument validation is
  updated so either is sufficient.
- Tests against the fixture repository: open from memory reads the same snapshot
  content as open from a file; no config file exists on disk; a bad password and a
  missing `storage` fail cleanly.

## Result, 2026-09-20

- **Kopia fork:** branch `in-memory-config` in `/Users/rjkroege/tools/_builds/kopia`,
  forked from `localisms` (1090bf77), one commit `b699cac2` (`repo/open.go`,
  `repo/maintenance/maintenance_run.go`, new `repo/open_local_config_test.go`).
  **Local only — not pushed.** *Update 2026-09-20 (per the user):* that commit was
  undone with `git reset --mixed`; the branch is now at the `localisms` tip with the
  three files as **uncommitted working-tree changes** (recover the commit with
  `git cherry-pick b699cac2` while it is still in the reflog). The vendored copy
  here is committed. Its new tests pass; `go test ./repo/
  ./repo/maintenance/...` passes except `TestMetrics_CompressibleData` (36 vs 33),
  which fails identically on unmodified `localisms`.
- **Vendored:** `kopia/` re-vendored from that branch (`1933c1c8`). Before the
  re-vendor `kopia/` already matched `localisms`, so the diff was exactly the three
  files of the patch.
- **gokopiafp:** `gokopiafp.OpenRepositoryFromConfig`; a `repoSource` embedded in
  the args of `repo.open`, `repo.validate`, `repo.sources` and `source.listDir`
  (`configPath` or `config`, `config` wins). `describe()` keeps the config out of
  every log line. `repo.connect` (the filesystem connect, which writes a file by
  definition) is unchanged. `go test ./...` in `gokopiafp` passes, including new
  tests against the fixture: in-memory open lists the same manifests/entries as
  file open, wrong password is `bad_password`, a malformed config is `op_failed`,
  a relative cache directory is rejected, and no file is created in the working
  directory.
- **Fixture:** `tools/mkrepo.sh` had to be run (`/tmp/kopiabrowser-testrepo` was
  absent, so the fixture-based tests had been skipping).
- **Gotcha:** the `build/libkopiafp.a` make rule does not depend on `kopia/`, so a
  re-vendor alone does not rebuild the archive; `make libkopiafp` after touching
  `kopia/` (or fix the dependency). The Swift side must not switch to `config`
  until the archive is rebuilt.
- **Not done here:** the Swift side (095) — the Keychain item, `hasRepository`,
  arrival polling, the connect-dialog affordance, wipe and re-paste.

## Decisions on the open questions (2026-09-20, from the user)

- **First-version provider scope: only providers shaped like the production repo**
  (`cdnread`, and plain S3 with static access keys). A configuration with a role,
  session token, web-identity token or path-valued field is refused with a clear
  message; there is **no device-only item in the first version** (nothing in the
  supported shape is short-lived or device-bound). The scope grows as needed.
- **`hostname`/`username` do not sync**; they stay per-device defaults. Revisit when
  needed.
- Verified on 2026-09-20 (values not printed): the production `cdnread` config sets
  `accessKeyID`, `secretAccessKey`, `bucket`, `endpoint`, `region`, `cdnURL`,
  `duration`; `sessionToken`, `roleARN`, `roleEndpoint`, `roleRegion`, `sessionName`
  are empty.

## Acceptance criteria

- The `in-memory-config` branch builds and its new tests pass in the fork.
- `kopia/` here is byte-for-byte that branch's committed tree, with the re-vendor
  commit naming the branch and commit.
- `go test ./...` in `gokopiafp` is green, including the new in-memory tests.
- An in-memory open never creates a config file (asserted).

---

## User commentary

<!-- Reserved for the user's own notes/comments on this issue. -->
