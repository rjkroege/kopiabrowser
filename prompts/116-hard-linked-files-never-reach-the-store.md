---
id: 116
title: "Files hard-linked into the mount (e.g. a local git clone's .git/objects) never reach the store, so their snapshot is missing them"
status: done
priority: high
type: bug
created: 2026-10-31
updated: 2026-11-01
tags: [fileprovider, hard-link, git, data-loss, snapshot, create-item]
---

## Update 2026-10-31: research done, detection and docs in, live check pending

- FileProvider has no hard-link support to hook into. The one documented
  signal is an eviction error: a file with several links fails eviction
  with `NSPOSIXErrorDomain` `EMLINK`. Details under "Findings".
- The user's two questions, answered under "Findings":
  - Can the extension see the local tree? On macOS, yes, through
    `getUserVisibleURL`, confirmed live 2026-11-01.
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
- The live checklist is done: see "Live results". The user's decisions are under
  "Decisions". The new unmount dialog and eviction message are checked live.
- 2026-11-01: the user's review comments are answered inline, each under its
  comment, marked "Answer (2026-11-01)". The recommendation changed: drop
  remedy b.

this is... tedious. because (for example) I have been directing you (i.e. claude)
to create separate local git clones to do work in parallel. can we configure git
globally to not use this feature?

Indepenent research answer: not really. `jj` is better here.

**Answer (2026-11-01): yes, it can be configured globally.** There is no
`clone.*` setting for it, but a URL rewrite does it:

```sh
git config --global url."file:///".insteadOf "/"
```

Git then treats every local path as a `file://` URL, and a URL never
hard-links. Tested in a scratch directory (not a mount), git 2.54 (Apple
Git-157):

| Command, in a scratch directory | Linked files in `.git/objects` |
| --- | --- |
| `git clone src x`, no rule | 5 |
| `git clone --no-hardlinks src x`, no rule | 0 |
| `git clone file://…/src x`, no rule | 0 |
| rule set: `git clone /abs/src x` | 0 |
| rule set: `git clone src x` (relative) | 0 |
| `git worktree add` | no clone, no object files |
| `jj git clone --colocate` | 0 |
| `jj workspace add` | 0 |

The costs:
- It applies to every local clone on this Mac, so those clones copy instead
  of link, and take the disk and time that implies.
- `git remote get-url` shows a `file://` URL. The stored URL stays the plain path.
- A narrower rule on the `~/Library/CloudStorage/` prefix misses a clone from
  outside the mount into it, which is on the same volume.
- It only fixes `git clone`. `ln`, `cp -l` and other tools still link.

For parallel work on one repository, `git worktree add` and `jj workspace add`
avoid the clone altogether. I have not changed your `~/.gitconfig`. Live step
11b checks all of this on a mount. Step 11a checks a second git behaviour:
`core.createObject` documents link-then-delete as a way to write each new
object, so a plain `git commit` may make a brief hard link as well.

I had wanted to use KopiaBrowser to back development of large software.
But FileProvider will not tell us about hardlink creation.

Moreover: (see below) Kopia won't preserve them even if FileProvider did.

## Goal

A file that appears in the mount through a hard link must reach the store
and the next snapshot, like any other new file. Or, if FileProvider cannot
report it, the user must be told, and the gap documented. Today such files
silently never get stored: a restore gives a broken tree.

Confirm: FileProvider does not give us any indication that we create a hardlink?

**Answer (2026-11-01): confirmed, in the SDK and live, for a clean source.** No
callback, item field or domain option reports a link, and eviction's `EMLINK` is
the only mention ("Findings"). Live, `ln` to a clean file sends only a
`modifyItem` for the parent directory, and none for the source. A dirty source
does surface the name later, as a side effect ("Live results").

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

**Answer (2026-11-01):** the worse case, confirmed live. Unmount has no `EMLINK`
guard and deletes the names with only the standard prompt. See the answer under
"Recommendation" item 1, and step 12b in "Live results".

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

It can, on macOS: confirmed live (step 6 in "Live results"). Apple's header says
so too.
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

**Answer (2026-11-01): the API exists on iOS, but I found no ordinary way a
user would trigger it.** The iPhoneOS 27.1 SDK declares both `link()`
(`unistd.h`) and `-[NSFileManager linkItemAtURL:toURL:error:]`
(`API_AVAILABLE(ios(4.0))`), so an app could try. Files has no such command,
and there is no system shell or `git`. A third-party git or shell app might
do it; whether the sandbox allows that inside a FileProvider domain is
unverified, and I have no iOS device test for it.

The portability answer is firmer: the header says that on iOS
`getUserVisibleURL` "will always fail with `NSFileReadNoPermissionError`" in a
replicated extension. So anything that needs the extension to read the local
tree (remedy b) is macOS only. That's one more reason not to build on it.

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

**Answer (2026-11-01).**

*Unmount is not equivalent to eviction.* Evicting is per item, and
fileproviderd refuses it with `EMLINK`, per the SDK. Unmount calls
`NSFileProviderManager.remove(domain)` (`DomainModel.removeDomain` through
`SystemDomainRegistry`), which removes the whole local replica. The header
documents no link check. That form takes no removal mode; the `mode:` form
offers `RemoveAll`, `PreserveDirtyUserData` and `PreserveDownloadedUserData`
(not tried). Live, it deleted every name in the mount, tracked or not (step
12b). The UI has three such paths (Unmount, and two in
`SnapshotPickerView`, which call `removeDomain`), plus `removeDomains` in
`DomainModel`.

*The UI could do the check.* It is the one place that knows the user is about
to drop the local tree. Nothing in the app needs the extension's cooperation.

*Entitlements: none needed, confirmed live.* The app is sandboxed with the App
Group, network and `files.user-selected.read-write`. A throwaway hook,
`--audit-links-domain-id <id>`, walked the root through `getUserVisibleURL`'s
security-scoped URL with `lstat`, found the linked names, and skipped a dataless
directory without materializing it (steps 6b and 9). It does not use file
coordination, though the header asks for it when listing children, and needed
none here.

The check would run only at unmount and only on macOS, and its cost grows with
the materialized tree. Recommendation: add it, since unmount is where the names
are destroyed.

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

**Answer (2026-11-01): agreed on the link structure, with one distinction.**
`~/wrks/bahhumbug/file-{1,2}` have link count 2 and `bahhumbug2`'s have 1, as
you say. The source agrees: in our fork (`41c60ef2a82e`), `snapshot.DirEntry`
has name, type, mode, size, mtime, uid, gid, object ID, summary and attributes,
with no inode or link count. So a snapshot cannot express that two names are one
file. It only sees that they have the same content.

There are two different losses:
- **Names and content (today's bug).** A name fileproviderd never reports is
  absent from the snapshot, and so is its content if no other name has it. In
  the `git clone` case the objects survive under the source repository's names,
  but the clone is missing them.
- **Shared identity (your experiment).** A snapshot of a real directory has both
  names and their content, restored as independent files. A later edit to one no
  longer shows in the other.

So importing the names (remedy b) would save the first and not the second. For
`.git/objects`, independent copies are fine, because those files never change.
Anything that relies on edits showing through every name stays broken.

**Revised recommendation:** drop remedy b. It would be macOS only, needs a scan,
and restores only part of what a hard link means. Stop at c and d, and treat
hard links as unsupported inside a mount. That means large development trees in
a mount need the git rule above, `git worktree`, or `jj`. The goal at the top
of this doc then becomes "the user is told, and the gap documented". It's your
decision; I'll make the wording match when you rule.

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

**Answer (2026-11-01): yes, seen live, but only in a narrow case** (step 5 in
"Live results"). It fires only if all of these hold:
- The user runs our **Evict Downloaded Files** action. Finder's Remove Download
  and system eviction go straight to fileproviderd and never enter our code.
- The source is a store record of type file. The new name `b` is not in the
  store, so it is never tried.
- The source is clean. `hierarchy.evictable` puts a dirty file in `skippedDirty`
  and `evictItem` is not called. So the source must already be in a snapshot,
  which is why step 5 now takes one first.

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
./cmd/linkaudit`: all three pass. `make test-swift` 2026-11-01, from the worktree: 154 tests, 2 failures, neither
from this change. `testWorkingSetEnumeratorEnumerateChangesHonorsSmallSuggestedBatchSize`
is prompts/114. `testEveryDomainConfigSaveAllCallSite…` fails only because the
worktree is under `/private/tmp`: its path handling yields `/privateapp/…`.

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
5. **Evict the source.** First make sure `a` is clean: Finder's **Snapshot
   Now**, and see it in step 2's diff. A dirty `a` is skipped, and nothing is
   logged. Finder Remove Download on `a`: expect an error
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
6b. **Can the app audit the tree?** Quit the app, then:
   ```sh
   open -n dist/export/KopiaBrowser.app --args --audit-links-domain-id <id>
   /usr/bin/log show --info --last 5m --predicate 'subsystem == "org.liqui.kopiabrowser"' | grep linkaudit
   ```
   - `linkaudit done: … linked=N failed=0`, with a `linked` line for `a` and
     `b`: yes, no new entitlement is needed.
   - `getUserVisibleURL failed`, or `list … failed` for the root: not this way.
     Record the text, then try file coordination.
   Also confirm no `enumerator(for:` in `ext` for a dataless directory.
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
11a. **Ordinary git writes.** Does a commit lose objects (`core.createObject`)?
    ```sh
    cd "$T/copied"; echo hi > n; git add n; git commit -qm n
    git count-objects -v | head -2
    ```
    Snapshot, then compare `.git/objects` in `kopia ls -r` with the local tree.
    Expect nothing missing. If objects are missing, the problem is wider than
    `git clone`: repeat with `-c core.createObject=rename`.
11b. **The ways to avoid links, on the mount.**
    ```sh
    git -c url."file:///".insteadOf=/ clone "$T/bare.git" "$T/viarule"
    git -C "$T/copied" worktree add "$T/wt"
    jj git clone --colocate "$T/bare.git" "$T/jjc"
    jj -R "$T/jjc" workspace add "$T/jjwk"
    ```
    linkaudit on each, then a snapshot: expect no links and complete trees.
12. **Repair.** In `$T/linked`, for each file linkaudit lists:
    `cp -p f f.new && mv f.new f`. Expect a `createItem` for each, and the
    next snapshot has them. linkaudit then reports none. `git -C
    "$T/linked" fsck` passes.
12b. **Unmount with a link present.** Make a new pair `u`/`v` (`ln u v`), plus
    `ln "$T/u" ~/hl116-keep` to hold the inode, and note the three names'
    `stat -f '%i %l %N'`. Snapshot. Unmount the domain from the UI. Record: any
    error or prompt, what is left at `$M` and any preserved location, and
    `stat -f %l ~/hl116-keep`. `2` or `3` means a name survived somewhere; `1`
    means all the mount's names were deleted. `rm ~/hl116-keep` after.
13. Clean up: step 12b's unmount removes the local tree. `hl116` stays in the
    latest `/a` snapshot and its history until a later mount deletes it and a
    snapshot follows. Decide whether to do that.

Write the results under a new "Live results" section here.

## Decisions (the user, 2026-11-01)

- **Remedy b is discarded.** Hard links are unsupported in a mount: the goal is
  that the user is told, and the gap documented.
- **Unmount in the UI** shows three buttons: Cancel, **Loss Check and Unmount**,
  **Force Unmount**. The check runs the audit with a progress display. If it
  finds nothing, the unmount goes ahead. Otherwise a dialog lists the files that
  would be lost.
- **Evict Downloaded Files** must tell the user when it hits a linked file: "Can't
  evict this folder because multi-linked files would be lost".
- **System eviction** (fileproviderd kicking files out): assumed to obey the same
  failure cases and not evict unevictable files. Not tested. The SDK's `EMLINK`
  documentation is about `evictItem`, and says nothing about system eviction.
- **README** gets a limitations section.

### What was built

- `app/KopiaBrowser/UnmountCheck.swift`, new:
  - `HardLinkAudit`: the walk. Reports an inode with two or more names in the
    mount. One name in the mount and others outside it loses nothing.
  - `UnmountController`: the steps, testable without a UI.
  - `UnmountCheckSheet`: progress and the report. The bar is indeterminate, with a
    running count, because the total is not known without listing the tree.
- `SnapshotPickerView.swift`: all three UI paths use it (subpath Unmount, the
  read-write toggle, the read-only toggle). The toggles had no confirmation before.
- `Extension.swift`: EvictHierarchy completes with a `nonEvictableChildren` error
  carrying our text when `hardLinked > 0`, after evicting everything else.
- The `--audit-links-domain-id` prototype hook is removed.

**Live, first try of the eviction message (2026-11-01): it failed.** The action
ran correctly (`evicted=1 failed=1 hardLinked=1`), but Finder showed "Couldn't
communicate with a helper application." The log says why: `[ERROR] Unsupported
error was Error Domain=org.liqui.kopiabrowser Code=31 "Can't evict this folder…"`.
The FileProvider framework rejects an error in a domain of our own and substitutes
its generic one.

**Second try, three forms, each with our text as `NSLocalizedDescriptionKey`:**

| Form | Finder showed |
| --- | --- |
| `NSCocoaErrorDomain`, `NSFileWriteUnknownError` | our text |
| `NSFileProviderErrorDomain`, `nonEvictableChildren` (-2006) | our text |
| `NSPOSIXErrorDomain`, `EMLINK` | "Couldn't communicate with a helper application." |

The user chose `nonEvictableChildren`: it's the framework's own error for this case.

Choices made:
- A check that can't read part of the tree does not pass: it reports what it could
  not read, and offers Cancel or Force Unmount.
- The report lists every name of each linked file, not only the ones that would be
  lost. The app can't see the extension's store, so it can't tell which name is
  stored. One name of each group survives in the repository.
- The repository switch removes every domain, so it has the same check: Cancel,
  **Loss Check and Switch**, **Force Switch**. It checks every domain, and names
  the domain in the report. Unit tests only; not tried live.
- Not covered: the `--remove-domain-id` and `--reset-domains` hooks.

## Live results (2026-11-01, `debugexercise`, a slice of `rjkroege@adaskin:/a`)

**The mechanism is confirmed, and narrower than first thought.** A new hard
link is lost only when its source inode is **clean** (already snapshotted) and
stays unchanged. fileproviderd then sends nothing, and the new name never
reaches the store, or fileproviderd's own item table.

| Case | What the extension received | Link afterwards | New name in snapshot? |
| --- | --- | --- | --- |
| `ln a c`, `a` clean | parent `modifyItem` only (`fields=128`) | stays, nlink 2 | **no** (`a`, `b`, `zz` only, 07:05:27) |
| `ln a b`, `a` dirty, then a snapshot | `createItem b`, 2 s after the snapshot | split | yes, one snapshot late |
| `ln f g`, then edit through `g` | `modifyItem f` (`fields=129`), then `createItem g` after a snapshot | split | yes, both with the new content |
| `ln d e`, then `rm d` | `modifyItem` rename of `d`'s item to `e` | nlink 1 | yes, as `e` |
| `ln ~/x $T/fromOutside` | `createItem` at once | split; outside name keeps the inode | yes |

**How the split happens (from fileproviderd's log, inferred).** When our
snapshot changes a dirty file's content version (`cver:local:1` to its hash),
fileproviderd moves the source name to a new inode (`a`: 329113025 to 329113212)
and only then reports the other name as a new item (`b` keeps 329113025). A clean
source has no version change to apply, so nothing triggers it. That matches the
original report, whose bare repository had been stored long before.

**fileproviderd does know the link count.** Its log and `fileproviderctl dump`
show `links:2` on the source's FS-side record. None of it reaches the extension.
This confirms "no indication" from our side, but the SDK's silence is not because
the daemon is unaware.

**A hard link does not survive in a mount.** Every case above that reported the
new name also split the inode. Whichever way fileproviderd sees a link, it ends
as two files. So your kopia finding is not the first place the structure is lost.

**`git clone`, `kopiadeclutter`, bare repository settled first:**

| Clone | Local files (objects) | Linked | Snapshot files (objects) |
| --- | --- | --- | --- |
| `linked` (plain path) | 1726 (317) | 317 | **1409 (0)** |
| `copied` (`--no-hardlinks`) | 1726 (317) | 0 | 1726 (317) |
| `viaurl` (`file://`) | 1412 (3) | 0 | 1412 (3) |

The links stayed after 5 minutes, and `stream reset: no` throughout.

**Other steps:**
- **6b, app audit: works.** `linkaudit done: … scoped=true entries=7 linked=2
  skippedDataless=0 failed=0`, with `a` and `c` named. No new entitlement, and no
  file coordination was needed. The UI can do this check.
- **11a, ordinary git writes: fine.** After a commit in `copied`, 320 of 320
  objects are in the snapshot, with no links and no `tmp_obj` left.
- **11b, ways to avoid links: all complete, no links.** Snapshot equals local for
  the `insteadOf` rule (1412), `git worktree` (1386), `jj git clone` (1482),
  `jj workspace add` (1389), including after a `jj commit`.
- **12, repair: works.** `cp -p f f.new && mv -f f.new f` on the 317 files: all
  in the next snapshot (1726 of 1726), `git fsck` exit 0, no links left.

- **How the split is triggered, from the log:** after our snapshot changes the
  version, fileproviderd runs `fetch-content(i3)`, downloading the file from us
  again, and swaps in that copy. That is the new inode.
- **5, eviction.**
  - Finder Remove Download on a linked file: "The file 'a' cannot be evicted."
    Nothing reaches our log.
  - Finder Remove Download on a directory: reports success and skips the linked
    file. `ev/plain` went dataless, `ev/s` stayed. The directory itself stays
    materialized (also seen on `sub`), so "the directory is not evictable" in
    iCloud is not what we see here.
  - Our **Evict Downloaded Files** on `ev`: `evictItem failed item=i13355
    domain=NSPOSIXErrorDomain code=31 hardLinked=true error=The file 's' has too
    many hardlinks and cannot be evicted.`, then `EvictHierarchy done: evicted=1
    skippedDirty=0 failed=1 hardLinked=1`. The answer to "Is this actually
    fired?" is yes, in that narrow case.
- **6, the extension can read the tree on macOS.** `hard-linked item=i13355 nlink=2
  path=…/hl116/ev/s`, from `lstat` through `getUserVisibleURL`.
- **8, linking a dataless file.** `ln` succeeds and fileproviderd fetches the source
  first (`fetchContents` for `dl`), giving a clean linked pair. `dl2` is not in the
  snapshot, so this is the losing case.
- **12b, unmount deletes linked names with no check.** `u`, `v` and an outside name
  `~/hl116-keep`, with link count 3 and `v` never stored. Unmount from the UI: only
the standard confirmation prompt appeared, saying nothing about links. Then
  `~/hl116-keep` has count 1, and the mount's directory is gone. No preserved copy
  was found. A name that was never stored and has no other copy is lost for good.
  Content survives only under a name the store knows.

- **9, dataless directories are skipped.** After the remount, `hl116` was
  `compressed,dataless`. `linkaudit` reported "1 dataless directories not listed"
  and the app hook ran with `entries=3 linked=0 skippedDataless=1 failed=0`. There
  was no `enumerator(for:`, and `hl116` stayed dataless. So an audit sees only
  what's materialized. That should be enough, since linking a dataless file
  materializes it (step 8) and eviction refuses linked files (step 5). A linked
  file inside a dataless directory was not seen, but not proven impossible.
- **After the remount, the loss on the live mount.** `ls` shows `a b dl u zz` but
  not `c`, `v` or `dl2`, and `ev` has `plain s` but not `s2`. `stream reset: no`.

**Correction to the earlier git answer:** the rule does not change what is stored.
`remote.origin.url` stays the plain path; `git remote get-url` only displays the
rewritten one. `git fetch` works.

## Acceptance criteria

- [x] The mechanism is confirmed or refuted, with the evidence written here
  ("Live results"): confirmed for a clean source, refuted for a dirty one.
- [x] The limit is documented (design.md Q5, runbook) with the
  `--no-hardlinks` advice and a way to find affected trees (`linkaudit`).
- [x] The user has chosen on remedy b: discarded.
- [x] The user has chosen on the UI warning: yes, see "Decisions".
- [x] The unmount dialog and the eviction message are checked live: the report
  listed the linked names, Cancel kept the domain mounted, Force Unmount and a
  clean check (`linked=0 failed=0`) unmounted, and Finder showed the eviction text.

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

