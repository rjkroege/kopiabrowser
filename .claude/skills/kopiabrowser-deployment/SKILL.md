---
name: kopiabrowser-deployment
description: >-
  Gotchas for deploying/redeploying a new KopiaBrowser build (extension,
  app, or both) against a live domain — picking up a code change, switching
  Debug to Release, or "just" rebuilding while the app happens to be
  running. Use this before any `make app`/`make release`/`xcodebuild` step,
  before reloading a live domain, or when a fix that should have landed
  doesn't seem to take effect. Every gotcha here was hit live, on a real
  domain, at least once — most of them cost hours of unnecessary
  reconciliation when missed.
---

# KopiaBrowser deployment gotchas

The one rule everything else here is a corollary of: **`fileproviderd`
cannot tell "the extension process died unexpectedly" apart from "the
extension process was deliberately taken down" — it infers a crash from an
unannounced disconnect and responds by scheduling a full-domain
reconciliation (stream reset).** On a small (~100k-item) domain that's cost
~11 hours (`prompts/025`); on the production domain (9.1TB, ~6.2M items)
it's cost a day-plus recovery (`prompts/088`'s 2026-09-11 redeploy
incident). Every step below exists to avoid triggering that path by
accident.

## 1. `ps aux | grep -i kopiabrowser` before touching anything

Do this first, every time, before any `make app`, `make release`, or raw
`xcodebuild` invocation — not just when you remember it might matter. A
plain `make app` run while `Provider.appex` is already live against a real
domain silently replaces the on-disk binary out from under the running
process; `fileproviderd` sees that as an unannounced death just like a
`kill -9` would, and schedules the same costly stream reset. This has
actually happened (2026-08-15, `KopiaBrowser-verify`, ~380k entries) — it
is not a hypothetical. If the app/extension is running, warn before
building, don't assume a "just building" step is inherently safe.

## 2. Never `kill` the `Provider` process to pick up a change

Use the graceful path instead: click "Reload Extension" in the running app,
or launch non-interactively with `--reload-domains`:

```sh
open app/build/Debug/KopiaBrowser.app --args --reload-domains
```

This calls `NSFileProviderManager.disconnect(reason:options:.temporary)`
then `.reconnect()` — it tells `fileproviderd` the extension is going away
on purpose. Confirmed live (`prompts/062`, 2026-08-27) to avoid the
stream-reset fallback entirely (`fileproviderctl dump` showed
`stream reset: no` across two consecutive reloads).

## 0. The Makefile now enforces rules 1 and 4 and single-location builds (2026-09-19)

`make app`, `make release`, `make test-swift`, `make test-swift-cover` and
`make test-swift-app` all depend on `quit-app` (`tools/quit-app.sh`): it asks
KopiaBrowser to quit gracefully (`osascript ... to quit`), waits, then
**fails the build** if any `Provider.appex` is still alive (quitting the UI
does not stop a Provider serving a domain — unmount/disconnect first, never
kill). `FORCE=1 make app` overrides the Provider check; only with nothing
mounted. Raw `xcodebuild` bypasses this — run `make quit-app` first.
Every `xcodebuild` also passes `SYMROOT=app/build`, so test builds no longer
land in DerivedData; **the text of rule 3 below describes the pre-2026-09-19
layout** and now applies only to stale DerivedData copies still on disk or
registered (delete them and re-`lsregister` `app/build/...`).

## 3. Know which binary is *actually* live before you rebuild it

Three different build outputs can each be "the KopiaBrowser that's
currently running," and they don't always match what you think you just
built:

- `app/build/Debug/` — what `make app` builds.
- `app/build/Release/` — what `make release` builds.
- `~/Library/Developer/Xcode/DerivedData/KopiaBrowser-*/Build/Products/Debug/`
  — what `make test-swift`/`make test-swift-app` (`xcodebuild test -scheme
  KopiaBrowserTests`) build and briefly host, via a *different*
  `BUILT_PRODUCTS_DIR` than the other two.

**Check which one is actually registered before assuming a rebuild took
effect**: `ps aux | grep Provider.appex`, look at the binary's path. If a
domain was ever added while a DerivedData-built copy happened to be the
live one (e.g. after a `make test-swift-app` run), it can stay pinned to
that copy indefinitely — a later `make app` + reload will rebuild and
re-register `app/build/Debug` all it wants while `fileproviderctl dump`
still shows `stream reset: no` and the log shows fresh PIDs, and the domain
keeps being served by the untouched, stale DerivedData binary the whole
time. Confirmed live, 2026-08-27 (`prompts/062`) and again 2026-08-30
(verifying `prompts/065`'s fix — a full quiesce→rebuild→re-add cycle
appeared not to fix the bug purely because of this).

**If DerivedData is what's live**, refresh *that* copy directly instead of
guessing:

```sh
cd app && xcodebuild build-for-testing -project KopiaBrowser.xcodeproj \
  -scheme KopiaBrowserTests -configuration Debug \
  -destination 'platform=macOS,arch=arm64'
```

This matches that scheme's `BUILT_PRODUCTS_DIR` exactly and re-runs
`lsregister -f -R` without running any tests, then reload as usual.

## 4. That DerivedData fix is itself a live-kill risk — disconnect first, no matter which path you're rebuilding

**This is the gotcha that actually cost real recovery time (2026-09-11,
`prompts/088`'s redeploy) — read this one twice.** Step 3's fix looks like
a safe, read-only-feeling `xcodebuild build-for-testing` command. It is
not, if the domain is *currently* being served from that DerivedData copy:
its `codesign --force` step replaces the on-disk binary/signature of the
**actively running** `Provider` process, and `fileproviderd`/ExtensionKit
treats that exactly like an unannounced crash — "Invalidating ... reason:
extension was unregistered" — triggering the same full stream reset as a
raw `kill`. Confirmed live: `fileproviderctl dump` showed `+ stream reset:
yes` for the 9.1TB/6.2M-item production domain immediately afterward, and
full recovery (CPU back to idle, reconciliation table fully settled) took
roughly a day.

This directly contradicts the older, narrower assumption that
"`make test-swift-app`/DerivedData builds are safe to run even with the
live app/extension running" — that assumption is **only true when
DerivedData is *not* the copy currently serving a live domain.** The safe
rule that covers both cases: **always disconnect gracefully first**
(Reload Extension button, or `--reload-domains`) *before* rebuilding a
live-registered binary **by any method** — a plain `make app` against
`app/build/Debug` and a DerivedData `build-for-testing` are equally
dangerous if the thing you're about to rebuild is the thing currently
running. Check `ps aux` for the live path (step 3), disconnect it, rebuild,
then reload.

## 5. Verify the reload actually worked — don't trust "no error" as success

After any reload, confirm with `fileproviderctl dump`:

- `+ stream reset: no` — the reload was graceful, nothing was lost.
- `+ stream reset: yes` — something triggered a full reconciliation; treat
  the domain as degraded for the scale-appropriate recovery window (hours
  on a small domain, a day or more on a multi-million-item one) rather than
  assuming it'll silently catch up unnoticed.

One nuance discovered live (2026-09-11): the `reconciliation (N entries)`
count printed alongside `stream reset` is **not** a shrinking backlog
counter that goes to zero as recovery completes — it tracks essentially the
same number as the local `reconciliation_table`'s total row count. Use
CPU (`ps aux` on `fileproviderd`/`Provider.appex`), relaunch stability
(`tools/diagnose.sh relaunches`), and whether the `reconciliation_table`
bucket counts have stopped changing across several samples as the real
progress signals — not whether that one number has dropped.

## 6. LaunchServices can keep resolving to a stale or competing registration

`make app`'s `xcodebuild ... build` succeeding — and even a full
quiesce→rebuild→re-add domain cycle — does **not** guarantee the *running*
`Provider.appex` is the one you just built. macOS resolves the extension
via LaunchServices' registered bundle-ID → path mapping for
`org.liqui.kopiabrowser`, not "whichever `KopiaBrowser.app` instance last
called `NSFileProviderManager.add()`." Confirmed live, 2026-08-30: a fix
appeared not to work after a full rebuild cycle; `strings` on the actually-
running `Provider` binary showed a build from two days earlier, and
`lsregister -dump | grep org.liqui.kopiabrowser` turned up **three**
separate registered `KopiaBrowser.app` copies (this repo's `app/build/Debug`,
a stale DerivedData copy, and a leftover scratchpad test build).

**If a rebuild-and-verify cycle doesn't show the expected behavior change,
don't assume the fix is wrong first** — check `ps aux | grep Provider.appex`
for the actual running binary's path, then `lsregister -dump | grep -A2
"path:.*KopiaBrowser.app"` for competing registrations. Fix:

```sh
lsregister -u <stale-path>/KopiaBrowser.app   # for each stale copy
lsregister -f -R -trusted <repo>/app/build/Debug/KopiaBrowser.app
```

Then quiesce (remove the domain) and re-add, and re-confirm the running
binary's path/build date rather than assuming the fix took.

## 7. Scripting-hook quirks: `--remove-domain-id`, `--add-domain`, `--reload-domains`

- `open KopiaBrowser.app --args ...` **reuses an already-running instance**
  and does not re-run `applyScriptingHooks` (it only runs once per process,
  in `init()`) — the hook silently no-ops if the app is already open. Quit
  the running instance first (`osascript -e 'tell application id
  "org.liqui.kopiabrowser" to quit'`), *then* `open -n ... --args ...` for
  a genuinely fresh process that will execute the hook. Confirm via `log
  show --info --predicate 'subsystem == "org.liqui.kopiabrowser"'` for the
  hook's own log line rather than assuming the `open` call took effect.
- `--reload-domains` iterates `DomainConfig.loadAll()` (persisted in the App
  Group's `UserDefaults`, not tied to which `.app` bundle registered a
  domain) — so it reconnects domains regardless of whether a Debug or
  Release process originally created them. Useful for the Debug→Release
  switch case below.
- As of `prompts/070`/`071` (commit `36148eea`, 2026-08-31),
  `--remove-domain-id` keeps `DomainConfig` in sync — this used to leave a
  stale duplicate entry behind (pre-070 behavior, now fixed); no longer a
  live concern, kept here only so a regression is recognizable if one ever
  reappears.

## 8. Switching a running Debug build to Release is a reload, not a fresh install

Debug and Release share identical bundle IDs and the same App Group
container, so this is mechanically the same "pick up a rebuild" case as
everything above, not a fresh add:

```sh
# 1. quit the running Debug KopiaBrowser normally (Cmd-Q / osascript quit —
#    never kill -9, see rule 2)
# 2. launch the Release build and immediately reload every registered domain
open app/build/Release/KopiaBrowser.app --args --reload-domains
```

Verify with `fileproviderctl dump` afterward, same as any other reload
(rule 5).

## 9. `actionaudit` before trusting any write-path change as deployed-correctly

Mandatory (`runbook.md` §9) before considering any change to
`session/ops.go`/`createsnapshot.go`/`rebase.go`/`session/snapshots.go`
verified:

```sh
cd gokopiafp
go run ./cmd/actionaudit -log "$CONTAINER/logs/extension-stderr.log" \
    -config "$CONTAINER/kopia/config" -store <path-to-store.bbolt-copy> -source <src>
```

`-store` **cannot point at the live domain's actual `store.bbolt`** while
the extension is running (it's held open read-write for the process
lifetime, and any read-only opener without an explicit `bolt.Options.Timeout`
hangs forever against it) — `cp` the file to a scratch path first and point
`-store` at the copy. Not expected to run perfectly clean on this project's
production domain (historical noise from before `prompts/047` landed is
expected); the goal is a stable, *understood* set of findings, not zero
findings — a fresh, previously-unseen finding tied to the change you just
deployed is the thing to actually worry about.

## 10. `lsregister -u` on a *live-serving* bundle is itself a live-kill trigger — same class of risk as rule 4, different mechanism

**Confirmed live, 2026-09-14 (prompts/090's redeploy).** The switch-to-a-
different-registered-copy procedure (rule 6's fix, used here to move a live
domain off a stale DerivedData copy onto a freshly built `app/build/Debug`)
looks read-only — `lsregister -u <stale-path>` only edits the LaunchServices
database, never touches the stale bundle's binary or signature. It is not
safe regardless: unregistering a bundle that a domain is **currently being
served from** removes fileproviderd/ExtensionKit's ability to revalidate the
extension it's actively hosting, which it treats the same as an unannounced
crash — triggering a full stream reset, confirmed via `fileproviderctl dump`
(`+ stream reset: yes`, a fresh scheduler registration timestamped to the
exact moment of the `lsregister -u` + reload sequence) immediately
afterward, and `fileproviderd` jumping to 175%+ CPU.

This happened *despite* following the documented safe sequence otherwise
(quiesce both app UI processes gracefully, rebuild only the not-currently-live
`app/build/Debug` path, confirm the new registration, then reload) — the
gap this rule closes is that rule 6's own fix procedure was never itself
checked against rule 4's live-kill lesson. **The safe rule, extended**:
before running `lsregister -u` on *any* path, check whether that exact path
is what `ps aux | grep Provider.appex` currently shows as live — if so,
disconnect that domain first (accepting that reconnect will follow
automatically within seconds per the empirical timing found the same
session, using the *old* binary harmlessly) and only run `lsregister -u`
after confirming (a fresh `ps aux` check) the live process has actually
exited, not merely after triggering a reload. Cheaper alternative not yet
tried: register the new copy (`lsregister -f -R -trusted <new-path>`)
*without* ever unregistering the stale one, then reload — multiple
registrations for the same bundle ID coexisting is itself only a
"which one does it resolve to" ambiguity (rule 6), not confirmed to be a
live-kill trigger on its own; only the explicit `-u` deregistration step
was implicated here.

## Notes

Grown out of three build-time incidents specifically (all 2026, this
project): the 2026-08-15 `make app`-while-running stream reset on a
disposable ~380k-item verify domain, the far costlier 2026-09-11
DerivedData-rebuild-while-live incident on the real 9.1TB production
domain (`prompts/088`'s redeploy), and the 2026-09-14 `lsregister -u`
live-kill (`prompts/090`'s redeploy, rule 10) — plus two separate "the fix
doesn't seem to have landed" investigations (2026-08-27, 2026-08-30) that
turned out to be stale-binary/stale-registration problems, not code
problems. Cross-reference `prompts/025-graceful-restart-path.md` (the
original stream-reset cost measurement) and `prompts/runbook.md`'s
"0. Building & enabling the app" section, which this skill summarizes into
an action-ordered checklist.
