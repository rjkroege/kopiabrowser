---
id: 185
title: "Finder offers only Delete Immediately: r/w items never advertise .allowsTrashing"
status: backlog
priority: medium
type: bug
created: 2026-11-22
updated: 2026-11-22
tags: [fileprovider, trash, finder, capabilities, 172]
related: [172, 164]
---

## Seen live (host, Release 2b98a186, 2026-11-22)

On debugexercise (a r/w slice of `/a`, mounted with the 172 build, so
`supportsSyncingTrash = false`), Finder offers only the "Delete Immediately"
dialog. Move to Trash is not available.

`fileproviderctl evaluate …/KopiaBrowser-debugexercise/juggler.pdf`:
`capabilities = 536870959` = 0x2000002F = reading, writing, reparenting,
renaming, deleting, evicting. `.allowsTrashing` (0x10) is missing.

## Cause

`Item.capabilities` (`app/KopiaExtension/Item.swift:304`) never sets
`.allowsTrashing`. That was on purpose: design.md Q9 says
"`capabilities` never advertise `.allowsTrashing`". Finder offers Move to
Trash only for items that have it. 172's guest check called
`FileManager.trashItem` directly, which skips that check, so 172's
"Move to Trash now works" was never checked in Finder.

## Task

1. On the guest: add `.allowsTrashing` to r/w files, packages and directories
   (never on read-only or pinned domains), and keep `supportsSyncingTrash = false`.
2. Check what fileproviderd then sends for a Finder Move to Trash. We want a
   `deleteItem` and the item in `~/.Trash`, as in 172. We don't want a
   `modifyItem` reparenting into `.trashContainer` (our trash enumerates
   empty, so the item would vanish). Drive Finder itself, not `trashItem`.
   172 found Finder's AppleEvent `delete` blocked over ssh by an Automation
   prompt; grant it on the guest or use the vm-ui-smoke route.
3. fpstate after the trash: backlog 0, nothing pending. The next commit drops
   the item.
4. Update design.md Q9 and 172's note, add a capability test, run the full
   §10 gate.
