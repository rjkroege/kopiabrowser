---
id: 095
title: "Sync the whole repository (storage config + password) through iCloud Keychain, not just the password"
status: done
priority: medium
type: feature
created: 2026-09-20
updated: 2026-09-20
tags: [credentialstore, keychain, icloud, security, release]
---

## Status update, 2026-09-20 (added by Claude — the text below is the original proposal with the user's annotations, kept as the record)

**Implemented and verified.** The repository connection (kopia `storage` section including
the cloud credentials, plus the kopia password) is one JSON Keychain record, synced through
iCloud Keychain by default. There is no kopia config file and no credentials file on disk:
the app and the extension read the record and hand the Go side an in-memory `config`, and
the vendored kopia opens the repository from it ([[096-kopia-open-repository-from-memory]]).
A notarized Developer-ID `.dmg` on the macOS VM (26.6.2, iCloud signed in) picked the
repository up from iCloud Keychain with no token pasted and no file copied (user-reported).

Commits: `32e468db` (RepositoryStore + provider policy), `aebe29c3` (the cutover),
`1d0bb6b9` (docs: runbook §8.1, design §8), `c617294b` (old CredentialStore removed),
`ba3468c9` (dead `KEYCHAIN=0` variant removed); kopia side in 096 (`1933c1c8` re-vendor).

How the decisions above landed:

- **Q1, Q3 (whole repository, no plaintext file):** done as decided.
- **Q1's device-only `AfterFirstUnlockThisDeviceOnly` item for OAuth-style tokens:** *not
  built.* Reading kopia showed it never writes refreshed credentials back to a config (they
  are minted and refreshed in memory), and the production `cdnread` config sets only
  static keys. The first version supports only `cdnread` and plain S3 with static keys
  (`RepositoryPolicy`); a role, session-token, web-identity or path-valued config is
  refused with a message that names the field, never a value. The device-only item is
  future work, if a provider ever needs it (096 records the classification findings).
- **Q2:** JSON `{version, storage, password}`. **Q4:** one toggle (toolbar key menu).
- **Q5:** on a new Mac the app reads the Keychain at launch and announces once that it
  found and re-established the repository; the connect dialog also has a "Reconnect from
  iCloud Keychain" button beside "enter token". It attaches the repository **only** — mounts
  stay manual, so the cost of a new device is predictable.
- **Q7:** moot — with no config file there is nothing to disagree with the item.
- **Q8:** the Keychain account is the constant `repository` (service
  `org.liqui.kopiabrowser.repository`); it no longer encodes a path or a user name.
- **Q9:** done before the VM step. **Q10:** one repository, permanently.
- **Migration:** none. The token was wiped (`--reset-repository`) and re-pasted.
- **hostname / username:** not in the record; they default per device (revisit when needed).

Not done / still open: the scripted `tools/vm/` tooling is optional (013); the screen-lock
test (`tools/lock-credential-test.sh`) was not re-run against the new item (same
`AfterFirstUnlock` class); whether a free Personal-Team profile can carry
`keychain-access-groups` is unverified, and the app now has no fallback without it; the
kopia change (branch `in-memory-config` in `~/tools/_builds/kopia`) is left uncommitted for
the user's review.

## Status of this document

- A **proposal for the user to read and annotate**.
- Nothing here is implemented.
- Every question that needs a decision is numbered Q1..Q10 in "Decisions needed"
- Rob's notes go at the bottom and Claude will not overwrite
- Follows [[013-release-target-keychain-icloud-auth]]

## Summary

- Today only the repository *password* is stored in the iCloud Keychain
- The repository's *storage configuration* — including the cloud
credentials — stays in a plaintext file in the per-device App Group container
- Consequently: a second Mac cannot mount anything without the rest of the kopia connection token transferred by other means

Proposal: 

- make **one synced Keychain item hold everything needed to reconnect**
(`{repo connection credentials, kopia password}`)
- On a new Mac: a newly installed KopiaBrowser will find all necessary reconnection
state from the iCloud Keychain.

NB: rjk explicitly elided the "regenerate file to the app container" concept.

## Why the current design does what it does (facts)

- **Not a Keychain limitation.** A generic-password item holds arbitrary bytes.
  The production config is **733 bytes** (measured 2026-09-20).

- **An unmade decision.** 013 Task B.1 said: "only the repository *password*
  travels via Keychain sync — the kopia *config* stays in the App Group
  container" and marked it "(needs the user)". It was never put to the user, and
  it was built as written.
	- rjk failed to note the implications of this decision

- **Historical reason for a file.** The extension opens the repository through a
  kopia *config file path* over the FFI, and the file carries a machine-specific
  `caching/cacheDirectory`. That explains a local file; it does not explain why
  the parameters should not also live in the Keychain.

## What keys are  actually in the config

- `/caching/{cacheDirectory,maxCacheSize,maxMetadataCacheSize}`
- `/storage/type` 
- `/storage/config/{accessKeyID, secretAccessKey,
sessionToken, roleARN, roleEndpoint, roleRegion, sessionName, duration, bucket,
region, endpoint, cdnURL}`.

So the file holds **cloud storage credentials** (`accessKeyID`,
`secretAccessKey`, `sessionToken`) that are at least as sensitive as the
repository password, in a plaintext `0600` file. "The password is in the
Keychain" therefore describes the weaker of the two secrets.

The token the user pastes is `{"version":"1","storage":{...},"password":"..."}`
(base64url; `DomainModel.decodeToken`, `DomainModel.swift:276`). The import path
`writeConfigAndPassword(config:password:)` (`:322`) already turns that into the
on-disk config, rewriting `cacheDirectory` to the local container path and
defaulting the cache sizes. So `{storage, password}` is precisely the portable
content, and the code that materialises it already exists.

## Two further problems with the current Keychain item

1. **The account name is a machine path.** `CredentialStore` is keyed by the
   config file's absolute path
   (`/Users/<name>/Library/Group Containers/…/kopia/config`). 

	- I don't understand. The kopia account details are *entirely* specified in the token
	- you mean the keychain store's "key" encodes the username?
	- if so, remove that. an iCloud keychain entry is only available if the apple id matches
	between the devices so the keychain "key" for KopiaBrowser doesn't need the
	user's name.

2. **The desired outcome** "Sign in to iCloud on Mac B, then mount"
   cannot succeed today without importing the token

## Proposal

### The item

One Keychain item, fixed and path-independent:

- service `org.liqui.kopiabrowser.repository`, account `default` (Q8)
- data: UTF-8 JSON `{"version":1,"storage":{…},"password":"…"}` (Q2)
- `kSecAttrAccessible = AfterFirstUnlock` (readable while the screen is locked —
  the motivating outage), `kSecUseDataProtectionKeychain`, same access group as
  today, synchronizable per the existing toggle (default on) (Q4)

### Source of truth and reconcile at launch

The Keychain item is authoritative; the config file is a derived cache.

No. Do not write a file from the Keychain state. pass into kopia implementation directly.
Extension can read keychain too (we verified this somewhere)

| config file | Keychain item | action at app launch |
|---|---|---|
| present | present, equivalent | nothing |
| absent | present | **reconstitute** the file via `writeConfigAndPassword` (Q5: silently, or after a one-click confirmation?) |
| present | absent | **capture**: build the item from the file + existing password item (this is the migration for today's installs) |
| present | present, different | Q7: item wins? file wins? prompt? |
| absent | absent | today's behaviour: show "Pick Backing Repository" |

Only the app runs reconcile. The extension is not launched until the app has
created a domain, so on a new Mac the app always gets there first; the extension
keeps treating a missing config as `notAuthenticated` (unchanged).

- What does "only the app runs reconile" mean?

### Migration for this Mac (already migrated once)

Today: config file + a password item under the path-derived account. First
launch of the new build: capture → new item; read the old password item as a
fallback for one release; then delete it. The config file stays.

- we have not "deployed". just wipe the keychain and file state and I'll re-paste the token.

### Toggle and deletion

The existing "Sync password via iCloud Keychain" toggle covers the whole item
(rename it — the label must say it now carries the storage credentials).
Turning sync off still means delete-and-re-add, and **deleting a synchronizable
item also deletes it on the other Macs**; the confirmation text must say so
(it already does for the password).

## Security posture — what changes, honestly

- **On-disk exposure does not improve.** kopia needs the config file, so the
  storage credentials stay in plaintext there (`0600`, App Group container).
  The gain is portability, not at-rest protection. Improving it would need the
  Go side to open a repository from an in-memory config instead of a file path;
  not investigated (Q3).

	- you will do this. the goal is to improve security.

- **iCloud now carries the cloud credentials.** A compromised Apple ID (without
  Advanced Data Protection) previously exposed the repository password; it would
  now also expose bucket access. The blast radius grows — this is the main cost
  and needs an explicit yes (Q1).

	- iCloud keychain is encrypted.
	- compromised Apple ID is not a problem that needs to be considered

- **Expiring credentials (unknown).** `sessionToken`, `roleARN`, `duration`
  suggest role-based, possibly short-lived credentials. I have not checked whether
  kopia refreshes them itself and rewrites the config. If it does, the synced
  copy goes stale unless the item is rewritten too; if the credentials are
  static, no issue (Q6).

	- some data is for oauth etc. these are device-bound background secrets
	- these should be encoded separately into a `AfterFirstUnlockThisDeviceOnly` keychain

## Alternatives considered

- **A. Status quo (password only).** Cheapest; second Mac needs the token.
  Rejected because it leaves the sync feature undemonstrable and the more
  powerful secret out of the Keychain.
- **B. Whole-repository JSON item (this proposal).**
	- your name is awful
- **C. Store the raw kopia token string.** Simplest reconstitution (feed it to
  `importTokenRepoOnly`), but today's installs have no token to capture — they
  would need `kopia repository status -st` re-run by hand. B captures from
  existing state.
- **D. Keychain only, no plaintext file at all.** Best security; needs the Go
  FFI to accept config in memory. Larger, investigative work; a possible
  follow-up, not a prerequisite.
	- just call this "sensible iCloud Keychain token sharing"
	- this is mandatory.
- **E. Sync the config another way (iCloud Drive / CloudKit).** More machinery,
  weaker protection than the Keychain. Rejected.

## Decisions needed

Recommended default in brackets.

- **Q1.** Is syncing the storage credentials (not just the password) through
  iCloud Keychain acceptable at all? [yes, default-on, same toggle]
	- yes. the connection credentials go in iCloud Keychain
	- the oauth tokens go in `AfterFirstUnlockThisDeviceOnly` KeyChain
- **Q2.** JSON `{storage,password}` or the raw token string? [JSON — see C above]
	- JSON
- **Q3.** Accept the plaintext config file on disk for now, and treat
  in-memory config over the FFI (Alternative D) as a separate later issue?
  [accept for now]
	- you will do D
	- no plaintext config file
- **Q4.** One toggle for the whole item, or separate switches for password and
  storage credentials? [one toggle; two would be a confusing half-state]
	- one toggle
- **Q5.** On a new Mac, reconstitute silently, or show "Found a repository in
  iCloud Keychain — use it?" [a one-click confirmation; still zero typing, but the
  app never mounts a repository the user did not see]
	- iff there is a iCloud keychain, KopiaBrowser should indicate that it has
	found a pre-existing iCloud KopiaBrowser connection and has restablished
	this connection.
- **Q6.** Should I first find out whether kopia refreshes role credentials, before
  committing to sync them? [yes, a short investigation first]
	- yes. use narsil skill to observe where Kopia writes to the config file
- **Q7.** When the file and the item disagree, which wins? [the item, after a
  confirmation]
	- yes.
- **Q8.** Fixed account name `default`, given the app hosts exactly one
  repository at a time? [yes]
	- why is an "account name" needed?
- **Q9.** Sequence: do this before the VM tooling (013 item 2), so the VM
  becomes the first honest test of it? [before]
	- yes. before
- **Q10.** Is "the app hosts one repository at a time" a permanent assumption?
  If not, the item needs a per-repository identifier.
	- it is a permanent assumption. one repo at a time.

## Test plan

- **Unit (fakes):** the reconcile table above, every row; capture/reconstitute;
  old-account fallback; JSON round trip; a corrupt item is ignored, never
  overwrites the file.
- **Hosted, real Keychain** (throwaway service, never synchronizable, as in
  013): write, read, rewrite, the migration path from the old item.
- **Cross-Mac, manual and honest:** on a second Mac (or the macOS VM if iCloud
  works in it — unproven, the guest is currently not signed in), sign in with the
  same Apple ID and iCloud Keychain, install the Developer-ID `.dmg`, launch, and
  mount **with no token pasted and no file copied**. Success proves the sync,
  because nothing else can supply the repository parameters. Negative control:
  the same Mac before iCloud Keychain has delivered the item shows the connect
  sheet.
- **Screen-lock:** reuse `tools/lock-credential-test.sh` unchanged; the new item
  has the same protection class.

## Effort and touch points

Moderate. `CredentialStore` (new repository-level API beside the password one),
`DomainModel` (capture on import; reconcile at launch; the confirmation UI),
`SharedConstants`, the sync toggle's wording, the runbook §8.1 and design §8
text, and tests. The extension's read path changes from
`CredentialStore.password(account: configURL.path)` to the new item (with the old
account as a fallback for one release).

## Not known / not verified

- Whether kopia refreshes role credentials (Q6).
- Whether iCloud sign-in and iCloud Keychain sync work in a VZ guest (the guest
  is signed out; the 013 plan already flagged this as unproven).
- The practical size ceiling for synced Keychain items; 733 bytes is far below
  anything that should matter, but this has not been tried with a larger config.

## Acceptance criteria

To be set after the questions are answered. At minimum: on a second Mac with only
iCloud Keychain delivered, launching the release build mounts the repository
without any pasted token or copied file; the existing production install
migrates without re-entering anything; turning sync off keeps this Mac working
and says plainly what it does to the other Macs.

---

## User commentary

<!-- Reserved for the user's own notes/comments on this issue. -->
