# KopiaBrowser build (design.md P3). Targets darwin/arm64 only (Q11).
#
#   make libkopiafp   — build build/libkopiafp.a + build/libkopiafp.h
#   make smoke        — build + run the FFI smoke test against the P0 repo
#   make test         — run the Go test suites
#   make test-swift   — run the Swift (KopiaExtension) unit tests
#   make clean

GOMODCACHE ?= /Users/rjkroege/.go-mod
BUILD      := build
GOFLAGS    := GOMODCACHE=$(GOMODCACHE) CGO_ENABLED=1 GOOS=darwin GOARCH=arm64

# Storage backends. Dev builds register the lean set (gokopiafp/backends.go);
# release builds add the cloud-SDK backends via `KFPTAGS=release` (see
# gokopiafp/backends_release.go). Example: make app KFPTAGS=release
KFPTAGS    ?=
TAGFLAG    := $(if $(KFPTAGS),-tags $(KFPTAGS),)

.PHONY: libkopiafp smoke test test-swift app clean

# Build the macOS app (and its appex + framework). The archive must exist
# first; Xcode links it out of build/.
app: $(BUILD)/libkopiafp.a
	cd app && xcodebuild -project KopiaBrowser.xcodeproj \
		-target KopiaBrowser -configuration Debug build

libkopiafp: $(BUILD)/libkopiafp.a

$(BUILD)/libkopiafp.a: $(wildcard gokopiafp/*.go gokopiafp/*/*.go gokopiafp/go.mod)
	mkdir -p $(BUILD)
	cd gokopiafp && $(GOFLAGS) go build -buildmode=c-archive $(TAGFLAG) \
		-o ../$(BUILD)/libkopiafp.a ./ffi

# The smoke test (design.md P3 acceptance): drive the C ABI end to end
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

# Swift-side unit tests (KopiaExtension logic — e.g. eviction-safety
# invariants in Item). Needs the FFI archive since the framework links it.
test-swift: $(BUILD)/libkopiafp.a
	cd app && xcodebuild test -project KopiaBrowser.xcodeproj \
		-scheme KopiaExtensionTests -configuration Debug \
		-destination 'platform=macOS,arch=arm64'

clean:
	rm -rf $(BUILD)
