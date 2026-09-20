# KopiaBrowser build (prompts/design.md P3). Targets darwin/arm64 only (Q11).
#
#   make libkopiafp   — build build/libkopiafp.a + build/libkopiafp.h
#   make smoke        — build + run the FFI smoke test against the P0 repo
#   make test         — run the Go test suites
#   make test-cover   — build the P0 fixture repo, then run the Go test suites
#                       with coverage recorded to gokopiafp/count.out
#   make cover        — test-cover, then open the coverage report in a browser
#   make test-swift   — run the Swift (KopiaExtension) unit tests
#   make test-swift-cover — test-swift with coverage; prints an xccov report
#                       and leaves build/swift-tests.xcresult for inspection
#   make test-swift-html — test-swift-cover, then render + open an HTML
#                       coverage report (needs fullcoverage, see
#                       https://github.com/Shadester/fullcoverage)
#   make test-swift-app  — run the KopiaBrowser (app-target) unit tests
#                       (DomainModel token decode/import-gating logic),
#                       hosted in the app per prompts/026-swift-test-coverage-70-percent.md §5
#   make release      — optimized release build: Go archive with the
#                       release backends (KFPTAGS=release) built
#                       -trimpath/stripped, linked into an Xcode Release
#                       configuration app. See prompts/012-release-build-make-target.md for the
#                       graceful switch-over procedure from a running Debug
#                       build.
#   make clean

GOMODCACHE ?= /Users/rjkroege/.go-mod
BUILD      := build
GOFLAGS    := GOMODCACHE=$(GOMODCACHE) CGO_ENABLED=1 GOOS=darwin GOARCH=arm64

# Storage backends. Dev builds register the lean set (gokopiafp/backends.go);
# release builds add the cloud-SDK backends via `KFPTAGS=release` (see
# gokopiafp/backends_release.go). Example: make app KFPTAGS=release
KFPTAGS    ?=
TAGFLAG    := $(if $(KFPTAGS),-tags $(KFPTAGS),)

# Extra go-build flags layered on for `make release`: -trimpath drops
# build-machine absolute paths from the binary (reproducibility), -ldflags
# "-s -w" strips the symbol table and DWARF debug info (smaller archive, no
# use to us at runtime — crashes are diagnosed from unified logging/stats,
# not a debugger attached to the extension). Empty for normal dev builds, so
# `make app`/`make libkopiafp` keep full symbols for lldb.
GOEXTRA     ?=

.PHONY: vendor-kopia release-preflight check-entitlements quit-app libkopiafp smoke test test-cover cover test-swift test-swift-cover test-swift-html test-swift-app app release clean

# Every xcodebuild invocation writes its products to app/build/<Config>, for
# targets AND schemes. Without SYMROOT, `xcodebuild -scheme ... test` uses
# ~/Library/Developer/Xcode/DerivedData, giving a second, competing registered
# copy of the same bundle IDs (see runbook.md "stale build" gotcha).
XCSYMROOT := SYMROOT=$(CURDIR)/app/build

# Everything in XCSYMROOT except SYMROOT: `xcodebuild archive` fails
# ("BuildProductsPath ... no such file") when SYMROOT is overridden, and its
# products live inside the .xcarchive anyway.
XCCOMMON :=

# KEYCHAIN=0 builds without the keychain-access-groups entitlement and without
# the KEYCHAIN_SHARING code path, for builders who lack a paid Apple Developer
# account (the repository password then stays in the 0600 App Group file, as
# before prompts/013). Default 1. See README.md.
KEYCHAIN ?= 1
ifeq ($(KEYCHAIN),0)
XCSYMROOT += ENTITLEMENTS_SUFFIX=.nokeychain KEYCHAIN_CONDITION=
XCCOMMON += ENTITLEMENTS_SUFFIX=.nokeychain KEYCHAIN_CONDITION=
endif

# keychain-access-groups (prompts/013) is a restricted entitlement: Xcode must
# create/refresh a provisioning profile for it, which xcodebuild only does
# with -allowProvisioningUpdates (needs the Apple ID signed in to Xcode).
XCSYMROOT += -allowProvisioningUpdates
XCCOMMON += -allowProvisioningUpdates

# Revision stamping (prompts/013 item 1). REV is `git describe` — a 12-char
# hash today, `v1.2-3-gabc...` once tags exist, with -dirty for an unclean tree.
# BUILDNUM is the monotonic commit count (CFBundleVersion). Both go into all
# three bundles' Info.plists (KopiaGitRevision) and, via -X, the Go archive.
REV      := $(shell git describe --always --dirty --abbrev=12)
BUILDNUM := $(shell git rev-list --count HEAD)
XCREV    := MARKETING_VERSION=1.0 CURRENT_PROJECT_VERSION=$(BUILDNUM) KOPIA_GIT_REVISION=$(REV)

# Every xcodebuild gets the stamp, Debug and test builds included. Debug and
# Release share bundle IDs and are both registered with LaunchServices; if a
# Release carried a higher CFBundleVersion than the Debug being run, adding a
# domain failed with "a new version of the application is already installed".
XCSYMROOT += $(XCREV)
XCCOMMON += $(XCREV)

# Release signing (prompts/013 item 1). Default: Developer ID + notarization,
# the only build that runs on other Macs. `make release SIGN=dev` is the local,
# NON-distributable build (Apple Development signing, no notarization);
# NOTARIZE=0 skips just the (minutes-long) notarization.
SIGN           ?= devid
NOTARIZE       ?= 1
NOTARY_PROFILE ?= kopiabrowser-notary
ifeq ($(SIGN),dev)
override NOTARIZE := 0
endif
DIST        := dist
RELEASES    := releases
DMG         := $(RELEASES)/KopiaBrowser-$(REV).dmg
RELEASE_APP := $(if $(filter dev,$(SIGN)),app/build/Release/KopiaBrowser.app,$(DIST)/export/KopiaBrowser.app)

# The entitlements variants are generated from the two base files
# (tools/gen-entitlements.sh); fail if a committed variant is stale.
check-entitlements:
	@./tools/gen-entitlements.sh --check

# Quit the running app and refuse to build under a live Provider.appex.
# A prerequisite of everything that writes app/build.
quit-app:
	@./tools/quit-app.sh

# Build the macOS app (and its appex + framework). The archive must exist
# first; Xcode links it out of build/.
app: quit-app $(BUILD)/libkopiafp.a
	cd app && xcodebuild -project KopiaBrowser.xcodeproj \
		-target KopiaBrowser -configuration Debug $(XCSYMROOT) build

libkopiafp: $(BUILD)/libkopiafp.a

# The archive is built from gokopiafp AND the vendored kopia/ (replace directive in
# gokopiafp/go.mod), so a change to either must rebuild it. Depend on every non-test
# file of both trees, not just *.go: go.mod/go.sum, //go:embed assets (html, txt) and
# cgo/asm sources all change the archive. Over-approximating (docs, scripts) only
# costs a spurious rebuild. vendor-kopia.sh replaces kopia/ with checksum-based rsync,
# so an unchanged file keeps its mtime and causes no rebuild.
GO_SRCS := $(shell find gokopiafp kopia -type f -not -name '*_test.go' -not -name '*.md' \
	-not -path '*/testdata/*' -not -path 'kopia/site/*' -not -path 'kopia/.git*')

# Re-vendor kopia/ from a committed ref of an external kopia clone (runbook §7.1):
#   make vendor-kopia KOPIA_SRC=~/tools/_builds/kopia KOPIA_REF=localisms
vendor-kopia:
	@test -n "$(KOPIA_SRC)" || { echo "usage: make vendor-kopia KOPIA_SRC=<clone> [KOPIA_REF=<ref>]"; exit 2; }
	./tools/vendor-kopia.sh "$(KOPIA_SRC)" $(KOPIA_REF)

$(BUILD)/libkopiafp.a: $(GO_SRCS)
	mkdir -p $(BUILD)
	cd gokopiafp && $(GOFLAGS) go build -buildmode=c-archive $(TAGFLAG) $(GOEXTRA) \
		-o ../$(BUILD)/libkopiafp.a ./ffi

# Optimized release build (prompts/012-release-build-make-target.md). Debug and Release Xcode
# configurations both link the *same* build/libkopiafp.a
# (LIBRARY_SEARCH_PATHS in project.pbxproj isn't per-config), so this always
# forces a fresh archive build with the release flags — the plain file-mtime
# rule above would otherwise skip a rebuild that only changes flags, not
# sources. Bundle IDs and the App Group container are identical to Debug;
# only KFPTAGS (storage backends) and Go/Swift optimization level differ.
release: release-preflight quit-app
	@echo "release: building revision $(REV) (build $(BUILDNUM)), SIGN=$(SIGN) NOTARIZE=$(NOTARIZE)"
	rm -f $(BUILD)/libkopiafp.a
	$(MAKE) $(BUILD)/libkopiafp.a KFPTAGS=release GOEXTRA='-trimpath -ldflags "-s -w -X main.revision=$(REV)"'
ifeq ($(SIGN),dev)
	cd app && xcodebuild -project KopiaBrowser.xcodeproj \
		-target KopiaBrowser -configuration Release $(XCSYMROOT) build
else
	rm -rf $(DIST)/KopiaBrowser.xcarchive $(DIST)/export
	cd app && xcodebuild archive -project KopiaBrowser.xcodeproj -scheme KopiaBrowser \
		-configuration Release -archivePath ../$(DIST)/KopiaBrowser.xcarchive \
		$(XCCOMMON)
	cd app && xcodebuild -exportArchive -archivePath ../$(DIST)/KopiaBrowser.xcarchive \
		-exportPath ../$(DIST)/export -exportOptionsPlist ../tools/ExportOptions.plist \
		-allowProvisioningUpdates
endif
	./tools/package-release.sh "$(RELEASE_APP)" "$(DMG)" "$(SIGN)" "$(NOTARIZE)" "$(NOTARY_PROFILE)"
	@echo "release: built revision $(REV) -> $(DMG)"

release-preflight:
	@SIGN=$(SIGN) NOTARIZE=$(NOTARIZE) NOTARY_PROFILE=$(NOTARY_PROFILE) ./tools/release-preflight.sh

# The smoke test (prompts/design.md P3 acceptance): drive the C ABI end to end
# against the P0 test repository. Run tools/mkrepo.sh first.
$(BUILD)/ffismoke: $(BUILD)/libkopiafp.a tools/ffismoke/main.swift
	xcrun swiftc -O -o $(BUILD)/ffismoke tools/ffismoke/main.swift \
		-import-objc-header $(BUILD)/libkopiafp.h \
		$(BUILD)/libkopiafp.a \
		-framework CoreFoundation -framework Security -lresolv

smoke: $(BUILD)/ffismoke
	$(BUILD)/ffismoke

test:
	cd gokopiafp && GOMODCACHE=$(GOMODCACHE) go test ./...

# The fixture-backed session tests skip themselves when the P0 test repo
# (/tmp/kopiabrowser-testrepo) is missing, e.g. after a reboot clears /tmp —
# rebuild it first so coverage reflects the full suite, not just the
# fixture-free tests.
test-cover: tools/mkrepo.sh
	./tools/mkrepo.sh
	cd gokopiafp && GOMODCACHE=$(GOMODCACHE) go test ./... -coverprofile=count.out

cover: test-cover
	cd gokopiafp && go tool cover -html=count.out

# Swift-side unit tests (KopiaExtension logic — e.g. eviction-safety
# invariants in Item). Needs the FFI archive since the framework links it.
test-swift: check-entitlements quit-app $(BUILD)/libkopiafp.a
	cd app && xcodebuild test -project KopiaBrowser.xcodeproj \
		-scheme KopiaExtensionTests -configuration Debug $(XCSYMROOT) \
		-destination 'platform=macOS,arch=arm64'

# Same run, instrumented for coverage. xcodebuild refuses to write into an
# existing result bundle, so clear last run's first. The bundle is left in
# place afterward (open it, or run `xcrun xccov view --report --files-for-target
# KopiaExtension ...`) for line-by-line inspection beyond the summary below.
test-swift-cover: check-entitlements quit-app $(BUILD)/libkopiafp.a
	rm -rf $(BUILD)/swift-tests.xcresult
	cd app && xcodebuild test -project KopiaBrowser.xcodeproj \
		-scheme KopiaExtensionTests -configuration Debug $(XCSYMROOT) \
		-destination 'platform=macOS,arch=arm64' \
		-enableCodeCoverage YES \
		-resultBundlePath ../$(BUILD)/swift-tests.xcresult
	xcrun xccov view --report $(BUILD)/swift-tests.xcresult

# xccov has no HTML output of its own (unlike `go tool cover -html`); render
# one with fullcoverage (https://github.com/Shadester/fullcoverage) and open it.
test-swift-html: test-swift-cover
	fullcoverage --output $(BUILD)/swift-coverage-html \
		--title "KopiaBrowser Swift coverage" --open \
		$(BUILD)/swift-tests.xcresult

# App-target unit tests (DomainModel: token decode, import gating, the
# switch-confirmation state machine — prompts/026-swift-test-coverage-70-percent.md §5). Hosted
# in KopiaBrowser.app (TEST_HOST/BUNDLE_LOADER), so this briefly launches it.
test-swift-app: check-entitlements quit-app $(BUILD)/libkopiafp.a
	cd app && xcodebuild test -project KopiaBrowser.xcodeproj \
		-scheme KopiaBrowserTests -configuration Debug $(XCSYMROOT) \
		-destination 'platform=macOS,arch=arm64'

clean:
	rm -rf $(BUILD)
	rm -f gokopiafp/count.out
	./tools/rmrepo.sh
