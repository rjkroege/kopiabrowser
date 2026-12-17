---
id: 097
title: "A command-line way to ask KopiaBrowser what is mounted and where"
status: done
priority: medium
type: feature
created: 2026-09-20
updated: 2026-11-12
tags: [cli, diagnostics, domains, scripting]
---

## Goal

A non-interactive command that prints, for this Mac: **which KopiaBrowser domains
exist and where each is mounted**, plus enough about how each is being served to
diagnose the problems that cost hours on 2026-09-20 (ghost domains, stale build
copies, "which binary is live?"). Scripts (`tools/quit-app.sh`, the release and
deploy checks, test runners) and a human at a shell should get the same answer
without opening the UI or scraping `fileproviderctl dump`.

## Why now (what went wrong without it)

Today's work needed this answer over and over and got it by ad-hoc means:

- `tools/quit-app.sh` decides "is anything mounted?" from `pgrep` for a
  `Provider.appex` — a proxy. It cannot say *what* is mounted, and it trips on an
  idle Provider that `fileproviderd` respawned for a ghost domain.
- Hosted tests left `swifttest-*` **ghost domains** registered; they showed up only
  in `fileproviderctl dump` (whose identifiers can be obfuscated) and as stray
  `~/Library/CloudStorage/KopiaBrowser-…` folders, and not reliably in
  `NSFileProviderManager.getDomains` (prompts/004).
- Removing them failed with "An older version of the application is currently in
  use" because older-versioned copies of the app were registered with
  LaunchServices — visible only via `lsregister -dump`.
- "Which copy of the Provider serves this domain?" was answered by hand from
  `ps` (`app/build/Debug` vs `Release` vs DerivedData).
- `open KopiaBrowser.app --args …` silently re-activates an already-running
  instance without passing the arguments, so the existing scripting hooks are
  unreliable as a query mechanism; running the executable directly worked.

## What "mounted" means — the sources of truth (and where they disagree)

| Question | Source | Caveat |
|---|---|---|
| What domains does KopiaBrowser *intend* to have? | `DomainConfig.loadAll()` in the App Group `UserDefaults` (`Shared.defaults`, key `domains`) | can lag reality (prompts/070/071); cfprefsd may serve a stale copy after a direct plist edit |
| What domains does `fileproviderd` think are registered? | `NSFileProviderManager.getDomainsWithCompletionHandler` **and** `fileproviderctl dump` | the first can miss speculatively registered ghosts; the second is the only place they appear, with obfuscated ids |
| Where is a domain mounted? | `NSFileProviderManager(for: domain).getUserVisibleURL(for: .rootContainer)`; conventionally `~/Library/CloudStorage/KopiaBrowser-<displayName>` | a folder can remain on disk after its domain is gone (it did for domain "a") |
| Which binary serves it? | the running `Provider.appex` process path, and its `CFBundleVersion` / `KopiaGitRevision` | one process per domain; may be a stale copy |
| Is a repository attached? | `RepositoryStore.load()` (Keychain) — report present/absent, **never** contents | the record holds credentials |

The command should report the **disagreements**, because they are the bugs:
registered in `fileproviderd` but not in `DomainConfig` (ghost), in `DomainConfig`
but not registered (stale entry), a `CloudStorage/KopiaBrowser-*` folder with no
registered domain (leftover), and a Provider running from a path other than the
registered app.

## Proposed interface

`KopiaBrowser` already has scripting hooks (`--remove-domain-id`, `--reload-domains`,
`--reset-repository`, …). Add a read-only one, and make it behave like a CLI:

```
KopiaBrowser.app/Contents/MacOS/KopiaBrowser --list-domains [--json]
```

- **Headless:** no window, no Dock icon (accessory/prohibited activation policy),
  prints to stdout, exits. Exit status: 0 = ran; distinct nonzero for "could not
  query fileproviderd".
- **Human output** (default), one row per domain: display name, id, source,
  subpath, read-only/read-write, pinned manifest if any, mount path, whether the
  path exists, serving Provider (pid, path, version, revision). Followed by the
  attached-repository line and a **discrepancies** section.
- **`--json`** for scripts, stable keys, so `quit-app.sh` and others can consume it
  (`jq '.domains | length'`).
- **Invocation:** run the executable directly. Document that `open … --args`
  cannot be trusted for this (see above); consider a tiny wrapper
  `tools/kopiabrowser-ctl` that locates the registered app and runs it directly.
- **Safe with a live system:** read-only, takes no locks, does not touch a
  domain's session or trigger enumeration (never walks the mount — no `find`, no
  `ls -R` under `CloudStorage`).

## Suggested uses once it exists

- `tools/quit-app.sh`: replace the `pgrep` proxy with "no registered domain
  other than the ones I am allowed to ignore", and print *which* domains block the
  build.
- Ghost/stale detection before releases and after test runs
  (`make test-swift-app` should leave zero registered domains — assert it).
- The runbook's "which build is live?" and the manual VM/second-Mac checks.

## Out of scope (possible follow-ups)

- `--unmount-all` / `--remove-ghosts` (write operations; `--remove-domain-id`
  exists for one at a time).
- Reporting reconciliation state or stream-reset status beyond a pass-through of
  what `fileproviderctl dump` already says.
- A separate signed command-line binary; the app's own executable already has the
  App Group and Keychain entitlements a query needs. (A plain unsigned CLI could
  not read the group defaults reliably.)

## Open questions

- Should ghost detection call `fileproviderctl dump` (a subprocess, output format
  may change between macOS versions — 26 vs 27 already differ in places) or only
  use public API and report "cannot tell"?
- How is the Provider process for a domain identified robustly when several are
  running (match on the domain id in its launch arguments)?
- Should the JSON include the LaunchServices registrations of `KopiaBrowser.app`
  (the "older version in use" cause), or is that a separate `--doctor`?

## Acceptance criteria

- `--list-domains` on a machine with two mounted domains prints both with correct
  mount paths, and `--json` parses with `jq`.
- With a deliberately ghosted domain (registered, not in `DomainConfig`) and a
  stale `CloudStorage/KopiaBrowser-*` folder, both appear under discrepancies.
- With nothing mounted it prints "no domains" and exits 0 quickly, without
  launching a window or a Provider.
- It never prints credentials or the Keychain record, and never enumerates the
  mount.
- `tools/quit-app.sh` uses it and its refusal message names the blocking domains.

## Update 2026-11-12

- Partial building block only: `gokopiafp/fpdb/domains.go` `Mounted()`/`Resolve()` (145, `44c072e4`) lists mounted domains (id, name, mount) from the CloudStorage folder xattr, used by `fpstate` and `backlogserver -domain`. No `--list-domains` in the app; no DomainConfig/fileproviderd/Provider-binary cross-check; `tools/quit-app.sh` still uses `pgrep`.
- 075's `BackingCheck` now exists for reuse (142 item 6).
- Resolution (2026-11-12, user): closed, no need to do. The 2026-09-20 problems (ghost domains, stale build copies) have not recurred since single-location builds and the `quit-app` guard; `fpdb.Mounted()` / `fpstate` answer what is mounted.

---

## User commentary

<!-- Reserved for the user's own notes/comments on this issue. -->
