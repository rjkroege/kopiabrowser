# Indexing and deduplication 
The total backing repo is large. I need to build some infrastructure to query
what's in the repo.

## Reading list

Read in this order before touching anything below:

1. **`design.md` §4, §5.1, §8** — domain/data model, the metadata store, and
   repository access/config/secrets. Establishes why there is deliberately
   **one** shared kopia config for every domain ("one repository at a
   time"), which is the root of issue 1.
2. **`runbook.md` §0** (build/enable, including the new restart procedure),
   **§1** (App Group container layout — `kopia/config`, `credentials/`,
   `domains/<id>/`), **§8** (pointing the tool at your own repository,
   including how to get a reconnection token via `kopia repository status
   -s -t`). §8 is exactly the recovery procedure used twice this session.

## Do Tasks

1. does the bolt db enumerate only materialized files and directories?

2. write me a point-form task  proposal of how to use the kopia
and existing golang code here to write a cli tool that can list the paths
that point at the same underlying file in the repo. put this summary in a
new doc cli-paths.md with appropriate prompt preamble.

3. write me a point-form task  proposal of 
listing the domain and path for each unique file found in the backing
repository. In particular, be able to list files only found in some
domains. Put this in a new doc cli-domain-list.md with appropriate prompt preamble.

4. Propose (insert inline here) how to update the Makefile target to put the
built cli tools into the release app bundle.

### Proposal: bundling `kopia-paths` into the release app

`cli-paths.md` (which now also covers what `cli-domain-list.md` originally
proposed — the two were merged into one tool/index/cache, see that doc) is a
plain Go executable — no cgo, no `c-archive`, no Swift linkage — so it builds
and packages independently of the `libkopiafp.a` step; it just imports the
same `gokopiafp` module for `OpenRepository`/`ReadDir`/`DecodeDirEntry`.
macOS app bundles conventionally place extra command-line helpers under
`Contents/Resources/` (visible, user-runnable via Terminal, not confused with
the app's own `Contents/MacOS/KopiaBrowser` executable or the appex/framework
that Xcode manages). Point-form plan:

1. **Source layout (as built)**: `gokopiafp/cmd/kopia-paths/main.go` —
   **not** `tools/cmd/kopia-paths` as originally sketched here. That path
   sits outside the module rooted at `gokopiafp/go.mod`, so `cd gokopiafp &&
   go build ./../tools/cmd/kopia-paths` doesn't build (Go modules can't
   reach outside their own root by relative path). `gokopiafp/cmd/kvdump`
   already established the real convention for standalone tools in this
   repo; `kopia-paths` follows it — an additional `main` package under
   `gokopiafp`'s existing `go.mod`, no new `replace` directive needed.
2. **New Makefile variables/targets**, modeled on the existing
   `$(BUILD)/libkopiafp.a` pattern:
   ```make
   CLITOOLS := kopia-paths

   .PHONY: clitools
   clitools: $(addprefix $(BUILD)/bin/,$(CLITOOLS))

   $(BUILD)/bin/%: gokopiafp/cmd/%/main.go $(wildcard gokopiafp/*.go gokopiafp/*/*.go)
   	mkdir -p $(BUILD)/bin
   	cd gokopiafp && $(GOFLAGS) go build -o ../$(BUILD)/bin/$* ./cmd/$*
   ```
   Plain `go build`, not `-buildmode=c-archive` — these are standalone
   binaries, not linked into Swift. `$(GOFLAGS)` (already `GOOS=darwin
   GOARCH=arm64`, matching Q11's arm64-only target) is reused as-is so the
   tools match the app's architecture.
3. **Copy into the bundle as a post-link step**, not an Xcode "Copy Files"
   build phase — keeps the tools out of the `.xcodeproj` entirely, consistent
   with how `make` already drives `libkopiafp.a` ahead of `xcodebuild` rather
   than teaching Xcode about Go. Extend the existing `app` and `release`
   targets:
   ```make
   app: $(BUILD)/libkopiafp.a clitools
   	cd app && xcodebuild -project KopiaBrowser.xcodeproj \
   		-target KopiaBrowser -configuration Debug build
   	mkdir -p app/build/Debug/KopiaBrowser.app/Contents/Resources/bin
   	cp $(BUILD)/bin/* app/build/Debug/KopiaBrowser.app/Contents/Resources/bin/

   release:
   	rm -f $(BUILD)/libkopiafp.a
   	$(MAKE) $(BUILD)/libkopiafp.a KFPTAGS=release GOEXTRA='-trimpath -ldflags "-s -w"'
   	$(MAKE) clitools GOEXTRA='-trimpath -ldflags "-s -w"'
   	cd app && xcodebuild -project KopiaBrowser.xcodeproj \
   		-target KopiaBrowser -configuration Release build
   	mkdir -p app/build/Release/KopiaBrowser.app/Contents/Resources/bin
   	cp $(BUILD)/bin/* app/build/Release/KopiaBrowser.app/Contents/Resources/bin/
   ```
   `release`'s existing `rm -f $(BUILD)/libkopiafp.a` forces a fresh archive
   because flags alone don't invalidate the file-mtime rule (see the comment
   already on that target); the same reasoning applies to `clitools`, so
   `release` passes `GOEXTRA` through to strip/trim the CLI binaries too
   (worth confirming `-trimpath -ldflags "-s -w"` is harmless for a plain
   `go build`, not just `c-archive` — it is, both are standard `go build`
   flags).
4. **Signing**: dev/ad-hoc `xcodebuild` signing of the `.app` target does not
   automatically re-sign loose files dropped into `Contents/Resources/`
   afterward. For local/dev use this is fine (Gatekeeper doesn't block
   directly-invoked Terminal binaries the way it blocks double-clicked
   unsigned apps), but if `KopiaBrowser.app` is ever notarized/distributed,
   add a codesign step for each tool (`codesign --sign "$(CODE_SIGN_IDENTITY)"
   ...`) after the copy, before the bundle's own signature is sealed —
   otherwise `codesign --verify` on the whole bundle fails on the unsigned
   loose binaries. Flag as a follow-up, not needed for the current
   dev/Debug workflow.
5. **`runbook.md` update** (required alongside this Makefile change, per the
   design.md §11 preamble convention this repo already follows): document
   under §0 that `Contents/Resources/bin/kopia-paths` ships with the app,
   and give the one-line invocation example (`open
   .../Contents/Resources/bin/kopia-paths --config ...` won't work since
   it's a CLI, so: `"$APPDIR/Contents/Resources/bin/kopia-paths" --config
   ...`).
6. **`clean` update**: `$(BUILD)/bin` is already removed by the existing
   `rm -rf $(BUILD)` in `clean`; no change needed there.
