---
id: 135
title: "When a r/w domain opens read-only, fileproviderd keeps the items' r/w capabilities and retries writes forever"
status: backlog
priority: medium
type: bug
created: 2026-11-07
updated: 2026-11-07
tags: [read-only, capabilities, fileproviderd, writer]
related: [124, 121, 129]
---

## Problem

124 (VM, 2026-11-06), with the writer turned off
(`--writer-unregister --reload-domains`): the Provider opened the r/w
domain read-only and Go refused `createItem` (`read-only: domain is
read-only`), so nothing reached the repo. But `echo > file` in the shell
still succeeded locally. The file stays in the mount and fileproviderd
retries it, because it still has the items' old r/w capabilities cached,
and the error maps to `.noSuchItem`.

The same happens for any domain that turns r/o while mounted, not only
when the writer is off.

## Task

Either:
- make fileproviderd re-fetch capabilities when a session opens r/o for a
  domain configured r/w (signal the enumerators / working set so items
  are re-reported with r/o capabilities), or
- map the read-only refusal to an error fileproviderd treats as final, so
  it stops retrying and the user sees it.

Probably both. See 121 for the related contract issues. 129 may remove
the main way into this state (no silent r/o fallback), but a domain can
still be switched to r/o by the user.

## Acceptance

VM: turn the writer off on a mounted r/w domain; a shell write fails (or
the item shows an error) instead of sitting locally with endless retries.
