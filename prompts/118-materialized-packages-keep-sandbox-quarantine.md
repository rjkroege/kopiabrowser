---
id: 118
title: "Materialized package files carry the sandbox's com.apple.quarantine: write them the way plain-file fetches are written"
status: backlog
priority: medium
type: bug
created: 2026-10-31
updated: 2026-10-31
tags: [package, quarantine, xattr, sandbox, materialize, prefetch-cache]
---

## Goal

A package that comes back through `package.materialize` (fetchContents for
a package, prompts/074 and prompts/113) must not gain a
`com.apple.quarantine` the user's files never had. A plain file fetched
through the prefetch cache doesn't gain one, so build package files the
same way.

## Context

Found in prompts/115 (Problem 3), on domain `making`, clone
`_drafts/supragenius-hybrid-74d`.
- Every file `package.materialize` writes comes back with
  `com.apple.quarantine = 0086;<time>;Provider;`. The agent is the
  extension's executable. Seen 2026-10-30, and again 2026-10-31 11:38 on
  `MainMenu.nib/classes.nib` after an EvictHierarchy and a re-read
  (`fetchContents done item=i82 bytes=0`).
- Harmless for a `.nib`. A materialized `.app` would be treated by
  Gatekeeper as downloaded.
- **Removing the tag from inside the Provider does not work.** 115 tried
  it (ccc45cc8, then 3d95b6e5) and both were reverted:
  - 11:16, release 356cceb5: `Lremovexattr` on the restore's root
    directory failed with EPERM, which failed every package fetch
    (`fetchContents failed item=i73…i76 … operation not permitted`).
  - 11:38, release 3d95b6e5 (EPERM tolerated and logged): the files still
    had the tag, and no `[materialize] … sandbox kept` line was logged.
    So the strip found no Provider quarantine to remove at the time it
    ran. The tag is probably added after the strip, maybe when
    fileproviderd takes the directory over. Not established.
  - Conclusion: the sandbox does not let the Provider remove the quarantine
    it adds, and the tag may not exist yet when the Provider could try.
- Restore writes an item's stored xattrs (prompts/112). A quarantine the
  item really had is stored with its own agent (e.g. Safari) and must
  keep coming back.

The plain-file path (`app/KopiaExtension/Extension.swift`
`fetchContents`; `DomainSession.cloneForCompletionHandler`) does not show
the tag: `content.ensure` fills a sparse cache file, and the completion
handler gets an APFS clone of it in `NSFileProviderManager`'s temporary
directory. The package path (`DomainSession.materializePackage`) has kopia
restore create a new directory tree in that same temporary directory.

## Task

1. **Find exactly where the tag comes from.** Before writing code:
   - On a scratch domain, fetch a plain file and a package. Record
     `xattr -l` on the mount's copy, on the prefetch cache file and on the
     scratch clone (log the clone path), and on the restore's
     destination tree right after `restore.Entry` (log `Lgetxattr` from Go
     at that point).
   - Does the tag appear on files the Provider creates (sandbox) or only
     after fileproviderd moves the tree into place?
   - Why does the cache-clone path avoid it? Candidates: the cache file is
     created somewhere the sandbox doesn't tag (App Group container), or a
     clone keeps the source's (absent) xattrs.
2. **Build packages the way that avoids it.** Likely options, depending on
   step 1:
   - a. Restore the package into a directory under the prefetch cache
     root (or another untagged location), then clone the tree
     (`clonefile` / `copyItem`) into the temporary directory for the
     completion handler.
   - b. Restore each file's content through `content.ensure` into the
     cache, and assemble the package from clones (directories created
     where they don't get the tag).
   - c. If every file the Provider creates is tagged regardless of
     location, record it in design.md Q5 "Limits" and close.
3. Keep a stored quarantine (another agent) coming back, and keep 112's
   removal of the package mark.
4. Go test where possible; live check on a scratch domain, then on the
   supragenius clone: re-read a `.nib`, `xattr -l` shows no `…;Provider;`
   quarantine, and `org.example.task9` still comes back on
   `Task9Copy.nib/classes.nib`.

## Acceptance criteria

- A materialized package's files have no quarantine naming the Provider.
- A stored quarantine with another agent still comes back.
- Or, if no location avoids the tag, the limit is documented with the
  evidence from step 1.

## Notes

- Related: prompts/115 (Problem 3), prompts/074, prompts/113, prompts/112,
  prompts/018-prefetch-cache.md.
- Never `find` on the mounted domain; limit listings to the test subtree.
