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
- **Keychain-only storage (prompts/095).** The repository connection (storage
  credentials and password) now lives only in the Keychain, shared between the app
  and the extension through the `keychain-access-groups` entitlement; there is no
  config file and no file fallback. So the app **needs that entitlement to hold any
  repository**. Try the default build first (`make app`): whether a free Personal
  Team's provisioning profile carries `keychain-access-groups` is unverified. A
  `make app KEYCHAIN=0` build (which drops the entitlement) still builds and signs
  but **cannot connect to a repository**; it exists only for signing experiments.
- Details and troubleshooting: `prompts/runbook.md` §8.1.
