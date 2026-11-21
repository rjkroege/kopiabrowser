---
id: 184
title: "A mounted read-only pinned-snapshot domain doesn't show as mounted in the app"
status: backlog
priority: medium
type: bug
created: 2026-11-21
updated: 2026-11-21
tags: [ui, picker, pinned, readonly, deploy]
related: [071, 075, 091]
---

## Seen live (host, Release 887b5a25, 2026-11-21)

Before a host redeploy, the user looked in KopiaBrowser and reported
"nothing mounted". But one domain was still mounted:

- DomainConfig held one entry: id `5AA62060-B3E3-44FB-9362-E750C7EC386B`,
  displayName `rjkroege @ Nov 12, 2026 at 05:46`, `readOnly: true`,
  `pinnedManifestID: 76216357492f13248ff9ede831e29e3d`, source
  `rjkroege@adaskin:/tmp/snapshot/Users/rjkroege`.
- `fileproviderctl dump` showed the domain alive (Provider pid 990, via
  ExtensionKit), and `~/Library/CloudStorage/KopiaBrowser-rjkroege@Nov12,2026at05:46`
  existed.

If the deploy had gone ahead on "nothing mounted", `make release` would have
replaced the binary of a running Provider. `quit-app` would have refused,
but the user's view of the app should not disagree with fileproviderd.
It was removed with `--remove-domain-id`.

## Likely cause (not yet confirmed in the UI)

`SnapshotPickerView.pickerSources` builds source rows only from domains with
`pinnedManifestID == nil` (`SnapshotPickerView.swift:123`). A pinned domain
shows only as the on state of its snapshot's toggle (`readOnlyBinding`),
nested under its source's history. So the mounted state is visible only
if the user expands that source and finds that one snapshot among many.
Nothing at the top level says that a pinned snapshot is mounted.

## Want

- Every mounted domain, pinned snapshots included, is visible at the top
  level of the window (a "Mounted" section, or a mark on the source row
  with a count of pinned snapshots), and each can be unmounted from there.
- First, reproduce on the guest: mount one pinned snapshot, collapse its
  source, and look at what the window shows.
