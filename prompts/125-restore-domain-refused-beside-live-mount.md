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

## Status (2026-11-07): implemented, live-verified except Put Back

**Decision (the user, 2026-11-07):** any r/o subdomain, live read-only or
pinned, full or subpath, is mountable beside anything, including a r/w
subdomain of the same path. The README notes the use: diff a r/o mount
against the r/w one while something works in it.

**Done (uncommitted on branch `125-restore-domain-refused-beside-live-mount`):**
- `DomainModel.canMountSubpath` takes the candidate's `readOnly` and
  `pinnedManifestID`; the overlap check runs only when the candidate and
  the existing domain both commit (`commitsToLineage`: r/w, unpinned).
  `addDomain` always calls it and passes both through.
- Subpath picker: new "Read-only" toggle, so r/o subpath mounts are
  possible from the UI; the picker's checks and `addDomain` call use it.
  Picker row ids include read-only, so a r/o and a r/w subpath domain of
  one path don't collide; the row label says "subpath, read-only".
- Picker: a live r/o full-source domain gets its own row under its source
  ("read-only", own Unmount). Before, it took over the source row
  (`bySource[cfg.source]`), hid the r/w domain and showed its toggle as
  its own. Found only by reading the app window over UI scripting; the
  shell checks (saved list, mounts, diff) were all fine.
- `--add-domain` test hook: `--manifest <id>` (implies `--read-only`) and
  `--subpath <path>`. Runbook §6 documents it.
- design.md rule points at `canMountSubpath`; README section
  "Read-only mounts beside a read/write one".
- Tests: 8 `canMountSubpath` cases + 2 `addDomain` cases. `make
  vm-test-swift`: app 91, ext 158 (1 skipped), 0 failures.

**Final VM state (2026-11-07 04:0x, fresh `make vm-fixture`):** KopiaTest
(r/w), Pin1 (`5d747eea…`), Pin2 (`4236baa5…`), LiveRO, DocsRO; saved list,
`fileproviderctl dump` and CloudStorage agree; r/w `docs` refused; app
window lists KopiaTest (r/w on), LiveRO (read-only), DocsRO (subpath,
read-only). No edits made, so the fixture is intact.

**Earlier live run (`103ec63f9de6-dirty`):** beside
the r/w full-source `KopiaTest`, all of these registered and mounted: two
pinned (different manifests), a live r/o full-source, a live r/o `docs`.
A r/w `docs` subpath was still refused (not added). After editing
`README.txt` and adding `docs/new125.txt` in `KopiaTest`, `diff -rq`
against each r/o mount listed the expected differences. The live r/o
mount picked the commit up only on poll (15 min interval, or
`--poll-now`); the README says so.

**Not done:**
- Put Back from a pinned domain into the live r/w one: UI-only (File menu
  → PutBackView → open panel). The guest is set up for it (`Pin1`,
  `Pin2`, `KopiaTest` mounted).
- No unified-log line for `addDomain` refusals (status line only); not
  needed for the fix.
- Pin1/Pin2 rows in the app window: shown only when the source row is
  expanded, which UI scripting couldn't do; check by eye.

**Found:** reading the fixture's 0-byte `empty.txt` fails on every mount
(ETIMEDOUT; Provider: `fetchPartialContents failed … no such file`). Not
caused by 125. Filed as [[136-empty-file-partial-fetch-no-such-file]].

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
