---
id: 125
title: "\"Restore from…\" is refused for a source that already has a domain: 091's subpath overlap check applies to pinned domains"
status: open
priority: high
type: bug
created: 2026-11-05
updated: 2026-11-07
tags: [domains, restore, subpath, regression, put-back]
related: [054, 061, 063, 075, 091]
---

## Restart notes (2026-11-07): start here

**State.** Nothing implemented. Branch `125-restore-domain-refused-beside-live-mount`
is cut from main at `90522980` (050 and 124 merged, 129–135 filed). The
host runs release `d04949508687` with only `debugexercise` mounted (a
throwaway source); don't add or remove host domains, the user does that.

**The code, as of today (line numbers checked 2026-11-07):**
- `app/KopiaBrowser/DomainModel.swift:570` `addDomain`. The 071 duplicate
  guard first (keep as is), then at ~589 the overlap check runs whenever
  `subpath != nil` or the source already has any domain.
- `DomainModel.swift:641` `canMountSubpath(source:subpath:)`: loops over
  every domain of the source, ignores `readOnly` and `pinnedManifestID`,
  and "no subpath" counts as overlapping everything. That loop is the bug.
- Callers: `addDomain` itself; `SubpathPickerView.swift:103` (inline
  feedback) and `:209` (mount), both for r/w slices (`readOnly: false`);
  `addRestoreDomain` (`DomainModel.swift` just below `addDomain`) goes
  through `addDomain` with `readOnly: true` + a pin, from
  `SnapshotPickerView.swift:536`.
- Tests: `app/KopiaBrowserTests/DomainModelTests.swift:315` onward. They
  set `model.domains` directly (no FileProvider registration), so the new
  cases can do the same.

**Plan (the Fix section below, made concrete):**
1. A predicate "commits to the lineage": `!readOnly && pinnedManifestID == nil`.
2. `canMountSubpath` gains the candidate's `readOnly` and
   `pinnedManifestID` (default to r/w unpinned so the picker's calls keep
   their meaning). If the candidate doesn't commit, return ok. In the
   loop, skip existing domains that don't commit.
3. `addDomain` passes them through. Keep the error text for the real
   r/w-vs-r/w conflicts.
4. **Ask the user before coding** the one open decision: may a live
   read-only full-source domain sit beside a live r/w domain of the same
   source? It can't corrupt the lineage (never commits). Recommendation:
   allow it, since the predicate then needs no special case; but it is two
   Finder views of the same live tree.
5. Tests listed under "Tests" below, plus: the picker case (a r/w slice
   beside a pinned full-source domain is allowed) and the unchanged r/w
   rejections.

**Things to check while there:**
- Go side: nothing refuses two sessions of one source. Sessions are keyed
  by state dir (`gokopiafp/session/session.go:784`, `openKey` includes
  source, subpath, readOnly, manifest), and 124's commit lock is taken
  only on commit. Since 124 every session, pinned ones too, opens in
  KopiaWriter (the 129 "scope" behaviour); confirm a pinned and a live
  session of one source coexist there in the VM run.
- Put Back (061/063, `PutBackView.swift`): its common flow (pinned domain
  of a source → that source's live r/w domain) becomes reachable for the
  first time since 091. It may have its own bugs; note them, file
  separately unless trivial.

**Where to run things:**
- Swift unit tests: `make vm-test-swift` (runbook §10). Never
  `make test-swift*` on the host while a domain is mounted (quit-app
  refuses anyway).
- Live: VM only. `make vm-deploy`, then **restart the guest writer**
  (`pkill -TERM -x KopiaWriter` on the guest) because of
  [[130-vm-deploy-writer-relaunch-race]]. `make vm-fixture` (or
  `race124.sh setup` for subdomains), mount the source r/w, then "Restore
  from…" an older snapshot, then Put Back one file. Watch the guest disk
  (`df -h /tmp`; see [[132-prefetch-cache-byte-cap]]).
- No Go changes are expected, so `actionaudit` isn't required unless Put
  Back testing commits something unexpected.

**Done when:** the tests below pass in the VM, the live sequence works,
design.md/runbook mention the rule ("overlap applies only between
domains that commit"), status → done, merged with the user's OK.

## Symptom

Mounting a snapshot of a source with "Restore from…" (054) fails when that
source already has any domain. The status line says:

    cannot add <name>: a full-source domain and a subpath domain of the same source can't coexist

Neither domain is a subpath, so the message is wrong too. Found in the VM
during 075's live check (2026-11-05, case B setup): a second pinned domain
of `src-gc` was refused while the first one was mounted.

Consequences:
- You can't open an old snapshot of a source you have mounted live, which
  is the main use of "Restore from…".
- Put Back (061/063) is broken for that case. Its common flow copies from a
  pinned restore domain into the live read/write domain *of the same
  source* (`PutBackView.swift` header), and the pinned domain can't be
  created while the live one exists.
- Two pinned domains of one source can't coexist.

## Cause

`DomainModel.addDomain` (`app/KopiaBrowser/DomainModel.swift`, around line
568) runs `canMountSubpath` whenever the source already has any domain:

```swift
if subpath != nil || domains.contains(where: { $0.source == source }) {
    let check = canMountSubpath(source: source, subpath: subpath)
```

`canMountSubpath` compares the new domain's subpath with every existing
domain of the same source. It treats "no subpath" as the whole source,
and the whole source overlaps everything. It ignores `pinnedManifestID`
and `readOnly`. So any second domain of a source is refused unless both
are non-overlapping subpaths.

Since `7f9c95b2` (2026-09-19, landing 091 subpath mounts).

## Why the rule shouldn't apply

The overlap rule protects one shared snapshot lineage
([[091-subpath-mounts-shared-lineage]]). Read/write domains of one source
all commit into that one lineage, and overlapping read/write slices would
commit the same paths twice. A pinned domain is a read-only view of one
fixed manifest. It never commits, never rebases, and shares no state with
any other domain. A live read-only domain never commits either.

## Fix

Apply the overlap check only between domains that commit: both the new
domain and the existing one are read/write and unpinned. Concretely,
`canMountSubpath` takes the candidate's `readOnly`/`pinnedManifestID`,
skips the check when the candidate doesn't commit, and in the loop skips
existing domains that don't commit. The 071 idempotency guard above it
(exact duplicate of source, readOnly, pin and subpath) stays as it is.

Decide during the fix: should a live read-only full-source domain be
allowed beside a live read/write one of the same source? It can't corrupt
the lineage, but it's two views of the same live tree.

## Tests

- `DomainModelTests` canMountSubpath cases (line ~315) keep passing for
  read/write domains.
- New: a pinned domain beside a live r/w full-source domain is allowed;
  two pinned domains of one source (different manifests) are allowed; a
  pinned domain beside r/w subpath slices is allowed; a r/w full-source
  domain beside a pinned one is allowed.
- Live, in the VM (`make vm-fixture`): mount the source r/w, "Restore
  from…" an older snapshot of it, Put Back a file from the pinned domain
  into the live one.
