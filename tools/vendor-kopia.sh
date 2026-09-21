#!/bin/sh
# Replace the vendored kopia/ tree with the committed content of a branch/commit
# of an external kopia clone (the fork; it is the source of truth, never patch
# kopia/ here). See prompts/runbook.md §7.1.
#
#   tools/vendor-kopia.sh <path-to-kopia-clone> [ref]      (ref defaults to HEAD)
#   make vendor-kopia KOPIA_SRC=<path> [KOPIA_REF=<ref>]
#
# Only *committed* content of <ref> is used (git archive), so untracked or
# uncommitted files in the clone never leak in. The replace is an rsync of
# checksums, so files whose content is unchanged keep their mtime and the
# Makefile only rebuilds libkopiafp.a when something really changed.
# The script does not commit; it prints the commit message to use.

set -eu

die() { echo "vendor-kopia: $*" >&2; exit 1; }

[ $# -ge 1 ] && [ $# -le 2 ] || die "usage: $0 <path-to-kopia-clone> [ref]"
SRC=$1
REF=${2:-HEAD}

REPO=$(cd "$(dirname "$0")/.." && pwd)
DEST=$REPO/kopia

[ -d "$SRC" ] || die "no such directory: $SRC"
git -C "$SRC" rev-parse --git-dir >/dev/null 2>&1 || die "$SRC is not a git clone"
[ -f "$SRC/go.mod" ] && grep -q '^module github.com/kopia/kopia$' "$SRC/go.mod" \
	|| die "$SRC does not look like a kopia tree (go.mod module mismatch)"
COMMIT=$(git -C "$SRC" rev-parse --verify --quiet "$REF^{commit}") \
	|| die "ref '$REF' not found in $SRC"
[ -d "$DEST" ] || die "$DEST missing"

# Refuse to clobber uncommitted work in kopia/ here: the replace would silently
# discard it.
if [ -n "$(git -C "$REPO" status --porcelain -- kopia)" ]; then
	die "kopia/ has uncommitted changes in this repo; commit or discard them first"
fi


BRANCH=$(git -C "$SRC" branch --contains "$COMMIT" --format='%(refname:short)' | head -1)
DIRTY=$(git -C "$SRC" status --porcelain --untracked-files=no)
[ -z "$DIRTY" ] || echo "vendor-kopia: note: $SRC has uncommitted tracked changes; they are NOT vendored"

TMP=$(mktemp -d "${TMPDIR:-/tmp}/vendor-kopia.XXXXXX")
trap 'rm -rf "$TMP"' EXIT INT TERM
git -C "$SRC" archive --format=tar "$COMMIT" | tar -x -C "$TMP"

# -c: compare by checksum, no -t: an unchanged file is left alone (mtime included).
# itemize lines that differ only by the time flag are noise, not changes.
CHANGES=$(mktemp "${TMPDIR:-/tmp}/vendor-kopia-changes.XXXXXX")
trap 'rm -rf "$TMP" "$CHANGES"' EXIT INT TERM
rsync -rlc --delete --itemize-changes "$TMP/" "$DEST/" | grep -v '^\.[fdL]\.\.[tT]\.\.\.\. ' >"$CHANGES" || true
tail -n 40 "$CHANGES"
N=$(grep -c . "$CHANGES" || true)

SHORT=$(git -C "$SRC" rev-parse --short=8 "$COMMIT")
SUBJ=$(git -C "$SRC" log -1 --format=%s "$COMMIT")
echo
echo "vendor-kopia: $N path(s) changed; kopia/ now equals $SHORT (${BRANCH:-detached}) of $SRC"
[ "$N" -eq 0 ] || {
	echo "vendor-kopia: suggested commit message:"
	echo "  kopia: re-vendor from ${BRANCH:-$REF} ($SHORT: $SUBJ)"
	echo "vendor-kopia: next: 'make libkopiafp' (the Makefile now rebuilds it automatically) and 'cd gokopiafp && go test ./...'"
}
