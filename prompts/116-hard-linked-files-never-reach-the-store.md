---
id: 116
title: "Files hard-linked into the mount (e.g. a local git clone's .git/objects) never reach the store, so their snapshot is missing them"
status: in-progress
priority: high
type: bug
created: 2026-10-31
updated: 2026-10-31
tags: [fileprovider, hard-link, git, data-loss, snapshot, create-item]
---

## Update 2026-10-31: research done, detection and docs in, live check pending

- FileProvider has no hard-link support to hook into. The one documented
  signal is an eviction error: a file with several links fails eviction
  with `NSPOSIXErrorDomain` `EMLINK`. Details under "Findings".
- The user's two questions, answered under "Findings":
  - Can the extension see the local tree? On macOS, Apple's header says
    yes, through `getUserVisibleURL`. Not yet tried from our extension.
  - Can the extension know if and only if the mount has hard-linked
    files? Not from any event or volume attribute. Only by a walk of the
    materialized tree with `lstat` (link count above 1), or, for one
    file, by an eviction failing with `EMLINK`.	
- Done on branch `116-hard-linked-files-never-reach-the-store` (see
  "Changes"):
  - `gokopiafp/cmd/linkaudit`: lists the files under a subtree that have
    more than one link, without materializing anything (remedy d).
  - EvictHierarchy logs each `evictItem` failure, counts `EMLINK` ones as
    `hardLinked`, and logs their on-disk path and link count, read
    through `getUserVisibleURL`. Swift, needs a compile and a deploy.
  - design.md Q5 "Limits" and the runbook ("Hard links inside the mount")
    document the limit and the `git clone --no-hardlinks` advice (remedy c).
- Still pending: the live checklist below, on a throwaway domain, then a
  choice with the user on remedy b.

this is... tedious. because (for example) I have been directing you (i.e. claude)
to create separate local git clones to do work in parallel. can we configure git
globally to not use this feature?

Indepenent research answer: not really. `jj` is better here.

I had wanted to use KopiaBrowser to back development of large software.
But FileProvider will not tell us about hardlink creation.

Moreover: (see below) Kopia won't preserve them even if FileProvider did.

## Goal

A file that appears in the mount through a hard link must reach the store
and the next snapshot, like any other new file. Or, if FileProvider cannot
report it, the user must be told, and the gap documented. Today such files
silently never get stored: a restore gives a broken tree.

Confirm: FileProvider does not give us any indication that we create a hardlink?

## Context

**Found 2026-10-30** (prompts/115, during the 074 live check on `making`).
- The user ran `git clone` into `_drafts/supragenius-hybrid-74c`, from
  `~/Library/CloudStorage/KopiaBrowser-making/gitz/supragenius_hybrid`, a
  bare repository on the **same mount**.
- The snapshot right after (`k82cb2880c555846424e541af862e7e8b`, source
  `rjkroege@adaskin:/a`, 14:51:36) has
  `_drafts/supragenius-hybrid-74c/.git/objects/` with its 116
  subdirectories (`pack/`, `info/`, `61/`, …), all empty.
- It added 68 files over the previous snapshot. The clone has 232 files; the
  missing 164 are exactly the `.git/objects/*` files.
- fileproviderd's log shows `create-item` for `objects/` and every
  subdirectory, and nothing for any file inside them. There is no error and
  no skip message.
- On the local disk the clone was complete: the objects were there, with
  the source's 2010-11-18 mtimes. A reference clone into `/tmp` (another
  volume, so git copies) has link count 1 and nothing missing.

**Control, 2026-10-31.** The same clone made with `git clone
--no-hardlinks` (`_drafts/supragenius-hybrid-74d`) was stored completely:
snapshot `k47215759cd3c4d82b5a6cff1f3a26917` added all 232 files.

**The user's iCloud Drive experiments, 2026-10-31.** The user made hard
links in iCloud Drive (Apple's own FileProvider client) and found:
- The hard-linked file is not uploaded by iCloud.
- The link source becomes not evictable. Evicting it failed with "link
  count too high".
- A directory that contains it becomes not evictable too.
The user expects that no `createItem` arrives for a new link. So this is
fileproviderd's behaviour, not something our extension does wrong.

**Likely cause (inferred, not yet confirmed with a plain `ln`).** For a
local path, `git clone` hard-links the object files instead of copying
them. A new hard link adds a name to an inode fileproviderd already
tracks, and fileproviderd does not create an item, so it sends no
`createItem` for the new name. The extension is never told, so nothing
reaches the store.

**Impact.**
- Anything that hard-links inside the mount loses data in the snapshot,
  with no visible sign: `git clone` from a local path, `cp -l`, `ln`,
  Time-Machine-like tools, package managers that hard-link caches.
- Restoring that snapshot (or the mount on another Mac, or after a reset)
  gives a git repository with no objects.
- The live mount looks fine until the files are evicted.

Or unmounted.

## Findings

### What the SDK says (macOS 27 SDK, FileProvider.framework headers)

- No hard-link support anywhere. `grep -i 'hard.\?link\|link count'` over
  all the headers finds only the two eviction errors below.
  `NSFileProviderItem` has no link count. `NSFileProviderFileSystemFlags`
  is `UserExecutable`, `UserReadable`, `UserWritable`, `Hidden`,
  `PathExtensionHidden` (`NSFileProviderItem.h`). No domain option
  mentions links (`NSFileProviderDomain.h`).
- Eviction of a file with several links fails with `EMLINK`
  (errno 31, "Too many links"; Finder's "link count too high" in the
  user's test is most likely this):
  - `NSFileProviderManager.h`, `evictItemWithIdentifier:`: "Eviction might
    fail with … `NSPOSIXErrorDomain.EMLINK` : if the item has several
    hardlinks."
  - `NSFileProviderError.h`, `NSFileProviderErrorNonEvictableChildren`
    (-2006): directory eviction fails when a child cannot be evicted, and
    the underlying errors include "`NSPOSIXErrorDomain` errorCode: `EMLINK`
    : if the item had several hardlinks", each with `NSURLErrorKey`.
    That matches the user's "a directory containing it becomes not
    evictable".
- The pending set (`enumeratorForPendingItems`) lists only "items already
  known by the provider", and "initial transfer of a file from the disk to
  the provider will not be listed" (`NSFileProviderReplicatedExtension.h`,
  `pendingItemsDidChangeWithCompletionHandler`). A new link name is not
  known to us, so it should not appear there. To check live.
- `materializedItemsDidChange` fires "when a new directory is materialized
  or when a materialized directory is rendered dataless". A new link in an
  already materialized directory does neither. We do not implement it
  today.
- Apple Developer Forums and the web: no thread on hard links in a
  FileProvider domain was found. Third-party sync clients (Nextcloud,
  odrive) treat each name as a separate file, or do nothing special.

### What the extension receives today

- `createItem`, `modifyItem`, `deleteItem` are the only ways a local
  change reaches us (`app/KopiaExtension/Extension.swift`). If
  fileproviderd sends no `createItem` for the new name, nothing reaches
  the Go side.
- Before this change, EvictHierarchy counted a failed `evictItem` in
  `failed` and dropped the error. So an `EMLINK` from a link source was
  invisible. It now logs it (see "Changes").

### Answer: can the extension see the local tree? (remedy b)

Not confirmed: Apple's header says the opposite on macOS.
- `NSFileProviderManager.h`, `getUserVisibleURLForItemIdentifier:`:
  "Return the security scoped URL to the user visible location for an
  item … The returned URL grants read-write access to the user visible
  location for the corresponding item." The caller must call
  `startAccessingSecurityScopedResource` and use file coordination to read
  content or list children.
- The same comment: "On iOS, for replicated domains, the extension process
  will never be granted access to the user visible location." The
  restriction is stated for iOS only.
- Apple's documentation page adds: "Calling this method marks the process
  so that accessing the URL won't materialize the item. Instead, any
  attempt to read or write to an unmaterialized item fails with … EDEADLK."
  So the extension reading its own mount does not fault anything in.
- An Apple engineer on the forums (thread 719294): "You should be able to
  access files in the user visible location with the getUserVisibleURL
  API." (That thread is about the app, not the extension.)

I intend to eventually have you implement support for iOS so relying on MacOS
only behaviour would be unforrunate. However: there wouldn't seem to be any way
to actually create a hard link on iOS?

- Our app already uses it (`PutBackView.swift`, `FileRootedPutBack.swift`).
  The extension never has. Its sandbox has only the App Group and network
  entitlements, so the security-scoped URL is its only way in.
- So remedy b is possible on macOS in principle: list a materialized
  directory through `getUserVisibleURL`, compare names with the store's
  children, and import what is missing. Whether our sandboxed extension
  actually gets access is live checklist step 6.

### Answer: can the extension know iff the mount has hard-linked files? (remedy c)

Not cheaply, and not from an event:
- No FileProvider callback, item field, or domain option reports a link
  (above).
- There is no volume-level answer. The mount is not a volume: it is a
  directory on the Data volume. `stat -f %d` gives `16777232` for `~`,
  `~/Library/CloudStorage` and `~/Library/Mobile Documents`, and `df`
  shows `/dev/disk3s5` mounted on `/System/Volumes/Data`. APFS keeps no
  count of files with more than one link. The volume attributes of
  `getattrlist` (file count, directory count, sizes) say nothing about
  links. Since the mount shares the home volume, a link from outside the
  mount (`~/x`) into it is also possible at the file system level
  (checklist step 7).
- What is possible:
  - **Exactly, with a walk.** A file in the mount with `st_nlink > 1` has
    names that we never stored (except the one we know). An `lstat` walk
    of the materialized part of the tree finds every such file. Dataless
    directories hold no local files, so the walk can skip them, without
    listing them. The cost is one `lstat` per materialized entry.
    `cmd/linkaudit` does this from the terminal. The extension could do
    the same through `getUserVisibleURL`, if step 6 shows it has access.
    Open question (step 8): can `ln` link a dataless file? If yes, a
    dataless file can also have `st_nlink > 1`. `lstat` still shows it,
    and linkaudit reports it with `dataless: true`.
  - **For one file, by chance.** When the user, or EvictHierarchy, evicts
    a link source, the eviction fails with `EMLINK`. EvictHierarchy now
    logs that. Eviction by the system (disk pressure) does not report to
    us, so this is not a general signal.
- The walk finds files with several links, including the name we did
  store. Which names are missing from the store needs a comparison with
  the store's children (remedy b, or a store-aware linkaudit).

### Reproduction without a mount

`TestLocalGitCloneHardLinksObjects` (`gokopiafp/cmd/linkaudit`) shows the
trigger: a `git clone` from a local path on the same volume hard-links
every file under `.git/objects` (link count 2, the other name in the
source), and `--no-hardlinks` hard-links none. Those are exactly the
files missing from the 2026-10-30 snapshot. The FileProvider half (no
`createItem` for the new name) needs a mount: live checklist.

## Recommendation

1. **Now: c and d (done on this branch).** Document the limit, advise
   `git clone --no-hardlinks` or a `file://` URL, and give a tool that
   finds affected trees. Log the `EMLINK` eviction failures.

Confirm unmounting a (sub)domain is equivalent to an eviction? This is an
action taken from the UI. The UI can do the tree check and indicate that there
is a problem? Confirm that the UI can have the correct entitlements to audit
the materialized files?

2. **After the live check, if step 6 shows the extension can read the
   user-visible tree: b, done narrowly.** When a directory's children
   change (a `createItem` in it, or a snapshot), list it through
   `getUserVisibleURL` and `lstat` its entries. A regular file with
   `st_nlink > 1` and no store record by that name is imported as a new
   file (Go `importTree` already reads a file from disk; kopia's dedup
   means the content is stored once). That is remedy a's "store the link
   as its own file, sharing the content", done by detection, since
   fileproviderd never tells us. Questions for the user: is a
   per-directory scan cheap enough, and should the import be automatic or
   a custom action ("Store Hard-Linked Files")?

I ran an experiment with Kopia. See ~/wrks/bahhumbug ~/wrks/bahhumbug2. After
snapshotting ~/wrks/bahhumbug and restoring to ~/wrks/bahhumbug2, I observe that
hardlinked files are not restored with the hard-link state maintained because Kopia does not preserve
the hardlink DAG property (even if the Kopia backing is itself deduplicated.)

So: even if FileProvider told us, a snapshot, eviction, materialize cycle would still be data discarding.

3. Not recommended: a full-tree scan on every change. It is costly on a
   large mount, and the narrow version covers the git-clone case.

I concur. way too expensive. 

## Changes

- `gokopiafp/cmd/linkaudit/main.go`, new. `linkaudit [-json] <dir>` lists
  the regular files under `<dir>` with more than one link, grouped by
  inode, with the names found under `<dir>` and how many links are
  outside it. `lstat` only. A directory flagged `SF_DATALESS` is not
  listed (reported in `skippedDataless`). Exit 0 none, 1 some, 2 error.
  Needs no store or repository.
- `gokopiafp/cmd/linkaudit/main_test.go`, new:
  - `TestAuditFindsHardLinks`: links inside the root, a link from outside,
    a symlink (not counted), a plain file.
  - `TestAuditCleanTreeExitsZero`: exit 0, JSON `"linked": []`.
  - `TestLocalGitCloneHardLinksObjects`: the reproduction above.
  - The `SF_DATALESS` pruning cannot be tested outside a FileProvider
    domain: live checklist step 9.
- `app/KopiaExtension/Extension.swift` (Swift, needs a compile):
  - `Extension.isHardLinkEvictionError`: `NSPOSIXErrorDomain` `EMLINK`, on
    the error or among its `underlyingErrors`.

Is this actually fired?

  - EvictHierarchy logs every failed `evictItem`
    (`evictItem failed item=… domain=… code=… hardLinked=…`), counts the
    `EMLINK` ones, and its summary line gains `hardLinked=N`.
  - For up to 20 such items per root, `logHardLinkedItems` gets the
    item's user-visible URL, starts security-scoped access, `lstat`s it,
    and logs `hard-linked item=… nlink=… path=…`, or why it could not.
    Diagnostics only. This is also the first test of whether the extension
    can read the user-visible tree (step 6).

- `app/KopiaExtensionTests/ExtensionErrorMappingTests.swift`: three tests
  of `isHardLinkEvictionError` (direct, underlying, other errors).
- `prompts/design.md` Q5 "Limits": the hard-link bullet.
- `prompts/runbook.md` §2 "Hard links inside the mount": the limit,
  `--no-hardlinks`/`file://`, `linkaudit`, the log query, and repair.

Tests: `go vet ./cmd/linkaudit` clean; `go test -count=1 -v
./cmd/linkaudit`: all three pass. The Swift was type-checked with
`swiftc -typecheck` (sources and the test file), not built or run.
`make test-swift` is still to do.

## Live checklist (coordinator, with the user)

I will create a subdirectory. Use ~/Library/CloudStorage/KopiaBrowser-debugexercise

Setup:

```sh
M=~/Library/CloudStorage/KopiaBrowser-debugexercise
T=$M/hl116
mkdir "$T"
START=$(date '+%Y-%m-%d %H:%M:%S')
ext()  { /usr/bin/log show --info --start "$START" --predicate 'subsystem == "org.liqui.kopiabrowser"'; }
fpd()  { /usr/bin/log show --info --start "$START" --predicate 'process == "fileproviderd"'; }
```

fileproviderd obfuscates names in its log: `fileproviderctl obfuscate b`
gives the form to grep for.

1. **Plain link.**
   ```sh
   echo x > "$T/a"; sleep 5
   ext | grep -E 'createItem (start|done).*name=a '      # expect one
   ln "$T/a" "$T/b"
   stat -f '%i %l %N' "$T/a" "$T/b"                      # same inode, nlink 2
   sleep 30
   ext | grep -E '(create|modify)Item .*name=b '          # expect none
   ext | grep -E 'modifyItem start' | tail                 # did a get a modify (ctime/nlink change)?
   fpd | grep -i -E 'create-item|link|EMLINK' | tail -40
   fileproviderctl check -a "$T" -v -P                     # FPCK: any invariant about b?
   fileproviderctl dump <throwaway domain> | grep -n -i -E 'hl116|link' | head -40
   ```
   Record: whether `createItem` for `b` arrives, and anything fileproviderd
   logs or dumps for `b`.
2. ensure that there is a new snapshot to rjkroege@adaskin:/a. Can use kopia diff on that domain to determine what if anything was written in the above.

3. **linkaudit.** `cd gokopiafp && go run ./cmd/linkaudit "$T"`: expect
   one inode, names `a` and `b`, nlink 2, exit 1.
4. **Pending set.** `fileproviderctl dump` again after a minute: is `b`
   pending, or absent?
5. **Evict the source.** Finder Remove Download on `a`: expect an error
   ("link count too high"?). Then "Evict Downloaded Files" on `hl116`:
   ```sh
   ext | grep -E 'evictItem failed|EvictHierarchy done'
   ```
   Expect `evictItem failed item=<a's id> domain=NSPOSIXErrorDomain code=31
   hardLinked=true` and `done: … hardLinked=1`. Record the real domain and
   code if they differ (e.g. -2006 for a directory).
6. **Can the extension read the local tree?** Same run:
   ```sh
   ext | grep 'hard-linked item='
   ```
   - `nlink=2 path=…/hl116/a` (or `b`): yes, through `getUserVisibleURL`.
     Remedy b is possible.
   - `getUserVisibleURL failed` or `lstat failed errno=1` (EPERM) or
     `errno=11` (EDEADLK): no, or not this way. Record the text.
7. **Link from outside the mount.**
   ```sh
   echo y > ~/hl116-outside
   ln ~/hl116-outside "$T/fromOutside"; echo "ln exit $?"
   stat -f '%i %l %N' ~/hl116-outside "$T/fromOutside"
   sleep 30; ext | grep -E 'createItem .*name=fromOutside '
   rm ~/hl116-outside
   ```
   Record: does `ln` succeed (or EXDEV/EPERM), and does a `createItem`
   arrive (the inode is unknown to fileproviderd)?
8. **Link a dataless file.** Make `c`, snapshot, Remove Download on it,
   `ls -lO "$T/c"` shows `dataless`. Then `ln "$T/c" "$T/c2"`: does it
   fail, materialize `c` (a `fetchContents` for `c` in `ext`), or link a
   dataless file? `go run ./cmd/linkaudit -json "$T"` shows `dataless`.
9. **linkaudit skips dataless directories.** Make `$T/sub/f`, snapshot,
   Remove Download on `sub`, note the time, run `go run ./cmd/linkaudit
   "$T"`: `sub` is counted as a dataless directory, and `ext` has no
   `enumerator(for:` for `sub`'s item after that time.
10. **Delete one name.** New pair `d`/`e` (`ln d e`). `rm "$T/d"`: does a
    `deleteItem` for `d`'s item arrive, and does `e` (now nlink 1) get a
    `createItem`, or a `modifyItem` renaming the item to `e`? Snapshot and
    `kopia ls`: is `e` there?
11. **git clone.**
    ```sh
    git clone --bare --no-hardlinks <a small repo, e.g. ~/tools/kopiadeclutter> "$T/bare.git"
    git clone "$T/bare.git" "$T/linked"
    git clone --no-hardlinks "$T/bare.git" "$T/copied"
    git clone "file://$T/bare.git" "$T/viaurl"
    cd gokopiafp
    for d in linked copied viaurl; do go run ./cmd/linkaudit "$T/$d" | tail -1; done
    ```
    Expect links only in `linked`. Snapshot, then count files under each
    clone's `.git/objects` in `kopia ls -r`: `linked` missing its objects,
    `copied` and `viaurl` complete.
12. **Repair.** In `$T/linked`, for each file linkaudit lists:
    `cp -p f f.new && mv f.new f`. Expect a `createItem` for each, and the
    next snapshot has them. linkaudit then reports none. `git -C
    "$T/linked" fsck` passes.
13. Clean up: remove `hl116`, then the throwaway domain.

Write the results under a new "Live results" section here.

## Acceptance criteria

- [ ] The mechanism is confirmed or refuted, with the evidence written here
  (live checklist steps 1, 2, 10, 11).
- [x] The limit is documented (design.md Q5, runbook) with the
  `--no-hardlinks` advice and a way to find affected trees (`linkaudit`).
- [ ] The user has chosen whether to do remedy b (needs step 6).

## Notes

- Do not run `find` on the mounted domain (it forces full enumeration);
  limit any listing to the test subtree.
- The 2026-10-30 clone `supragenius-hybrid-74c` on `making` is an affected
  tree. It is a disposable test clone.
- Sources: SDK headers under `xcrun --show-sdk-path`'s
  `FileProvider.framework/Headers` (`NSFileProviderManager.h`,
  `NSFileProviderError.h`, `NSFileProviderItem.h`,
  `NSFileProviderReplicatedExtension.h`);
  developer.apple.com/documentation/fileprovider/nsfileprovidermanager/getuservisibleurl(for:completionhandler:);
  developer.apple.com/forums/thread/719294.

