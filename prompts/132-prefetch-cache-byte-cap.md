---
id: 132
title: "Bound the prefetch cache by bytes, not file count; optionally seed it from committed delta files"
status: done
priority: medium
type: bug
created: 2026-11-07
updated: 2026-11-08
tags: [prefetch, disk, cache, eviction]
related: [018, 050, 124, 128]
---

## Status (2026-11-08): done (reviewed and accepted by the user)

Merged to main 2026-11-08. Steps 1 and 2 are implemented and verified on
the VM (results at the end). Step 3 is deliberately left out (the user's
call, 2026-11-07). The user reviewed and accepted the clone-into-Go
change.

Rebased onto main (after 130, 136, 135) before the merge: `0311183a` is
now `4da46e57`, `8d95baba` is now `2ab4b0cc`. The VM results below name
the pre-rebase builds that ran. Two conflicts, both in
`DomainSession.ensureMaterialized`: the `content.ensure` call goes
through the session's own transport (135), and the choice to stage in
`writer-outgoing` uses the session's `viaWriter`, not the process-wide
`KopiaFFI.usesWriter`.

## Problem

`prefetch.Cache` evicts by file count (`DefaultMaxFiles = 64`), never by
size. Seen:

- 124 B4: benchmark files filled the VM guest's disk, 8.5 GB in one
  domain's `store/prefetch`.
- 128: "Download Now" of a 13 GB folder puts all 13 GB in the cache.
- 050's VM check (2026-11-07): an orphaned domain's 8.5 GB cache left the
  guest at 4.9 GB free; macOS ran `com.apple.cache_delete.CriticalPurge`
  and evicted a just-uploaded file from the mount.

Disk pressure from our own cache makes the system evict users' files.

## Task

1. Add a byte cap (and keep the count cap): LRU-evict whole entries until
   under it. Pick a default relative to free space or a fixed size; decide
   with the user.
2. Orphans: a removed domain's state dir (and its cache) can outlive the
   domain (seen on the VM after `race124.sh setup` resets domains). Check
   whether `removeDomain`/`--reset-domains` deletes it; fix if not.
3. Optional, 050's original plan: when a commit releases a delta file,
   adopt it as a full-coverage cache entry (`Cache.Adopt`, details in
   050's "Going-forward proposal") instead of deleting it. Since 050's
   fix, this only helps after fileproviderd evicts its own copy. Do it
   only with the byte cap in place.

Don't change `growTo`'s read pattern here; that belongs to 128.

## Acceptance

Unit tests for the byte cap (eviction order, an entry larger than the
cap). VM: `readbench.sh cold 8 512` doesn't grow `store/prefetch` past
the cap.

## Decisions (user, 2026-11-07)

- Byte cap based on free space, plus the existing file-count cap.
- Step 3 (`Cache.Adopt` of committed delta files): skip it. Left out on
  purpose, not forgotten.

## Design

The cap is

    min(2 GiB, max(2 * window, (free + cached) / 10))

- `free` is the volume's available space (`statfs` `f_bavail`) for the
  cache dir. `cached` is what the cache holds now (sum of region widths).
  Adding `cached` back stops the cap from shrinking only because the cache
  itself used the space.
- The floor, 2 * window (128 MiB), keeps read-ahead alive under disk
  pressure. Below one window, every growth would be dropped and fetched
  again.
- Free space is read once per growth step (one `statfs` next to a
  repository read of up to 64 MiB), and once at `Open`. A failed reading
  uses 2 GiB.
- `Open` trims too, so a cache left over the cap by an older build shrinks
  at the next mount.

Eviction: LRU-evict whole idle entries until under both caps. This runs
after each insert, before each growth and after it. Before a growth, its
bytes are reserved and room is made first, so the disk peak stays near the
cap. Without that, every in-flight growth would overshoot, and one
`fetchContents` grows a whole file in one step.

An entry larger than the cap by itself:

- The FileProvider path (`EnsureInto`, below) serves it and drops it right
  away. The other entries stay; its growth doesn't push them out either.
- Plain `Ensure` (tests, `commit_refetch`) keeps it and evicts the others,
  since the caller still reads the cache file. It goes first once another
  item is touched.

So a sequential reader of one huge file holds at most about cap + window:
the region grows past the cap, is dropped, and the next request starts a
fresh region at its offset.

### The clone moved into Go

Before, Go returned the cache path and Swift cloned it (`copyItem`) after
`content.ensure` returned. With a byte cap that evicts often, the entry
could be evicted between the two (file deleted, or deleted and recreated
sparse). A recreated file would hand fileproviderd zeros. Now:

- `content.ensure` takes an optional `destPath`. Go clones the sparse file
  there (`clonefile`; a byte copy if the volume can't clone) before it
  returns, while the entry is held.
- Each entry has a `busy` count, held from lookup to release. The caps never
  evict a busy entry, so its file can't vanish mid-growth or mid-clone.
- `DomainSession.ensureMaterialized` passes a fresh scratch URL and returns
  it. `cloneForCompletionHandler` is gone.
- With the KopiaWriter (124), Go runs in the writer, which is sandboxed and
  can't create files in FileProvider's temp dir (`clonefile`: operation not
  permitted; found on the VM, every read failed). So the writer clones
  into `<container>/writer-outgoing/<uuid>` and the Provider moves it into
  the temp dir (a rename, same volume). On error the Provider removes it.
  A crash between the two would leave a file there; nothing sweeps it yet.

`prefetch.evict` (076) still drops an entry even when busy, as before.

## Orphaned state dirs (step 2)

- `removeDomain`, the `removeDomains` repository switch and
  `--remove-domain-id` already delete the state dir (091).
- `--reset-domains` did not. It removed every domain and cleared the
  configs but left every `domains/<id>` dir, prefetch cache included. That
  is how race124 setups left the 8.5 GB orphan.
- Fix: `--reset-domains` waits for all removals, then deletes every state
  dir except those of domains whose removal failed
  (`Shared.removeAllStateDirs(except:)`). That also clears orphans from
  earlier resets.
- Best effort: the scripts quit the app 5 s after `--reset-domains`. If
  removals take longer, the dirs stay until the next reset.
- No sweep at app launch: with 003's empty-config fault still unexplained,
  "no config" can't be trusted to mean "no domain".

## Change

- `gokopiafp/prefetch/cache.go`: byte cap, `Options`/`OpenOptions`,
  `FreeSpaceFunc`/`StatfsFree`, `busy`, `EnsureInto` with the clone,
  `ResidentBytes`/`ByteCap`.
- `gokopiafp/prefetch/bytecap_test.go`: LRU order, growth counted, entry
  larger than the cap (both ways), cap from free space (with the floor),
  free-space error, default via `statfs`, trim at `Open`, busy entry not
  evicted, room made before a fetch.
- `gokopiafp/session/ops.go`: `content.ensure` `destPath`; test
  `TestOpContentEnsureClonesIntoDestPath`.
- `app/KopiaExtension/{KopiaFFI,DomainSession,Extension,WriterClient}.swift`:
  pass `destPath` (staged through `writer-outgoing` with the writer), use
  the returned URL.
- `app/KopiaBrowser/KopiaBrowserApp.swift`, `app/Shared/SharedConstants.swift`:
  `--reset-domains` state-dir cleanup.

`growTo`'s read pattern is unchanged (128).

## VM test plan

1. `make vm-test-swift` (`ARGS=--fixture` if fixture-count tests fail).
2. `make vm-deploy`; on the guest `pkill -TERM -x KopiaWriter` (130).
3. Orphan fix: list the guest's `domains/` state dirs, run
   `tools/vm/race124.sh setup` (it uses `--reset-domains`), and check that
   only the new domains' dirs remain. Also remove one domain from the app
   and check that its dir goes.
4. Acceptance: `df -h /tmp` on the guest, compute the expected cap, then
   run `tools/vm/readbench.sh cold 8 512` (needs the race124 setup) while
   sampling `du -sk` of the subdomain's `store/prefetch` every second.
   Pass: it never exceeds the cap by more than the entries being served
   at that moment (busy entries can't be evicted; with readbench's
   parallel reads that is up to 4 growths, `DefaultMaxConcurrentGrowth`).
   After the run it is at or under the cap.
5. Correctness spot-check: `cmp` a read-back bench file against its
   source; look for `evict`/`evict-oversized` in the prefetch stats.

## VM results (2026-11-07, guest goldenmac, 59 GiB disk)

- `make vm-test-swift` at 0311183a: ext 158 tests (1 skipped), app 91
  tests, 0 failures. Host processes and pluginkit unchanged before/after.
- `make vm-deploy` at 0311183a, then `pkill -TERM -x KopiaWriter`.
- Orphans, `--reset-domains` (via `race124.sh setup`, 05:08): before, 39
  state dirs (about 4.6 GB, one of them 4.1 GB); after, only the 4 new R124
  subdomains' dirs. Free space 21 → 25 GB.
- First `readbench.sh cold 8 512` (05:09): all 8 reads failed with
  `content.ensure …: cloning prefetch cache file: operation not
  permitted`. Cause: the writer's sandbox (see "The clone moved into Go").
  Fixed in 8d95baba.
- Redeployed 8d95baba (rsync 05:12:59). The writer that `vm-deploy` left
  running was still on 0311183a (pid 43506, started 05:10:49: issue 130).
  After `pkill`, the writer that came back was pid 50525, rev 8d95babace02,
  started 05:13:58.
- Second `readbench.sh cold 8 512` (05:13–05:14): 8 x 537 MB read,
  172 MB/s aggregate, 0 fetch failures. `cmp` of 2 files against the
  source: equal. `writer-outgoing` empty afterward.
- Media subdomain `store/prefetch`, `du -sk` sampled every second (103
  samples). Cap computed per sample as min(2 GiB, (free + cache) / 10):
  - Raw peak: 1,175,680 KB (1.12 GiB) at 05:14:09, with free 11.1 GB and
    the cap at 1,227,877 KB.
  - Strict criterion (never over the cap): met, 0 samples over.
  - Lenient criterion (over only by busy entries; ends at or under): met.
    End: 458,880 KB with the cap at 836,298 KB.
  - The cap fell with free space (about 1.34 GB → 0.46 GB during the read)
    and the cache followed it down.
- Guest disk: lowest free was 4.17 GB (05:14:33), mostly fileproviderd's
  materialized copies plus two benchmark snapshots in gofakes3. That is
  above the 3 GB stop line the sampler enforced.
- `--remove-domain-id` of one R124 subdomain (05:16): its dir went, the
  other 3 stayed.
- `make vm-fixture` (its `--reset-domains`, 05:16): the 3 R124 dirs went;
  only the new KopiaTest dir is left. Free 24 GB.
- Not checked: the prefetch evict/evict-oversized stat counts. This build
  wrote no stats file under the media subdomain's state dir.

## VM results after the rebase (2026-11-08, build `9e58c4f31978`)

Main with 130, 136 and 135 merged, plus 132 rebased on it.
- `make vm-deploy`: the guest runs `9e58c4f31978`, the same as the host build.
- Guest test cache (`$TMPDIR/kopiabrowser-test-container/kopia/cache`)
  cleared by hand, then `make vm-fixture`.
- `make vm-test-swift ARGS=--fixture`: ext 170 tests (1 skipped), app 91,
  0 failures.
- Live, KopiaTest (r/w, through the writer): `cat empty.txt` exits 0;
  `diff -r /tmp/kopiabrowser-testrepo/source <mount>` differs only by
  `.Trash`; a shell write (`merged132.txt`) was created with r/w
  capabilities and is in the next snapshot (07:41:13, `kopia show`
  prints its content). `writer-outgoing` is empty afterwards.
