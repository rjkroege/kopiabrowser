---
id: 163
title: "Research: can a file's kopia snapshot history appear as macOS document versions, and what do .strictVersioning and .versionNoLongerAvailable mean for us"
status: backlog
priority: medium
type: research
created: 2026-11-10
updated: 2026-11-10
tags: [fileprovider, versions, fetch, research, 120]
---

## Goal

Answer two separate questions, which 149's G2 proposal ran together:

1. **Consistency (small):** what fetch-time version options actually ask
   of the extension, and whether we should honour `.strictVersioning`.
2. **Feature (large):** whether, and how, a file's older kopia snapshots
   can be offered through Apple's document versions UI (File > Revert To >
   Browse All Versions, `NSFileVersion`). The kopia repository already
   keeps those versions.

## Context

- The user's comment on 2026-11-10 (149, under G2): "the implications are
  not clear to me. the versioning support is to support Apple's versionned
  file scheme? Kopia repo is a natural fit for the versionned file scheme
  as we have... versions. pull this out into its own issue."
- [[149-fp120-fetch-fidelity]] decision proposals F3 and G2.
- What the SDK headers say (MacOSX 27.2, read 2026-11-10). Question 1 only:
  - `NSFileProviderReplicatedExtension.h`,
    `NSFileProviderFetchContentsOptionsStrictVersioning`: "Set by the
    system to inform the provider that any other content version than the
    requested one will be discarded. If the provider cannot supply this
    version, it should fail with NSFileProviderErrorVersionNoLongerAvailable."
  - The same header, `fetchPartialContents`: "If the requested version
    cannot be retrieved, the provider can choose to provide a different
    version of the file, unless …StrictVersioning is set … If some content
    is returned, the item must have the corresponding version. The system
    will detect any mismatch and handle it as a remote update."
  - `NSFileProviderError.h`, `…VersionNoLongerAvailable` (-2009):
    "intended to be returned by fetchPartialContentsForItemWithIdentifier,
    when …StrictVersioning is set, to tell the system that a remote update
    happened to the item that outdated the requested version."
  - So `requestedVersion` and `.strictVersioning` are about fetching
    *the current* version consistently: one read of a file mustn't mix two
    generations. They aren't a way to browse history. With F1
    (`fetchConsistently`) we already return bytes that match the item we
    report.
- None of the FileProvider headers mention `NSFileVersion` or a versions
  browser. How the versions UI works for a FileProvider domain is unknown.
  Possibilities include: Apple's own local version store (`.DocumentRevisions-V100`)
  working on the mount or not; a separate API; or no support at all. This
  needs research.
- Related: `design.md` (snapshots as a read-only browse tree, Put Back,
  prompts/061), and the per-snapshot browsing the app already offers.

## Task

1. **Question 1.** Write 2–3 sentences for the user on what
   `.strictVersioning` changes in practice: when fileproviderd sets it
   (a partial fetch of a file that's already partly materialized), and
   what goes wrong if we ignore it (mixed bytes on disk, which F1 already
   prevents for whole fetches). Then recommend a course: honour it (149's
   ~5-line proposal), or leave it. The user decides.
2. **Question 2, research only:**
   - On the guest, check whether Browse All Versions is offered for a file
     on a KopiaTest mount, and what it shows.
   - Search Apple's documentation, WWDC sessions, and the SDK
     (`Foundation/NSFileVersion.h`, FileProvider) for any provider hook
     that supplies versions.
   - If one exists, sketch how kopia snapshots of a file (same path across
     manifests, deduplicated by ObjectID) would map onto it.
   - If none exists, say so, and list the alternatives: the app's snapshot
     browser, a "Show Versions" custom action, or Put Back.
3. Write the findings here, and propose next steps for the user.

## Acceptance criteria

- Question 1 is answered in plain terms, and the user has decided on
  `.strictVersioning`.
- Question 2 is answered with evidence (guest observation plus the source
  documentation), and a recommendation is written for the user.

## Notes

- Research only. Any implementation is filed separately.
- Guest only for live checks. Never write to the production repository.
