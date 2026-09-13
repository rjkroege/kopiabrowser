---
id: 084
title: "Consider abandoning Apple's FileProvider framework as the sync/mount mechanism"
status: done
priority: high
type: research
created: 2026-09-04
updated: 2026-09-13
tags: [fileprovider, architecture, strategy, performance, reliability]
---

## Goal

Decide whether continuing to build on Apple's `FileProvider` framework
(`fileproviderd` + a `NSFileProviderExtension`/`Provider.appex`) is still
the right foundation for this project, or whether the accumulated cost of
working around its limits has crossed the point where an alternative
mount/sync mechanism (a FUSE-based mount, a custom daemon, or some other
approach) would be cheaper than continuing to patch around this one.

## Context

This is a strategic/research issue, not a bug fix — it exists to force an
explicit decision rather than let the project keep accumulating
FileProvider-specific workarounds by default.

**Performance ceiling, not implementation bugs**
[[079-survey-bulk-materialization-performance-levers]] profiled
`fileproviderd` directly (`sample`) and found ~42% of its time is real
compute scaling with domain item count, not idle or fixable inefficiency;
[[080-measure-fileproviderd-backlog-size-proposal]] confirmed via direct
SQL access that domain "a"'s `reconciliation_table` holds ~2.86M rows,
independently corroborated three separate ways;
[[081-spotlight-indexing-performance-vs-icloud-drive-comparison]] found
the same figure driving a multi-million-item Spotlight indexing queue,
and — notably — that iCloud Drive, Apple's own reference implementation
of this same framework, never seems to face a domain anywhere near this
scale. External research reviewed this session
(`~/Downloads/Investigating Slow Apple Fileproviderd Performance.md`,
cross-referenced into 079) independently corroborates that large domains
are a documented failure class for `fileproviderd` across every
third-party integration checked (Dropbox, OneDrive, Nextcloud) — this
does not look specific to our implementation.
[[083-domain-slicing-ui-and-system-support]] is the "keep FileProvider,
work around the ceiling" answer to that evidence — this issue is the
"maybe don't" alternative that should be weighed against it before
committing engineering time to slicing.

**Reliability cost, not just performance cost**
The framework has also been a recurring source of correctness bugs and
operational fragility, independent of the scale problem above:
[[044-rebase-signal-enumerator]], [[046-second-writer-resurrection]],
[[047-single-writer-actor]], [[065-fetchcontents-not-supported]],
[[069-put-back-graft-bypassed-modified-tracking]] were all real bugs in
the extension/session layer's interaction with FileProvider's contract;
[[project_2026_08_17_storm_incident_response]] and today's session
(2026-09-04, see `prompts/restart.md` and
`prompts/skills-reconciliation-monitoring.md`) both surfaced
whole-daemon-level fragility not attributable to our code at all — today
specifically, a screen *lock* (not logout) made the live
`Provider.appex` lose access to its stored repository credential for
~78 minutes, stalling reconciliation with no crash and no error surfaced
to the user (see project memory
`project_screen_lock_stalls_live_credentialstore_reads.md`); separately
this session also found two long-lived "ghost" FileProvider domains
(`org.liqui.fp9.p9provider`, an old prototype of this same project, and
Apple's own FruitBasket sample) still registered and `Enabled: true`
with no live app behind them, and confirmed that disabling them by
renaming their tracking directory does **not** survive a reboot —
`fileproviderd` recreates a stub domain directory on every boot as long
as the app bundle is still known to LaunchServices (see 079's "F0"
section and today's post-reboot check). None of this is a single fixable
bug; it reads as a pattern of the framework's operational model being a
poor fit for a large, actively-synced domain over an untrusted daemon
lifecycle.

**What this issue is not**: it is not itself a decision to rewrite
anything. It exists to make the tradeoff explicit and gather the
information needed to actually decide, since the default (keep adding
workarounds like 083's slicing) is currently happening by inertia rather
than by comparison against the alternative.

## Task

### A. Characterize what FileProvider actually buys us
Enumerate what capabilities the project currently depends on that
`fileproviderd` provides "for free" (Finder integration, on-demand
materialization, system-level trash/versions/tagging support, Spotlight
indexing, iCloud-style UI affordances) versus what has had to be built or
worked around anyway (the entire session layer's own conflict/lineage
machinery, custom reconciliation-health monitoring, ghost-domain
lifecycle management). The real comparison is against what re-doing the
*already-worked-around* pieces would look like, not against a clean-slate
FileProvider implementation.

### B. Survey alternatives
At minimum evaluate: (1) a user-space FUSE mount (e.g. via macFUSE or a
similar kext-free framework) with our own sync/reconciliation daemon,
giving up native Finder/Spotlight integration for full control over
scaling and lifecycle; (2) continuing with FileProvider but scoped
per-083's slicing to keep every domain small enough to stay inside the
regime where it behaves well; (3) a hybrid — FileProvider for
small/interactive domains, something else for bulk/archival sources. For
each, estimate rough engineering cost and what user-visible capability is
gained or lost.

### C. Decision criteria
This needs input from the user, not just engineering judgment: how much
does native Finder/Spotlight integration actually matter for this
project's target users, versus reliability and the ability to handle
large sources without per-domain size limits? Is there a size/usage
threshold below which FileProvider clearly remains the right choice
regardless of the above (e.g. "small personal sources: keep
FileProvider; anything approaching a million items: don't")?

### D. If abandoning (or partially abandoning) is chosen
Scope a migration path that doesn't require an all-at-once rewrite —
likely needs to coexist with FileProvider-based domains for some
transition period, given the existing single-writer actor and
conflict/lineage machinery ([[046-second-writer-resurrection]],
[[047-single-writer-actor]]) was built assuming FileProvider's domain
model; that machinery may be largely reusable underneath a different
front-end mount mechanism since its job (never let two writers corrupt
one kopia source) doesn't depend on FileProvider specifically.

## Acceptance criteria

Closing the *research* half means A–C above have real answers (C
specifically needs the user's input, not an assumption) and a
recommendation is written down with its reasoning. Closing the
*decision* half means either (a) FileProvider is explicitly kept, with
083's slicing approach adopted as the mitigation and this issue closed as
"decided: keep," or (b) a migration issue is filed with a scoped plan per
task D and this issue closed as superseded by it.

## Resolution (2026-09-13)

**Decided: keep.** This project remains FileProvider-based and accepts its
known limits (the scale ceiling documented in 079–081, and the operational
fragility documented above and in the storm/screen-lock incidents). No 083
domain-slicing work is being adopted as a mitigation as part of this
decision — that remains a separate, unstarted backlog item if pursued later.

Task B/D's alternative-mechanism survey and any migration work are **not**
being done inside this project. The user is starting a **separate,
standalone project** to explore non-FileProvider alternatives (FUSE-based
mount, custom daemon, etc.) from a clean slate. That exploration is out of
scope for kopiabrowser and untracked here; if it ever produces something
worth migrating to, that would come back as a new issue at that time, not as
a continuation of this one.

Closing per this issue's own acceptance criteria, option (a): FileProvider
explicitly kept, decision recorded, no scoped migration filed.

## Notes

- Filed 2026-09-04, prompted by today's screen-lock stall incident
  landing on top of an already-substantial pile of FileProvider-specific
  performance and reliability findings from 079–083 and the project's
  bug history. Not itself an emergency — the live domain recovered on its
  own within this session — but the pattern across a full project history
  is what motivates asking the bigger question now rather than continuing
  to accumulate workarounds one issue at a time.
- Filed per `always.md`'s "each work-item will start at a clean context"
  convention — re-read 079–083 and the memories cited above for the full
  evidence base before starting design work here.
