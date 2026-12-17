---
id: 199
title: "CLI: run kopia backups regularly, with a command that installs the launchd job"
status: open
priority: medium
type: feature
created: 2026-12-17
updated: 2026-12-17
tags: [cli, backup, snapshot, launchd, scheduling]
related: [013, 095, 124, 126, 191, 198]
---

# Scheduled backups from the CLI

**Waiting for details from the user.** This file records the request and
the questions to settle. Don't start until "Details from the user" is
filled in.

## Goal

> **User (2026-12-17):** same cli: can run backups regularly. include a
> facility to install the launchd so that it runs regularly. details to be
> included in the issue later

The tool from 198 gains a command that takes a backup, and commands that
install and remove the launchd job that runs it on a schedule.

## Details from the user

<!-- To be added by the user. -->

## Context

- The app already runs one launch agent, KopiaWriter (124), from a plist
  in the app bundle registered with `SMAppService`. Such a plist is fixed
  at build time, so a schedule the user chooses probably needs a plist
  written to `~/Library/LaunchAgents` instead.
- The repository connection is in the Keychain (095). Reads can fail while
  the screen is locked or nobody is logged in (seen live 2026-09-04), and
  scheduled backups often run then.
- A read-write mount commits its own snapshots. A backup of the same
  source from this tool would be a second writer to it (126).
- This Mac already has a launch agent whose name suggests a kopia backup:
  `~/Library/LaunchAgents/com.zerowidth.launched.gounodkopia.plist`. Its
  contents weren't read for this issue.

## Questions to settle

1. What is backed up: which folders, and from which Macs?
2. How often, and what happens to runs missed while the Mac is asleep?
3. Does this replace the existing `gounodkopia` agent?
4. Same repository as the mounts, or another one?
5. Retention and ignore rules: kopia's policies in the repository, or the
   tool's own settings?
6. Must it run with the screen locked, or with nobody logged in? The
   second needs a LaunchDaemon and a different place for the credentials.
7. How are failures reported: log only, a notification, or in the app?
8. Does the tool run kopia maintenance too?
9. Should a source that is mounted read-write be refused?

## Task (provisional)

1. `backup`: take one snapshot of each configured folder, then exit.
2. `install`, `uninstall`, `status`: manage the launchd job. `install`
   shows the plist and schedule; running it twice is harmless.
3. Never run two backups at once.
4. Log each run, and make the last result visible in `status`.
5. Document setup and recovery in `runbook.md`.

## Acceptance criteria (provisional)

- After `install`, a backup runs on schedule with no terminal open, and
  still does after a reboot and login.
- `uninstall` leaves no job or plist behind.
- A failed run is reported and the next one still happens.
- The plist and logs contain no credentials.

## Notes

- Reading protected folders from a launchd job may need Full Disk Access
  for the tool. Check this early, as it affects how it is signed and
  installed.
- Develop against the test repository only, never the production one.
