# Tools

Edit X:gokopiafp/\+Errors: 1,$d
X:gokopiafp/.*\.go: w
make test

{go test -covermode=count -coverprofile=count.out ./...}
go tool cover -html=count.out


# Overview

See prompts/design.md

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
  `KeychainBackend.accessGroup` (`app/KopiaExtension/CredentialStore.swift`).
  Bundle IDs (`org.liqui.*`) belong to another team and may need your own prefix.
- **Build with `make app KEYCHAIN=0`.** This uses the `*.nokeychain.entitlements`
  files (no `keychain-access-groups`) and leaves out the Keychain code path, so
  the repository password stays in the `0600` file in the App Group container
  and does not sync through iCloud Keychain. (A build that has the Keychain code
  but lacks the entitlement also degrades to that file store, logging
  `keychain unavailable (-34018 …)`.) Whether a free account can sign the
  default entitlements is unverified; `KEYCHAIN=0` is the safe choice.
- Details, troubleshooting and the migration behaviour: `prompts/runbook.md` §8.1.
