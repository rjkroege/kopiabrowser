#!/bin/bash
# prompts/124 B1 prototype: compile kbwriter, sign it, embed it in the VM
# Debug build of KopiaBrowser.app as an SMAppService launch agent, and
# re-sign the app. Run after `make vm-build`, then `NOBUILD=1 make vm-deploy`.
# Throwaway: nothing here is part of a product target.
set -euo pipefail
cd "$(dirname "$0")/../.."
APP=build/vm/Debug/KopiaBrowser.app
OUT=build/vm/proto124
[ -d "$APP" ] || { echo "no $APP; run make vm-build first" >&2; exit 1; }
[ -f build/libkopiafp.a ] || { echo "no build/libkopiafp.a" >&2; exit 1; }
mkdir -p "$OUT"

IDENTITY=$(codesign -dvv "$APP" 2>&1 | sed -n 's/^Authority=\(Apple Development:.*\)$/\1/p' | head -1)
[ -n "$IDENTITY" ] || { echo "can't find the app's signing identity" >&2; exit 1; }
echo "== swiftc kbwriter (signing as $IDENTITY) =="
xcrun swiftc -O -target arm64-apple-macos14 \
  -I app/CKopiaFP -L build -lkopiafp -lresolv -framework CoreFoundation -framework Security \
  -framework FileProvider \
  -Xlinker -sectcreate -Xlinker __TEXT -Xlinker __info_plist -Xlinker tools/proto124/kbwriter/Info.plist \
  -o "$OUT/kbwriter" tools/proto124/kbwriter/main.swift
codesign -f -s "$IDENTITY" -o runtime --identifier org.liqui.kopiabrowser.writer \
  --entitlements tools/proto124/kbwriter/kbwriter.entitlements "$OUT/kbwriter"

echo "== embed in $APP =="
cp "$OUT/kbwriter" "$APP/Contents/MacOS/kbwriter"
mkdir -p "$APP/Contents/Library/LaunchAgents"
cp tools/proto124/kbwriter/org.liqui.kopiabrowser.writer.plist "$APP/Contents/Library/LaunchAgents/"

echo "== re-sign the app (keeps its entitlements and identifier) =="
codesign -f -s "$IDENTITY" --preserve-metadata=identifier,entitlements,flags,runtime "$APP"
codesign --verify --deep --strict "$APP" && echo "signature ok"
