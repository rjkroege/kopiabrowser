---
id: 172
title: "Try supportsSyncingTrash = false instead of an empty trash answer"
status: backlog
priority: low
type: idea
created: 2026-11-12
updated: 2026-11-12
tags: [fileprovider, trash, enumerate, 164]
related: [164]
---

## Goal

Find out whether `NSFileProviderDomain.supportsSyncingTrash = false` stops
fileproviderd asking for the trash container at all.

## Context

164 decision 19: throwing `NSFeatureUnsupportedError` from the trash
enumerator worked but left the trash container pending for good (throttled
retry, Cocoa 3328), so it was reversed 2026-11-11; the empty answer stays.
That code is on local branch `j2-decision-19-trash` (1b636f6a code, 3c357569
docs). The domain flag was never tried.

## Task

1. On the guest: set the flag where domains are created, remount, check
   fileproviderd no longer enumerates the trash and nothing stays pending
   (fpaudit quiescence), and that Finder delete still works.
2. Ship only if nothing user-visible changes. Then delete the branch
   `j2-decision-19-trash`; if not shipped, record the result here and
   delete it anyway.
