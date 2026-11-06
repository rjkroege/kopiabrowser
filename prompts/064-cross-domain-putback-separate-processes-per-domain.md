---
id: 064
title: "Cross-domain put-back cannot work live: fileproviderd hosts each domain in its own OS process, so Manager.readWriteSibling's in-memory sibling lookup can never find the other domain's session"
status: done
priority: high
type: bug
created: 2026-08-27
updated: 2026-08-30
tags: [putback, cross-domain, ipc, fileproviderd, architecture, mangos, distributed-notifications, nsfileproviderservicing]
---

## Goal

Establish a real cross-process channel (or a different mechanism entirely)
for cross-domain `history.putback` (prompts/054 Task 4), because the
in-memory `Manager.sessions` sibling lookup it currently relies on
(`Manager.readWriteSibling`, `gokopiafp/session/putback.go:179`) can **never**
succeed against the live system: each domain's `Provider.appex` runs as a
**separate OS process**, each with its own independent Go runtime (the
c-archive is statically linked; `gokopiafp/ffi/ffi.go`'s `mgr =
session.NewManager()` is a package-level global, so a fresh process means a
fresh, empty `Manager`). A session opened by one domain's process is
invisible to every other domain's process, permanently — this is not a race,
a timing issue, or something the user can work around by "opening the domain
first."

## Context

Read `prompts/054-ondemand-readonly-snapshot-mount-replaces-snapshots-subtree.md`
Task item 4 (the original cross-domain put-back design, which assumed a
shared in-process `Manager`) and
`prompts/062-fix-putback-missing-path-hierarchy-and-sibling-not-open-error.md`
(whose live-verification session this issue was found during — 062's own two
fixes are correct and independently useful, but insufficient: they fixed how
the failure is *reported*, not the fact that the underlying condition this
issue describes is now the **permanent** state for cross-domain put-back, not
a rare edge case). Also read
`prompts/061-single-file-source-put-back-workaround.md` Task 4 in full — it
independently found the **app↔extension** half of this exact same class of
problem ("There is currently no IPC channel of any kind between the app
process and the extension process") but explicitly assumed the
**extension↔extension** case (two domains, both hosted by `Provider.appex`)
was fine: *"opPutBack's existing graft only works because both sides ... are
open in the same OS process (the extension (`Provider.appex`))"*. That
assumption is now disproven by direct live evidence below — 061's Task 4
should be read as the app-side instance of a problem that turns out to be
general, not specific to the app process.

## Live evidence (2026-08-27, during 062's build+reload+live-check session)

After a clean rebuild and reload (confirmed via `fileproviderctl dump`: no
stream reset on either domain, reconciliation counts unchanged), attempting
**Put Back** on a pinned "Archive @ Sep 28, 2024" domain (source
`rjkroege@adaskin:/a`) against its read-write sibling "Archive" (same
source, currently mounted and actively browsed in Finder) failed with
062's new, correctly-surfaced error code:

```
sibling-not-open: no open read-write domain for "rjkroege@adaskin:/a" — open it first
```

The extension log shows why — the two domains are two different processes:

```
extension init for domain 4821046E-BC37-496B-ACAA-5FF4D63EAA4D pid 90173   (Archive @ Sep 28, 2024 — pinned r/o)
extension init for domain 7D1896F0-503C-4C5C-B731-4005D4780EC6 pid 90172   (Archive — r/w)
...
[pid 90173] opened domain Archive @ Sep 28, 2024 at 01:36 handle 1 base c4b532a6c74b36b248f902c8069847f2
[pid 90173] performAction PutBack failed: sibling-not-open: no open read-write domain for "rjkroege@adaskin:/a" — open it first
```

`performAction PutBack` ran inside pid 90173's process. Its `Manager.sessions`
contains exactly one entry — the pinned session it just opened for itself.
The r/w Archive domain's session lives entirely inside pid 90172's separate
address space (confirmed independently opened and actively serving
`item(for:)` requests around the same timestamp) — `readWriteSibling`
(`putback.go:179-190`) iterates `m.sessions` under `m.mu`, which is *this
process's* map, and has no way to observe another process's state at all.
Go's tests never catch this because `TestPutBackGraftsWithoutMaterialization`
et al. call `NewManager()` once and open both the pinned and r/w sessions
against that single shared `Manager` in the same test process — a topology
the real system never has.

This means: **every** cross-domain put-back attempt against two independently
mounted domains will hit this failure, unconditionally, for as long as
fileproviderd keeps assigning each domain its own process (observed
consistently across every reload this session — never once did two domains
share a PID). 062's bug 1 (missing-hierarchy-not-signaled) could not be
live-verified this session as a direct consequence: `opPutBack` fails at the
`readWriteSibling` check (`putback.go:85-88`) before ever reaching
`tipDirForPath`, so the code path bug 1 fixed is currently unreachable in
production regardless of whether it's correct.

## Design decision (verified via throwaway prototype, 2026-08-27)

**Current recommendation: direction 7 — no new transport at all. Use the
App Group-backed domain list the app already maintains
(`DomainConfig`/`Shared.defaults`) as the mount table, and
`NSFileProviderManager.getService(named:for:)` (`NSFileProviderServicing`) —
a documented FileProvider-framework API, not a hand-rolled channel — for the
pinned domain's process to ask the r/w sibling's own process to perform the
graft.** This supersedes both direction 6 (DNC wake + disk mailbox) and
direction 5 (mangos bus), recorded earlier today as this issue's first two
candidates — both are kept in full below as fallbacks if direction 7's one
open question (whether `getService` works extension-to-extension, not just
app-to-extension, which is the only case Apple's own docs describe) doesn't
pan out. Recorded here per this issue's own requirement (Task, below) not to
let the mechanism get chosen mid-implementation a second time — now the
third time this session, each iteration narrowing the risk rather than
starting over: mangos → DNC → this.

### First candidate: mangos PUB/SUB bus over a Unix domain socket

Before committing to this, downloaded `go.nanomsg.org/mangos/v3@v3.4.2`
(module cache only — never added as a `gokopiafp` dependency yet) into a
throwaway module under the session scratchpad and built two small standalone
binaries, `pubproc` and `subproc`, using `protocol/pub`, `protocol/sub`, and
`transport/ipc` (mangos's Unix-domain-socket transport, dialed/listened as
`ipc:///path/to.sock`). Ran them as **three genuinely separate OS processes**
(`exec` from a shell, not goroutines in one process) — one publisher, two
subscribers — mirroring the actual production topology this issue is about:

```
pub pid=90645 sub1 pid=90647 sub2 pid=90648 (three distinct OS processes)
PUBPROC(pid 90645) listening on ipc:///tmp/mangos-spike-crossproc.sock
PUBPROC(pid 90645) sent message
SUBPROC(pid 90647) received: "hello-cross-process-pubsub"
SUBPROC(pid 90648) received: "hello-cross-process-pubsub"
srwxr-xr-x@ 1 rjkroege  wheel  0 Aug 27 16:10 /tmp/mangos-spike-crossproc.sock
```

The socket path is a real `AF_UNIX` socket special file (`srwx` mode, not a
regular file), and the single publish fanned out to both independently
`Dial`ed subscriber processes. **Confirmed: mangos v3 pub/sub over a Unix
domain socket works cross-process on this OS/Go toolchain
(go1.27.0 darwin/arm64).**

Also read (not narsil-indexed — this repo's `.mcp.json` scopes narsil-mcp to
`kopiabrowser` only, and `discover_repos`/`reindex` don't add a new ad hoc
repo path to a running server without editing that config and restarting it,
which felt like overkill for a go/no-go throwaway-prototype verification; read directly instead) the
relevant library source under the module cache:
- `protocol/sub/sub.go`: subscriptions are **byte-prefix filters** on the
  message body (`OptionSubscribe`, default subscribed-to-nothing — a SUB
  socket with no subscription blocks forever). This is directly useful:
  messages can be prefixed with a topic (e.g. `presence\x00`,
  `putback-req\x00<source>\x00`) and subscribers filter cheaply without
  decoding every message.
- `transport/connipc_posix.go`: framing is a plain length-prefixed message
  over `net.Conn` — no magic, no message-size assumptions beyond
  `OptionMaxRecvSize`.
- `transport/ipc/ipc_unix.go`: `Listen` uses plain `net.ListenUnix`, cleans
  up a stale socket file on `EADDRINUSE`/`EEXIST` (safe to restart a crashed
  listener at the same path), and does a **best-effort** `chmod`/`chown` via
  socket options — worth setting explicitly (0600) rather than relying on
  the creating process's default umask, matching how `CredentialStore.swift`
  already chmods its own App-Group-container secret file.

### Why pub/sub, and what it actually fixes

061's and this issue's real root cause isn't "no way to send bytes between
processes" — it's that **the only failing lookup, `Manager.readWriteSibling`
(`putback.go:182-193`), is a process-local map lookup with no cross-process
observability at all.** There is currently no way for the pinned domain's
process to even ask "which process, if any, currently holds source X open
read-write" — the very thing a broadcast presence protocol is for. This is
the sense in which the user's framing ("this seems like a pub-sub problem")
is correct and more precise than "we need some IPC": a request/response
primitive (XPC, a REQ/REP socket) still needs to know *who to send the
request to*, and today nothing tracks that across processes.

Proposed architecture:

1. **One shared bus socket**, e.g.
   `<AppGroupContainer>/ipc/putback-bus.sock`, alongside the existing
   `domains/`, `logs/`, `kopia/` directories in `SharedConstants.swift`
   (`app/Shared/SharedConstants.swift:49-82`) — the same container every
   domain process and the app process already read/write today (kopia
   config, per-domain bbolt stores, the extension/app stderr logs), so no
   new entitlement should be needed for the *file location* itself (see
   Concern 1 below for the *socket syscall* question, which is separate).
2. **Presence broadcast.** Each `Manager` (`gokopiafp/session/session.go`),
   on opening or closing a `Session`, publishes a small JSON message —
   `{domainID, source, readOnly, pid}` — on topic `presence`. Every process
   also subscribes to `presence` and maintains a local, in-memory map of
   "what every *other* process currently has open" — replacing
   `Manager.sessions`'s single-process view with a gossiped, eventually-consistent
   cross-process one. `readWriteSibling` becomes "look in this replicated
   map" instead of "look in this process's own map" — a small, mechanical
   change to `putback.go:182-193`, not a rewrite of the graft logic.
3. **Put-back request/reply, layered on the same bus with correlation IDs**
   (not a separate REQ/REP socket — see Concern 3 for why a second socket
   adds a discovery problem of its own). The pinned process publishes
   `putback-req` with `{reqID, destSource, dirPath, dirEntryJSON,
   requestingDomainID}`; every process subscribes to `putback-req` and
   **self-filters** by checking its own presence map for an open
   read-write session matching `destSource` — only the one process that
   actually holds that session proceeds. That process runs the existing
   tail of `opPutBack` (`putback.go:90-146`: `tipDirForPath`,
   `tipChildNames`, `st.Register`, `markItemsChanged`, `deb.schedule()`)
   **unchanged**, entirely against its own in-process store (this part
   already only ever touches `sib.*`, i.e. the local session — it was never
   the part that assumed shared memory). It then publishes `putback-reply`
   with `{reqID, item-or-error}`. The originating process's `opPutBack`
   handler (which today calls `readWriteSibling` synchronously) instead
   blocks on a channel keyed by `reqID`, with a timeout, until the reply
   arrives — `performAction` stays a normal synchronous call from Finder's
   point of view.

### Obvious concerns (direction 5 — mangos bus)

1. **Sandbox/entitlement risk — the single biggest open question, not yet
   verified.** The throwaway-prototype verification above ran as a plain unsandboxed CLI process. Both
   `Provider.appex` (per-domain) and the app already have
   `com.apple.security.application-groups` and read/write ordinary files in
   the shared container — but creating/binding an `AF_UNIX` socket is a
   different syscall class (`socket()`/`bind()`/`connect()`, not
   `open()`/`read()`/`write()`), and FileProvider extensions in particular
   run under an additional, stricter NSExtension sandbox profile. Nothing
   here confirms that profile permits raw Unix-domain-socket syscalls even
   inside an already-permitted directory. **This must be verified via a throwaway prototype directly
   inside a signed, sandboxed `Provider.appex` build (and the app process)
   before any further implementation work** — propose this as literally
   Task 1 of implementation, before wiring up presence/put-back logic.
2. **No natural long-lived listener ("keep it in the app container" answers
   *where*, not *who binds*).** PUB and SUB are asymmetric — something has
   to `Listen()` first. Neither the app (per 061, can be quit while domains
   stay mounted) nor any one domain's extension process (fileproviderd
   starts/stops these on its own schedule, per this issue's live evidence)
   is guaranteed to be running at any given moment. Needs an explicit
   retry-listen-else-dial election (whichever process starts first and
   finds the socket absent/stale binds `Listen`; every other process
   `Dial`s; a process that loses its listener because it was the one that
   exited needs the next process to notice and take over) — this is a real
   design piece, not a detail, and should be worked out and written down
   before coding, not discovered mid-implementation.
3. **No message durability.** mangos PUB/SUB has no store-and-forward: a
   message published while a subscriber isn't yet connected is simply lost,
   with no queue. If the destination domain's process isn't running yet
   (fileproviderd hasn't started it) when a `putback-req` goes out, it
   vanishes silently. The requesting side needs to wait for a `presence`
   sighting of the target source before publishing the request — and since
   nothing today can *cause* fileproviderd to launch a specific domain's
   extension process on demand, a request for a source with no process
   currently up may need to keep surfacing `sibling-not-open` (062's
   existing, correctly-surfaced error) rather than silently hanging, at
   least until/unless that separate problem is solved too.
4. **Socket file permissions.** Rely on an explicit `chmod 0600` (`ipc`'s
   chmod support, confirmed present in `ipc_unix.go`) rather than the
   creating process's default umask — matching `CredentialStore.swift`'s
   existing pattern for its own secret file in the same container.
5. **This fixes the transport, not the whole feature by itself.** `opPutBack`
   (`putback.go:46-147`) currently runs start-to-finish in one process. It
   needs to be split into a pinned-side half (resolve `DirEntry` + path,
   unchanged) and a request-handler half that runs inside the r/w process
   in response to an incoming bus message — a moderate refactor, not a
   rewrite, since the r/w-side code (`sib.*` calls) already only ever
   touched local state.

### Second candidate (later 2026-08-27): `NSDistributedNotificationCenter`

The user's follow-up proposal: use `NSDistributedNotificationCenter` (DNC)
instead of a hand-rolled bus. Every domain process registers observers on
launch; any process can post; the system's own always-running `distnoted`
broker fans it out. Verified via a throwaway prototype and researched before writing this up, same as
mangos was.

**Throwaway-prototype verification (unsandboxed).** Two small Swift command-line tools, `post` and
`observe`, run as two separate `exec`'d OS processes (pid 92772 posting,
pid 92770 observing) using `DistributedNotificationCenter.default()`
directly — no App Group, no entitlements, no sandbox at all:

```
observer pid=92770 poster pid=92772 (two distinct OS processes, both unsandboxed)
POSTER(pid 92772) posting...
POSTER(pid 92772) posted
OBSERVER(pid 92770) registered, waiting...
OBSERVER(pid 92770) received: [AnyHashable("hello"): cross-process-dnc]
```

**Confirmed: DNC cross-process delivery works in general** on this OS. But
unsandboxed is not the relevant environment — both `Provider.appex` and
`KopiaBrowser` carry `com.apple.security.app-sandbox = true`
(`app/Provider/Provider.entitlements:5-6`, `app/KopiaBrowser/KopiaBrowser.entitlements:5-6`),
with no distributed-notification-related entitlement present in either
file today. So the sandbox behavior is what actually matters, and could not
be fully confirmed by a plain CLI throwaway prototype the way mangos's could — DNC has
sandbox-specific restrictions that don't show up outside a sandbox at all.
Researched (web search, since this repo's narsil-mcp index has no
visibility into Apple's own docs or developer reports) rather than
guessed:

- **Named registration works under sandbox; global wildcard doesn't.**
  Objective-See's Patrick Wardle (a credible, specific, tested source —
  [Mojave's Sandbox is Leaky](https://objective-see.org/blog/blog_0x39.html))
  documents that a sandboxed app registering for *all* distributed
  notifications is explicitly blocked by the sandbox
  (`"*** attempt to register for all distributed notifications thwarted by
  sandboxing"`), but registering for a **specific, named** notification
  (his example: `com.apple.DownloadFileFinished`) is not blocked. This
  project's design would only ever use specific fixed names
  (`org.liqui.kopiabrowser.putback-req` etc.), never a wildcard, so this
  restriction doesn't apply to it.
- **`userInfo` is constrained even outside the sandbox.** Apple's own
  Cocoa Notifications guide
  ([Posting a Notification](https://developer.apple.com/library/archive/documentation/Cocoa/Conceptual/Notifications/Articles/Posting.html))
  states the notification object must be a string and `userInfo` "can
  contain only property list objects, such as `NSString` and `NSNumber`" —
  fine for small scalars, but the same page also states delivery is **not
  guaranteed even with `deliverImmediately:YES`**: a receiving process that
  is too busy to accept it gets nothing, no queue, no retry. This is the
  same non-durability property as mangos PUB/SUB (Concern 3 above), not an
  improvement — DNC does not make lost-in-flight messages safe.
- **Sandboxed *posting* may be further restricted to `userInfo == nil`.**
  Multiple independent developer reports converge on this claim — a
  MacRumors forum thread
  ([Inter-Process Communication and sandboxing](https://forums.macrumors.com/threads/inter-process-communication-and-sandboxing.1426795/))
  and several aggregated Stack-Overflow-style sources all state that when
  the *posting* process is sandboxed, `userInfo` must be `nil` (no
  dictionary payload at all), with the workaround of encoding a short
  string into the `object` parameter instead. **No primary Apple
  documentation confirming this was found** — treat it as a
  well-corroborated but not authoritative claim, to be confirmed by a real
  throwaway-prototype verification (see Concern 6 below), not taken on faith.

**Correcting the user's stated benefit.** "No need to track process
start/stop correctly" is right for exactly one of mangos's two problems:
DNC's broker (`distnoted`) is already always running, so there is no
listener-election problem to design (mangos Concern 2 above disappears
entirely — this is a real, valuable simplification). It does **not** remove
the other half: a notification posted while the destination domain's
process isn't running at all still isn't delivered to anyone (mangos
Concern 3's problem, restated above) — DNC has no mailbox of its own for a
not-currently-running observer. That gap still needs handling either way.

### Proposed architecture: direction 6 — DNC wake signal + disk mailbox payload (first fallback)

Given the likely (though not yet confirmed) `userInfo == nil` restriction
under sandbox, and DNC's lack of durability either way, the strongest use
of DNC isn't as a full pub/sub payload carrier — it's as a **push-based
low-latency trigger layered on top of direction 1's on-disk mailbox**,
rather than a replacement for it:

1. **Payload lives on disk**, in the App Group container, same as
   direction 1 originally proposed: a small per-request record (`reqID`,
   `destSource`, `dirPath`, `dirEntryJSON`, `requestingDomainID`, state
   `pending`/`applied`/`acknowledged`) under e.g.
   `<AppGroupContainer>/putback-mailbox/`. Durable and crash-safe by
   construction — a request survives either side's process restarting,
   unlike anything held only in a DNC message or a mangos socket buffer.
2. **DNC carries only a name and a short opaque string**, not the payload:
   post `org.liqui.kopiabrowser.putback-req` with `object` set to `reqID`
   (a UUID string — satisfies the "must be a string" constraint either
   way) and `userInfo` either omitted or holding nothing beyond `reqID` if
   a throwaway-prototype verification shows sandboxed `userInfo` isn't actually restricted to `nil`.
   Every process observes this specific name; on receipt, each checks its
   *own* local `Manager.sessions` for an open read-write session matching
   the mailbox record's `destSource` — no presence/gossip protocol needed
   at all (unlike direction 5's step 2): DNC's fan-out to every currently
   running process **is** the routing mechanism, and each process just
   answers "is this request mine?" from state it already has locally.
   Only the one process that owns the target session reads the mailbox
   record, runs the existing unchanged tail of `opPutBack`
   (`putback.go:90-146`), writes the result back into the same mailbox
   record, and posts `org.liqui.kopiabrowser.putback-reply` with `object`
   = the same `reqID`.
3. **The mailbox is still polled as a fallback**, on the existing 15-minute
   timer (design Q4) or a short dedicated one — so a destination process
   that isn't running yet when the DNC ping goes out (and therefore never
   sees it) still picks up the pending request the next time it starts and
   polls, rather than the request silently vanishing the way a pure DNC-
   or mangos-only design would drop it. This is a real improvement over
   both direction 1 alone (poll latency without a wake signal) and
   direction 5 alone (fast but with mangos's own delivery gap): normal
   case is DNC-fast, worst case degrades to direction 1's already-accepted
   poll latency instead of failing outright.
4. The originating process's `opPutBack` handler still blocks synchronously
   (channel keyed by `reqID`, timeout) waiting for either the DNC reply or
   its own poll of the mailbox record's state — same blocking-with-timeout
   shape as direction 5's step 3.

#### Obvious concerns (direction 6)

6. **Sandboxed-posting `userInfo` behavior is still unverified for this
   app specifically** — the corroborating sources above are developer
   reports, not Apple documentation. Needs a live throwaway-prototype verification inside a signed,
   sandboxed `Provider.appex` (and the app) before implementation, same
   requirement as mangos's Concern 1 — but a cheaper, lower-stakes one:
   direction 6's design already puts no meaningful payload on the DNC
   channel, so even a `userInfo == nil` restriction wouldn't force a
   redesign, only confirm the `object`-string-only approach was necessary
   rather than incidental.
7. **DNC is session-wide, not App-Group-scoped.** Unlike a Unix socket
   living inside a directory only App-Group-entitled processes can open,
   a *named* distributed notification (per the Objective-See finding
   above) can be posted or observed by *any* process running as the same
   macOS user — sandboxed or not, with no App Group membership required at
   all (the unsandboxed throwaway prototype above used two binaries with zero
   entitlements and it still worked). On a single-user dev machine this is
   low real-world risk, and direction 6's design already limits what
   crosses DNC to a notification name plus an opaque `reqID` string — no
   paths, no content, nothing an eavesdropper could act on beyond learning
   "a put-back happened around this time, correlation id X." Still worth
   naming explicitly rather than assuming App-Group-equivalent isolation;
   revisit if this every ships beyond a single-user dev context.
8. **Still no delivery to a not-yet-running destination process** — same
   underlying limitation as mangos Concern 3, mitigated (not eliminated)
   by the poll fallback in step 3 above rather than solved outright.

**Assessment (superseded by direction 7 below):** direction 6 eliminates
mangos's listener-election design problem (Concern 2) entirely by relying
on `distnoted`, and avoids the raw-`AF_UNIX`-under-a-stricter-NSExtension-
sandbox-profile question altogether — genuine improvements over direction 5.
But direction 7 (below), found afterward, does even better on both counts
using a documented FileProvider-framework API instead of either a hand-rolled
bus or a session-wide notification center, so it is recorded here as a
fallback rather than the active recommendation. If direction 7's own open
question rules it out, revisit direction 6 next (gate on Concern 6), then
direction 5 (Concern 1), then direction 1 alone.

### Third candidate (2026-08-27, later still): app-owned mount table + `NSFileProviderServicing`

The user's second follow-up proposal, in four parts: (1) the app already
writes a table of mounted domains to the App Group container, updated on
mount/unmount; (2) the extension consults that table and errors out if no
appropriate r/w domain is listed; (3) use `NSExtensionFileProviderActions`
to ask the r/w side for the put-back; (4) assume a domain's process exists
if the table says it's mounted, rather than independently verifying
liveness. Checked each part against the actual code and the actual
FileProvider API surface (Apple's docs — fetched directly, not guessed,
same discipline as the mangos/DNC research above) rather than taking the
shape of the proposal on faith:

- **Part 1 is already built, not a new feature.** `DomainModel.swift`'s
  `addDomain`/domain-removal code (`app/KopiaBrowser/DomainModel.swift:463-479`,
  `:440-456`, `:538`) calls `DomainConfig.saveAll(self.domains)`
  **inside the success completion handler of `NSFileProviderManager.add`/
  `.remove`** — so `DomainConfig.loadAll()` (backed by `Shared.defaults`,
  an App-Group-scoped `UserDefaults` suite,
  `app/Shared/SharedConstants.swift:42-55`) is already a synchronously
  updated, App-Group-shared record of exactly the domains currently
  registered with `fileproviderd`, not merely ever-configured ones. There is
  no new mount table to design or write — `DomainConfig` already is one, and
  the extension already reads it (see next point).
- **Part 2 is half-built.** `Extension.swift`'s `PutBack` case already calls
  `DomainConfig.loadAll().first(where: { $0.source == session.config.source
  && !$0.readOnly })` (`Extension.swift:469-471`) to find the sibling — but
  only *after* attempting the graft (`session.putBack`, line 460), purely to
  decide which domain's working set to signal once the graft already
  succeeded. The actual not-found error today still comes from Go's
  `Manager.readWriteSibling` (`putback.go:182-193`), the process-local map
  that is this issue's root cause. The fix: move this exact, already-written
  lookup *earlier*, before calling into Go at all, and error out immediately
  (`CodeSiblingNotOpen`, matching 062's existing UX) if it finds nothing —
  Go no longer needs to do this lookup itself once Swift owns it.
- **Part 3, corrected.** `NSExtensionFileProviderActions` (the Info.plist
  declaration `Provider/Info.plist:31-57` already uses for `PutBack`,
  `FetchNow`, `SnapshotNow`) is specifically the *Finder-facing* trigger
  mechanism — a menu item the system invokes `performAction` for. It has no
  documented way to be invoked process-to-process for an *arbitrary other*
  domain; that isn't what it's for. The actual FileProvider-framework
  mechanism for one process to ask a specific domain's extension to do
  something and get a typed reply is a **different, purpose-built API**:
  `NSFileProviderServicing` / `NSFileProviderManager.getService(named:for:)`.
  Confirmed from Apple's own documentation (fetched directly, not from
  secondary sources, unlike some of the DNC claims above):
  - `NSFileProviderManager.getService(named:for:completionHandler:)`
    ([Apple docs](https://developer.apple.com/documentation/fileprovider/nsfileprovidermanager/getservice(named:for:completionhandler:)))
    — `func getService(named: NSFileProviderServiceName, for itemIdentifier:
    NSFileProviderItemIdentifier, completionHandler: (NSFileProviderService?,
    Error?) -> Void)`, also available as `async throws`. Called the same way
    this codebase already calls `NSFileProviderManager(for: siblingDomain)`
    cross-domain today (`Extension.swift:472,475,491`) — same manager type,
    a different method.
  - The extension side implements the `NSFileProviderServicing` protocol's
    `supportedServiceSources(for itemIdentifier:completionHandler:)`
    (confirmed via web search corroborating multiple sources; protocol
    added macOS 11), returning one or more `NSFileProviderServiceSource`
    objects — each with a `serviceName` (e.g.
    `org.liqui.kopiabrowser.service.putback`) and a
    `makeListenerEndpoint() throws -> NSXPCListenerEndpoint`.
  - The calling side's `NSFileProviderService` (what `getService` hands
    back) exposes `getFileProviderConnection(completionHandler:)`, which
    returns an already-usable `NSXPCConnection` — no manual endpoint
    plumbing needed on the caller's side.
  - This is real request/response IPC (an actual reply block, not a
    fire-and-forget broadcast), it's part of the FileProvider framework's
    own sandbox-compatible IPC substrate (not a raw socket needing its own
    entitlement question, not `distnoted` needing a session-wide-visibility
    concern), and it has no plist-only/`userInfo == nil` payload restriction
    the way DNC does — arbitrary data travels as long as it's wrapped
    `NSSecureCoding`-compatible (in practice: send the JSON as `NSData`,
    same JSON already used for every other FFI op).
- **Part 4 is a reasonable assumption, and not even a new one for this
  codebase.** `Extension.swift` already calls
  `NSFileProviderManager(for: siblingDomain)?.signalEnumerator(...)`
  against a sibling domain from *within a different domain's own process*,
  live, today (that's literally how "signal the destination domain" already
  works post-graft) — i.e. this exact codebase already trusts fileproviderd
  to route a `NSFileProviderManager(for:)` call to the right domain's
  process (launching it on demand if needed) without first separately
  confirming that process is alive. Extending that same trust to
  `getService` is consistent with existing, already-live behavior, not a
  new leap — see Concern 1 below for the one respect in which it isn't
  fully proven yet.

### Proposed architecture (direction 7)

1. **Gate in Swift, using the mount table that already exists.** In
   `Extension.swift`'s `PutBack` case, before calling `session.putBack`,
   look up the sibling via the existing
   `DomainConfig.loadAll().first(where: ...)` expression (today at
   `Extension.swift:469-471`, moved earlier). No sibling → complete with the
   `CodeSiblingNotOpen`-equivalent error immediately; no Go call needed for
   this case at all.
2. **Split `opPutBack` at the process boundary**, instead of it doing
   sibling lookup and grafting together in one Go call
   (`putback.go:46-147`):
   - A new/renamed FFI op run in the **pinned** process resolves the item's
     `DirEntry` and relative path — the existing lines 54-83 of
     `opPutBack`, unchanged in substance — and returns `{dirPath,
     dirEntryJSON}` to Swift instead of calling `readWriteSibling` at all.
     `Manager.readWriteSibling` (`putback.go:182-193`) is deleted; nothing
     needs a process-local sibling map anymore.
   - A new FFI op, e.g. `history.putback.accept`, run in the **sibling's
     own** process against **its own already-open session** (found the
     ordinary way, via that process's own `self.session()` — no lookup
     needed, it's already the process that owns it) runs the existing,
     unchanged tail of `opPutBack` (lines 90-146: `tipDirForPath`,
     `tipChildNames`, `st.Register`, `markItemsChanged`, `deb.schedule()`).
3. **Swift carries the request across the process boundary via
   `getService`/XPC**, in the pinned process's `PutBack` handler: call
   `NSFileProviderManager(for: siblingDomain).getService(named:
   "org.liqui.kopiabrowser.service.putback", for: .rootContainer)`, obtain
   the `NSXPCConnection` via `getFileProviderConnection`, and invoke a
   small custom protocol method (e.g. `acceptPutBack(dirPath:
   dirEntryJSON: reply:)`) that on the sibling side runs the
   `history.putback.accept` FFI call above and replies with the resulting
   item or an error.
4. On success, the pinned process still signals the sibling's `.workingSet`
   (`Extension.swift:472-475`, unchanged) and completes `performAction`'s
   `completionHandler`, same as today.

**Implementation status (2026-08-27, same session):** written. Small
deviation from step 4 above, decided during implementation: the sibling's
own `.workingSet` signal moved into `PutBackReceiver.acceptPutBack`
(`PutBackService.swift`), which already runs inside the sibling's own
process — simpler than the pinned side reaching back across the same XPC
hop a second time just to ask for a signal it can now do itself. Everything
else matches this section as written. See Notes for the full file list and
what is/isn't verified yet.

#### Obvious concerns (direction 7)

1. **The one real open question: does `getService`/`NSFileProviderServicing`
   work extension-to-extension, not just app-to-extension?** Apple's own
   docs consistently describe `NSFileProviderService` as "a service
   providing custom communication between your app and File Provider
   extension" — every example and description found is phrased app↔extension,
   never extension↔extension. `NSFileProviderManager(for:)` itself is
   already proven to work extension-to-extension in this exact codebase
   (Part 4 above), which is a genuinely encouraging precedent, but
   `getService` specifically goes through `supportedServiceSources`
   resolution that hasn't been directly confirmed to accept a caller that
   is itself another sandboxed extension rather than the containing app.
   **This is the single item to verify via a throwaway prototype before implementation** — cheaper
   than mangos's raw-socket question and DNC's `userInfo` question, since
   it's a narrower, more specific yes/no on an already-mostly-proven
   pattern, but still a live, signed-target throwaway-prototype verification, not something provable
   from documentation alone. A forum thread found during research
   ([Using NSFileProviderService](https://developer.apple.com/forums/thread/707201))
   shows `getService` has had real, unresolved rough edges for at least
   one developer historically (an XPC connection error resolving the
   item), reinforcing that this wants a direct throwaway-prototype verification, not an assumption.
2. **NSXPC payload shape.** `NSXPCConnection`/`NSXPCInterface` need
   `@objc`-compatible, `NSSecureCoding` types across the wire — not a
   blocker (wrap the existing JSON payloads as `NSData`, decode on the
   other side, same pattern `KopiaFFI.swift` already uses for the C-ABI
   boundary), just a concrete implementation detail worth naming so it
   isn't rediscovered mid-implementation.
3. **Still a moderate refactor of `opPutBack`**, same as every other
   direction recorded in this issue — splitting resolve-side from
   accept-side is smaller than direction 5/6's versions of this same
   concern, since there's no separate presence/mailbox bookkeeping to
   build, but it isn't zero.

**Recommendation:** pursue direction 7 first — it introduces no new IPC
primitive at all (reuses `NSFileProviderManager(for:)`, already proven
cross-domain-live in this codebase, plus a documented, purpose-built
FileProvider-framework service-discovery API), needs no new persisted
mount-table format (`DomainConfig` already is one), has no DNC-style
payload/`userInfo` restriction, and has the narrowest, cheapest-to-verify-via-throwaway-prototype
open question of the three candidates recorded in this issue. Gate
implementation on Concern 1 (a live, signed-target throwaway-prototype verification of
`getService`/`supportedServiceSources` between two of this app's own
domains). If that verification fails, fall back to direction 6 (DNC wake + disk
mailbox, fully specified above) or direction 5 (mangos, independently
confirmed working cross-process, fully specified above).

## Task

Directions 061's Task 4 originally sketched (kept for reference — direction
7 above, app-owned mount table + `NSFileProviderServicing`, is now the
chosen one; direction 6 (DNC wake + disk mailbox, which itself subsumes
direction 1 below as its payload mechanism) is the first fallback;
direction 5 (mangos) is the second fallback; 2-4 below remain further
fallbacks if 7, 6, 5, and plain 1 all turn out blocked):

1. **Disk-based request/response handoff.** A dedicated bbolt bucket or small
   file under the App Group container that a put-back attempt writes a
   pending-graft record into; the target domain's own already-running
   session notices it the same way it already polls for other things
   (design Q4's 15-minute manifest-poll timer, or a dedicated faster poll
   just for this). Simplest to reason about (no new IPC primitive), but adds
   latency (a real put-back would need to wait for the target's next poll
   tick, or the poll interval needs shortening specifically for this) and a
   new persisted-request lifecycle (pending → applied → acknowledged →
   cleaned up, crash-safe).
2. **XPC between the two extension processes** (or between the app and
   whichever domain owns the destination, unifying with 061's app-triggered
   case). Lower latency, more "correct" for a request/response operation,
   but needs a registered XPC service both processes can discover and
   connect to reliably regardless of which domain happens to be running,
   and its own error-handling/retry story if the target isn't running yet.
   (Direction 7 above answers this with `NSFileProviderServicing`, the
   FileProvider framework's own purpose-built version of exactly this.)
3. **Investigate whether `NSFileProviderManager`/`NSFileProviderExtension`
   exposes any public, documented way to invoke a *different* domain's
   custom `NSFileProviderExtensionAction` programmatically** — if the
   system itself already round-trips action invocations through
   fileproviderd (which already knows about every domain and already
   brokers actions), that would let the *pinned* domain's process ask
   fileproviderd to invoke a "receive this graft" action on the *r/w*
   domain's own process, reusing each side's already-correct in-process
   store access instead of either side reaching across processes itself.
   (Now researched and answered directly, in the "Third candidate" section
   above: not via `NSExtensionFileProviderActions` itself, but via the
   sibling `NSFileProviderServicing`/`getService` mechanism — see direction
   7.)
4. **Fall back to materialize-then-graft**: abandon the zero-cost
   content-addressed graft property entirely for the cross-process case —
   read the content through normal `fetchContents`-equivalent means and
   `createItem` it into the destination as an ordinary dirty write (re-hash,
   re-upload on the next snapshot). Always correct, no new IPC, but silently
   drops the "no re-hash, no re-upload" guarantee `opPutBack` exists to
   provide and that `TestPutBackGraftsWithoutMaterialization` pins — would
   need that test's assertions (and this feature's whole value proposition)
   revisited if chosen.

Whichever direction is chosen, update:
- `prompts/054-...md`'s cross-domain-putback acceptance criterion to record
  this as the actual current blocker (not "waiting on 062" — 062 is done;
  this is bigger).
- `prompts/062-...md`'s still-open live-check/actionaudit acceptance boxes:
  they cannot be completed until this lands, since put-back cannot reach the
  code either of those boxes is meant to exercise.
- `prompts/061-...md`'s Task 4 Context, correcting the disproven "same OS
  process" assumption and pointing at this issue for the now-unified
  app↔extension **and** extension↔extension problem.

## Acceptance criteria

- [x] A design direction is chosen and recorded here (even a chosen
      "materialize-then-graft fallback" counts, if that's the call) —
      matching 061's own Task 4 requirement not to let this get discovered
      mid-implementation a second time. Chosen: an app-owned mount table
      (`DomainConfig`, already built) plus `NSFileProviderServicing` /
      `NSFileProviderManager.getService(named:for:)` for the cross-domain
      RPC itself (direction 7, see "Design decision" above), gated on a
      live throwaway-prototype verification confirming `getService` works extension-to-extension
      (Concern 1 of direction 7) as implementation's first step; DNC wake +
      disk mailbox (direction 6) and mangos PUB/SUB bus (direction 5, both
      independently verified via throwaway prototype and confirmed working in their own right)
      recorded as ordered fallbacks if that gate fails.
- [x] Cross-domain put-back between two live, independently-mounted domains
      (confirmed via `ps aux`/`fileproviderctl dump` showing distinct PIDs,
      the reproduction in this issue) succeeds end to end, live — not just
      in `go test`, which cannot exercise the process boundary at all.
      **Confirmed live 2026-08-28** against the same two domains this
      issue's own live evidence used (pinned `4821046E-...`, r/w
      `7D1896F0-...`, distinct PIDs both before and after the switch) —
      Put Back from the pinned domain works. Concern 1 (whether
      `getService`/`NSFileProviderServicing` works extension-to-extension)
      is resolved: it does.
- [x] `TestPutBackGraftsWithoutMaterialization` and friends
      (`gokopiafp/session/putback_test.go`) still pass — mechanically
      updated (each now calls `history.putback.resolve` then
      `history.putback.accept` via a `putBack(t, m, pinnedHandle, rwHandle,
      itemID)` test helper, instead of one `history.putback` call), but the
      graft mechanism itself (`opPutBackAccept`'s tail, formerly
      `opPutBack`'s) is untouched — direction 7 kept the mechanism, only
      split where it's invoked from. All pass (`go test ./session/... -run
      PutBack`, 2026-08-27).
- [x] 062's deferred live-check box is completed: closed 2026-08-28 by
      [[063-ui-for-cross-domain-putback-send-extension]]'s app-based Put
      Back, confirmed live end to end.
- [x] `cmd/actionaudit` acceptance box: **run 2026-08-28**, not clean (5
      missing, 3 unexplained) — but root-caused as a distinct bug (put-back
      grafts bypass the store's `modified` tracking via `Store.Register`
      reuse), filed as [[069-putback-graft-bypasses-modified-tracking]], not
      a reopening of this issue's own process-boundary fix. Stays open
      until 069 lands and a fresh run is clean. **2026-08-30: closed.** 069
      landed and was live-verified the same day: a real cross-domain
      put-back (through this issue's own direction-7 `getService`/XPC path)
      logged correctly and a `-source`-scoped `cmd/actionaudit` run came
      back 0 unexplained, 0 mismatch.
- [x] `prompts/054`'s cross-domain-putback acceptance criterion is finally
      closed, or explicitly re-scoped if the chosen direction changes what
      "cross-domain put-back" means (e.g. always-materialize). **Still
      open**, blocked on 069 for the same `cmd/actionaudit`-clean reason.
      **2026-08-30: closed** — see 054's own acceptance criteria, now
      checked.

## Notes

- Found live, not by any `go test` — same pattern as 062's own two bugs and
  054's original findings: the Go test suite's `NewManager()`-per-test-file
  topology structurally cannot catch a bug that only exists because
  production has *multiple* `Manager` instances. Worth a standing reminder
  (echoing 062's own Notes) that "go test ./... is green" has never been
  sufficient evidence for anything touching this feature.
- 061 already paid for discovering half of this (app↔extension) during its
  own investigation; this issue is the other half (extension↔extension),
  found independently during 062's live-check rather than during 061's
  design work. The two should likely converge on one shared mechanism
  (061's Notes already flag this as a possible follow-up once research
  lands) rather than each inventing its own — direction 7's
  `NSFileProviderServicing` mechanism is symmetric (it's just another
  `NSFileProviderManager(for:)` call plus a service lookup), so it would
  serve 061's app-triggered case and this issue's extension-to-extension
  case equally, the convergence 061 hoped for.
- Not a regression from 062's changes — `Manager.readWriteSibling` has
  looked like this since 054 first landed it (2026-08-26); 062 only made the
  failure mode legible enough (a distinct error code, this session's
  build/reload work to get it actually live) to notice it happens
  *unconditionally*, not intermittently.
- The mangos cross-process pub/sub throwaway-prototype verification (2026-08-27) lived entirely under
  the session scratchpad (a throwaway `go.mod`, never touching
  `gokopiafp/go.mod`) and was not committed — nothing to clean up in this
  repo. If direction 5 is ever needed after all, `go.nanomsg.org/mangos/v3`
  should be added as a real `gokopiafp` dependency at that point.
- The DNC throwaway-prototype verification (2026-08-27, same session) was two small Swift files
  compiled with plain `swiftc` under the session scratchpad, run
  unsandboxed — also not committed, nothing to clean up. It confirms DNC
  works cross-process in general, not that it works from inside this
  app's actual sandboxed targets.
- Direction 7's `NSFileProviderServicing`/`getService` details came from
  Apple's own documentation JSON endpoints, fetched directly (not from
  secondary aggregation) — a more solid citation basis than some of the DNC
  claims above, which relied on developer forum reports for the
  sandboxed-`userInfo` restriction specifically. Still, "documented" is not
  "verified for this codebase's extension-to-extension case" — Concern 1 of
  direction 7 remains the live-throwaway-prototype-verification gate.
- The direction 5 → direction 6 → direction 7 progression happened entirely
  within this one session, before any implementation work started on any
  of them — exactly the scenario this issue's own Task instruction ("don't
  let this get chosen mid-implementation a second time") was written to
  prevent. Recording all three fully, with the reasoning for each switch,
  rather than silently overwriting earlier sections, so a future reader
  doesn't have to re-derive why mangos and DNC were each passed over.
- **Direction 7 implemented (2026-08-27, same session).** Go:
  `gokopiafp/session/putback.go`'s `opPutBack` split into
  `opPutBackResolve` (pinned side) and `opPutBackAccept` (accept side, runs
  against its own session only); `Manager.readWriteSibling` and
  `CodeSiblingNotOpen` deleted (`session.go`) — the sibling lookup is
  Swift's job now. Dispatch: `history.putback` replaced by
  `history.putback.resolve` / `history.putback.accept` (`session.go`).
  Tests (`putback_test.go`, `interleaved_test.go`) mechanically updated to
  the two-call shape via a new `putBack`/`resolvePutBack` test-helper pair;
  `TestPutBackRejectsWrongSessionKind`'s old "solitary read-only session,
  no sibling" sub-case (a Go-level concept that no longer exists) replaced
  with the new, real, symmetric check that `opPutBackAccept` itself rejects
  a read-only session. `go build ./... && go vet ./... && go test ./...`
  all green.
  Swift: `DomainSession.putBack` replaced by `putBackResolve`/`putBackAccept`;
  new `app/KopiaExtension/PutBackService.swift` (`PutBackReceiver`,
  `PutBackListenerDelegate`, `PutBackServiceSource` — the
  `NSFileProviderServicing` implementation) added to
  `KopiaBrowser.xcodeproj` (hand-edited `project.pbxproj`, no
  fileSystemSynchronizedGroups in this project — `plutil -lint` clean
  afterward); `Extension.swift` gained `NSFileProviderServicing`
  conformance, `supportedServiceSources(for:completionHandler:)`, the
  `acceptPutBack` XPC-calling helper, and the Swift-side `DomainConfig`
  gate in the `PutBack` case; the dead `"sibling-not-open"` case removed
  from `mapError`; `SharedConstants.swift` gained
  `Shared.putBackServiceName`. `NSFileProviderServicing`/`NSFileProviderService`/
  `NSFileProviderServiceSource`'s exact signatures were read directly from
  the FileProvider.framework headers under the **iOS** SDK
  (`Xcode.app/.../iPhoneOS.sdk/.../FileProvider.framework/Headers/`,
  since macOS ships no textual headers for this framework, only a `.tbd`)
  — confirmed available on macOS 11+/13+ via the `FILEPROVIDER_API_AVAILABILITY_*`
  macros in `NSFileProviderDefines.h`, not guessed. `Extension.swift`'s two
  Swift-level tests that exercised `performAction PutBack` end-to-end were
  rewritten: `TestDomainHarness` deliberately never registers its domains
  with the real `fileproviderd` (own doc comment: "nothing here needs the
  domain to be added via `NSFileProviderManager`"), so `getService` has
  nothing real to reach in that harness — the old
  `testPerformActionPutBackOfUnchangedFile` would now just fail or hang to
  its 10s timeout, not exercise anything meaningful. Replaced with
  `testSupportedServiceSourcesReturnsPutBackService` (the service is
  advertised correctly), `testPutBackReceiverAcceptsGraftOfUnchangedFile`
  (drives `PutBackReceiver` directly, the same request/reply shape XPC
  would use, without a real `NSXPCConnection` — proves the graft logic),
  and `testPerformActionPutBackFailsCleanlyWithNoSibling` (the new
  Swift-side gate, fully testable without any FileProvider registration).
  **Not done this session, deliberately:** no `xcodebuild`/`make app` — the
  extension was live (pids 90172/90173, the same domains from this issue's
  own live evidence) when this was written, and rebuilding while it's
  running risks a full stream reset, not just a clean relaunch (check
  `ps aux | grep kopiabrowser` before any `make app`/`make release`).
  `swiftc -parse` (syntax-only, no linking, no risk) came back clean on
  every changed/new file, and every API call was checked against the real
  header signatures above, but
  **none of this Swift code has actually been compiled through Xcode, let
  alone linked, signed, or run** — that, plus the live
  extension-to-extension `getService` throwaway-prototype verification (Concern 1), are the two things
  still standing between this and the first acceptance criterion above.
- **Live switch + confirmation (2026-08-28).** `make app` (rebuilt
  `app/build/Debug`, confirming the new code compiles/links/signs clean —
  no errors) plus `xcodebuild build-for-testing -scheme KopiaBrowserTests`
  (refreshed the DerivedData copy actually serving the live domains, per
  the runbook's documented stale-build gotcha, confirmed via `ps aux`
  showing the running `Provider.appex` paths were DerivedData-rooted, not
  `app/build/Debug`). Quit KopiaBrowser gracefully (`osascript ... quit`,
  never `kill`) and relaunched with `--reload-domains`. `fileproviderctl
  dump` on both domains showed `stream reset: no` and unchanged
  reconciliation counts (51800/153) before and after; the extension log
  showed the old processes invalidated cleanly by `fileproviderd` itself
  ("client process (pid 1081) either cancelled the connection or exited"),
  not a crash. Confirmed via `strings` on the running
  `KopiaExtension.framework` binary that `PutBackReceiver`,
  `acceptPutBackWithDirPath:dirEntryJSON:reply:`, and
  `history.putback.resolve`/`.accept` are genuinely present in what's
  live. A 10-minute-interval reconciliation watch ran through the
  verification window (both domains flat/benign, no stream reset, no
  throttled `itemNotFound` growth). **The user then confirmed Put Back
  itself works, live, cross-domain, exactly as this issue set out to
  fix.**
- **2026-11-06 note, from [[124-subpath-slice-concurrent-commit-lost-update]]
  action C.** 124 proposes a single **writer** process, a launch agent
  that owns every r/w subdomain's store and does every commit (prototype
  pending, 124 action B). If it's built, it is the central broker this
  issue's directions 5 and 6 had to invent. A Put Back from any snapshot
  into any r/w subdomain, across kTLDs too, becomes a `Store.Graft` inside
  one process plus one commit. That replaces direction 7's
  extension-to-extension `getService` hop. The writer would still have to
  signal the target FP domain so fileproviderd re-enumerates it. A Finder
  drag between subdomains still materializes; a non-materializing copy
  stays an explicit action. Direction 7 remains the shipped mechanism
  until then. Terms: design.md §0.
