# Overview
This is a browser for a [Kopia](https://github.com/kopia/kopia) repository using
Apple FileProvider framework. It permits mounting sub-trees of a repository in
both r/o and r/w modes. The r/w mode will push new snapshots to the
backing repository reflecting local edits.

See [prompts/design.md](prompts/design.md) for all gory details

The consequence: you get a deduplicated encrypted cloud storage scheme where
you can pick the backend provider from any backend that Kopia provides. This
is not yet a stand-alone project from Kopia: you'll still need to configure a repo
and snapshot something with the `kopia` command.

# Contributing
Patches are welcome with some caveats:

- Please don't send me AI-written patches. This is very vibey so no need to add more.
- Human rewrites of obvious slop is welcome but I'd encourage you to not waste
your time but make me do that.

Instead:

- Write issues like the ones in `prompts` and submit as PRs and I'll make the AI do them
if they seem sensible.
- Or file bugs in [GitHub Issues](https://github.com/rjkroege/kopiabrowser/issues).

# Installation and Use
Easiest way to get up and running:

- download latest [release](https://drive.google.com/file/d/1Nz1fRmyL8zmiDqfuat9AfyUXQS_gm1vI/view?usp=sharing)
- copy it to Applications. Should be signed etc.
- get a Kopia repository token from somewhere else.
- launch the KopiaBrowser
- get a token (i.e. `kopia repo status -st`) and put it in the UI (little icon in the top right of the window)
- mount a subtree

## Issues
To the best of my knowledge (and testing) (see the issues around *reconciliation*), FileProvider
has an *O(n)* runtime cost over the  *n* files in the (sub)tree. A mounted tree of 10k files
works great. A mounted tree of 6m was unusable. So mount disjoint subtrees of large
repositories. All changes to subtrees are (at least suppose to) end up in the same backing
domain.

## Read-only mounts beside a read/write one
Only r/w mounts commit, so only they have to be disjoint. Any r/o mount, a
live read-only one or an old snapshot opened with "Restore from…", can be
mounted beside a r/w mount of the same tree, even the exact same path.

That makes a handy before/after view. Let something (a build, a script, an
agent) run against the r/w mount and `diff -r` it against a r/o mount of the
same path while it works:

- against a "Restore from…" snapshot: everything changed since that snapshot.
- against a live r/o mount: what changed since the r/o mount last caught up
  with the latest snapshot. It checks for new snapshots every 15 minutes, so
  this is roughly the edits not yet committed plus up to 15 minutes of
  committed ones.

Note that the `diff` reads every file on both sides, which downloads them.

# Limitations

## Hard links don't work inside a mount

FileProvider does not support hard links, and Kopia cannot store them. A new
hard link to a file that is already in a snapshot is never reported to
KopiaBrowser, so that name is not stored, and **unmounting deletes it**. Other
hard links get split into two independent files. Nothing shows this in the mount.

The usual way to hit this is `git clone` from a local path, which hard-links
`.git/objects`. Inside a mount, use one of these:

```sh
git clone --no-hardlinks /path/to/repo dir
git clone file:///path/to/repo dir
```

To stop `git clone` hard-linking for every local clone on your Mac:

```sh
git config --global url."file:///".insteadOf "/"
```

`git worktree add` and `jj workspace add` make no hard links either.

The Unmount dialog's **Loss Check and Unmount** lists such files before anything
is lost. Details are in [prompts/116](prompts/116-hard-linked-files-never-reach-the-store.md).

## Move to Trash works only on downloaded items

Finder's **Move to Trash** puts an item in your own `~/.Trash`. A mount has no
trash of its own. macOS can't move an item out of a mount unless it is downloaded.
For an item that isn't downloaded, Finder shows "This item will be deleted
immediately" instead. Deleting it removes it from the mount, and the next
snapshot doesn't have it.

To keep a copy in the Trash, open or download the item first. You can always
recover a deleted item from an earlier snapshot with **Restore from…**. Details
are in [prompts/185](prompts/185-finder-move-to-trash-needs-allows-trashing.md).

## Bundles download and evict whole

A directory that Finder shows as a bundle (a UTM `.utm` virtual machine, an
`.app`, an `.rtfd`) is one item in a mount. Opening anything in it downloads
the whole bundle, disk images included, and **Remove Download** frees the whole
bundle. Whether a directory is a bundle depends on the apps installed on this
Mac: a `.utm` only counts as one when UTM is installed. That's decided when the
mount first sees the directory, so after installing such an app, remount to
pick it up. Details are in
[prompts/182](prompts/182-package-read-forces-full-download.md).

## Large files download in pieces of 32 MiB or more

Reading part of a large file downloads at least 32 MiB around what was read.
Reading further on downloads more as needed. Reading backwards, or into a gap
between parts already downloaded, downloads everything from there up to the
furthest part already downloaded. So a program that jumps around in a big file
(a disk image, a zip archive read from its end) can end up downloading most of
it. These are limits of macOS's file provider, not choices: a smaller or
out-of-order piece makes macOS refuse the file for good. Details are in
[prompts/187](prompts/187-partial-download-stuck-unreadable-after-evict.md).

The pieces of a partly downloaded file also stay in KopiaBrowser's cache, even
after **Remove Download**, and the cache's size limit doesn't apply to them.
The limit applies again once the file has been downloaded in full. They go
away when the file's content changes, or when you unmount the source.

A file that became unreadable this way on an older build ("Operation timed
out" on every read) stays unreadable until you unmount and remount its source.

## Upload problems show in the app, not in Finder

An edit in a mount is saved on this Mac first and uploaded to the repository
about 30 seconds later (5 minutes on cellular, a Personal Hotspot or Low Data
Mode). Until then Finder shows the file as not uploaded, and that is all Finder
ever shows: it doesn't say when an upload is waiting for the network or has
failed. KopiaBrowser shows that in its own window instead:

- With no network, it shows "No network connection available. Not uploading
  changes to the cloud." Changes stay on this Mac and upload about a minute
  after the network returns. Files not yet downloaded can't be opened
  meanwhile; Finder shows an error for them at once instead of waiting.
- If an upload fails while the network looks fine, the mount's row says
  "Failed. Re-trying every 30 minutes...": KopiaBrowser tries again 4 minutes
  later, then every 30 minutes until it works.
- If an upload is running but nothing has reached the repository for a while
  (a couple of minutes or more, depending on how fast uploads usually go),
  the row says "In-progress upload now very slow...". If it stays stuck for
  three times that long, the attempt counts as failed and is retried as
  above.
- Both of those have a "Stop trying for now?" button. After it, the row says
  "Not uploading": new edits stay on this Mac too, until you press "Try again
  now" or the Mac reports that the network came back after an outage.

Details are in [prompts/191](prompts/191-failed-debounce-snapshot-never-retried.md).

## Permissions and ownership

FileProvider carries only the owner's permission bits, and fileproviderd runs as
you.

- **Group and other bits don't show in a mount.** A file arriving from the
  repository shows only its owner bits: one stored as `0644` shows as `-rw-------`.
  The repository keeps `0644`. Eviction doesn't change this: the local file and its
  mode stay.
- **`chmod` narrows.** It stores the owner's bits and zeroes group and other, so
  `chmod 755` stores `0700` and `chmod 644` stores `0600`, whatever the local file
  shows. A `kopia restore` gets those modes. A `chmod` that doesn't change the owner's
  bits may not be noticed at all.
- **Don't `chown` files in a mount.** fileproviderd can't open a file you no longer
  own, so that file stops syncing, and Finder shows the problem, until you give it
  back.
- **`chgrp` isn't stored.** It's lost when you remount.

## Platform-specific: the quarantine exception

The FileProvider extension (`Provider.appex`) carries a sandbox exception,
`com.apple.security.temporary-exception.sbpl` = `(allow qtn-user)`, together
with `com.apple.security.files.user-selected.executable`, in
`app/Provider/Provider.entitlements`. Both are needed; either alone still
leaves the tag. Without it, the macOS sandbox tags every
file the extension creates with `com.apple.quarantine` and won't let it remove
the tag. Files inside a package (a `.app`, an old-style `.nib`) that come back
from the repository would then all be quarantined, and Gatekeeper would treat a
restored app as a download. Apple's iCloud Drive extension has the same
pair.

This only works for the macOS Developer ID build, and it needs separate handling
anywhere else:

- **iOS / iPadOS:** there's no `com.apple.quarantine` and no such exception.
  Drop it.
- **Mac App Store (hypothetical):** temporary exceptions, and raw sandbox rules
  in particular, are likely to be rejected in review. Ship without it and accept
  quarantined package contents, or find another way.
- **Building without a paid account** (below): untested with this exception.

Even with the exception, the extension can't *write* a quarantine, so a
quarantine stored on a file inside a package (for example one from Safari) is
not restored: the file comes back untagged. Details are in
[prompts/118](prompts/118-materialized-packages-keep-sandbox-quarantine.md).

# Building without a paid Apple Developer account

The project owner's builds use a paid Apple Developer Program account (team
`L3UL39T9CD`); the official release (Developer ID signed, notarized,
Keychain-backed) needs one. Anyone else can still build and run it from source
on their own Mac, with these differences:

- A free account ("Personal Team": Xcode > Settings > Accounts, sign in with an
  Apple ID) signs an Apple Development build for **that Mac only**. It cannot
  notarize or produce a Developer ID build, and the result will not run on
  other Macs.
- **Use your own team.** Replace `DEVELOPMENT_TEAM = L3UL39T9CD` in
  `app/KopiaBrowser.xcodeproj/project.pbxproj`, and the App Group string
  `L3UL39T9CD.org.liqui.kopiabrowser` in `app/KopiaBrowser/*.entitlements`,
  `app/Provider/*.entitlements`, `app/Shared/SharedConstants.swift` and
  `KeychainBackend.accessGroup` (`app/KopiaExtension/KeychainBackend.swift`).
  Bundle IDs (`org.liqui.*`) belong to another team and may need your own prefix.
- **Keychain-only storage (prompts/095).** The repository connection (storage
  credentials and password) lives only in the Keychain, shared between the app and
  the extension through the `keychain-access-groups` entitlement; there is no
  config file and no file fallback. So the app **needs that entitlement to hold any
  repository**. Try the default build (`make app`): whether a free Personal Team's
  provisioning profile carries `keychain-access-groups` is unverified. There is no
  build variant without it.
- Details and troubleshooting: `prompts/runbook.md` §8.1.

# License

GPLv3 (see `LICENSE`). The project builds against the
[kopia](https://github.com/kopia/kopia) fork `github.com/rjkroege/kopia`, used
as a Go module (`prompts/runbook.md` §7.1); kopia keeps its own Apache License
2.0.
