---
id: 009
title: "KopiaBrowser-verify domain add/remove broken after a fileproviderd restart"
status: done
priority: medium
type: bug
created: 2026-08-12
updated: 2026-08-12
tags: [fileproviderd, domain-lifecycle, incident]
---

## Goal

Record and resolve the incident where `KopiaBrowser-verify` domain add/remove
broke entirely after a `fileproviderd` restart, with two orphaned "verify"
`DomainConfig` entries stuck.

## Context

Surfaced 2026-08-12 while live-verifying the recursive-delete fix
(`item.delete` `recursive` support, `runbook.md`'s "pi-game-boy" incident
writeup) and a follow-on error-code-mapping fix. Current state at the time:
the domain was not mounted or functional at all — worse than before this
session's fixes, though the underlying kopia repository was untouched.

**How it got here, in order:**

1. Reset the domain (`runbook.md` §6) to get a clean baseline, since it had
   been stuck in a non-converging, 1.48M-entry reconciliation storm. The
   reset worked and produced a healthy fresh domain.
2. Discovered the *actually running* `Provider` process was not being
   rebuilt by any of this session's `make app` runs: `ps aux` showed it
   loaded from DerivedData, 6 days stale, predating every fix made this
   session and the previous one. `fileproviderd` caches the extension's
   bundle location somewhere more persistent than per-domain state,
   apparently tied to the daemon's own process lifetime, not the app's.
3. Separately (fixed/documented): `app/build/Debug/KopiaBrowser.app` itself
   was also stale before an `xcodebuild clean` — Xcode's incremental build
   wasn't relinking `KopiaExtension.framework` even though `make app`
   reported `BUILD SUCCEEDED`. **This means any fix "verified" earlier in
   this session, before the clean rebuild, was never actually running
   live.** `xcodebuild clean` before `make app` reliably forces a real
   relink.
4. With explicit user go-ahead, restarted `fileproviderd` to clear whatever
   it was caching. The provider disappeared from `fileproviderctl dump`
   entirely afterward — expected.
5. After the restart, `NSFileProviderManager.add(domain:)` stopped
   completing at all: no domain ever appeared, no error logged anywhere.
6. Two stale `DomainConfig` entries named "verify" were left visible in the
   app's own UI, both failing to remove via the UI's remove button with
   `"remove failed: The application cannot be used right now."`

## Task

Leading hypothesis (restarting `fileproviderd` may have reset the
extension's System Settings approval state — same category as the
documented first-install case, `runbook.md` §0) was raised with the user.

## Acceptance criteria

- Domain add/remove works again.
- The two orphaned "verify" `DomainConfig` entries are cleaned up.
- The recursive-delete and error-code-mapping fixes are re-verified live
  against a genuinely running, current extension (they had only been
  confirmed via `go test`/`make test-swift`, not end-to-end, per point 3
  above).

## Notes

**Resolution: a full reboot fixed it.** Post-reboot, `pluginkit -m` (no
filter) listed the provider — it had not been appearing there before, even
after `pluginkit -a` and a `fileproviderd` restart. The two orphaned
`DomainConfig` entries were cleared by hand (direct plist edit of `domains`,
since the UI remove button was broken), then `--add-domain` worked
immediately from the correct, current build path. **Root cause of the
original stuck state (point 3 above) was never identified** — only that a
reboot clears it; if it recurs, that's the fastest fix, no need to repeat
the `pluginkit`/`fileproviderd`-restart investigation first.

This also partially resolves [[019-fileproviderd-runs-forever]] open
question 4 ("does a rebuild alone silently relaunch a live production
`Provider.appex`?") — confirmed yes, a plain `xcodebuild build` caused
`fileproviderd` to relaunch `Provider` on its own initiative.

Follow-on considerations, not yet acted on:
- Harden `make app`/the Xcode project so an incremental build can't
  silently skip relinking against a changed external archive.
- [[025-graceful-restart-path]]'s "Reload Extension" guidance may need a
  caveat: if the app is ever launched from a different path than whatever
  `fileproviderd`/ExtensionKit originally resolved, a graceful reload may
  keep serving the old path indefinitely with no visible error.
