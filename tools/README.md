# tools/ — test repository tooling (prompts/design.md P0)

## Scripts

- `mkrepo.sh` — builds the kopia CLI from the `kopia/` subtree and creates a
  filesystem-backed test repository at `/tmp/kopiabrowser-testrepo` with a
  deterministic fixture tree and exactly **three snapshots**. Idempotent: if
  `.complete` exists it exits immediately; a partial build is wiped and redone.
- `rmrepo.sh` — deletes `/tmp/kopiabrowser-testrepo`. No global state involved.

## Test-repo layout

```
/tmp/kopiabrowser-testrepo/
  repo/            kopia repository (filesystem backend)
  config           kopia config file
  cache/           kopia cache
  logs/            kopia CLI logs
  source/          fixture tree (current state = as of snapshot 3)
  bin/kopia        kopia CLI built from the kopia fork module that `gokopiafp/go.mod` pins
  snapshots.json   `kopia snapshot list --json` output — manifest IDs for tests
  .complete        marker written last; presence ⇒ repo is fully built
```

Credentials & identity (all deterministic):

| What | Value |
|------|-------|
| Password | `test-password` (or `KOPIA_PASSWORD=test-password`) |
| Source (kopia SourceInfo) | `test@kopiabrowser:/tmp/kopiabrowser-testrepo/source` |
| Config flag | `--config-file=/tmp/kopiabrowser-testrepo/config` |

## Fixture tree (as of snapshot 1)

All binary content is deterministic (AES-CTR keystream keyed by a per-file
seed string — see `genbytes` in `mkrepo.sh`), so tests may assert on bytes.

```
source/
  README.txt                     small text
  empty.txt                      0 bytes
  link-to-readme -> README.txt   relative symlink
  media/
    bigasset.bin                 64 MiB   (ranged-read / partial-fetch tests)
    photo-01.jpg .. photo-30.jpg ~11–51 KiB each
  docs/
    report.pdf                   1 MiB
    notes/
      meeting-01.md .. meeting-10.md
      über-notes.txt             unicode filename
      日本語/ファイル.txt          unicode directory + filename
  code/
    src/file01.go .. file10.go   small text files
    build/artifact.bin           5 MiB
  meta/                          item metadata (prompts/112)
    xattr.txt                    xattr org.liqui.kopiabrowser.test
    tagged.txt                   Finder tag "Red" (com.apple.metadata:_kMDItemUserTags)
    run.sh                       mode 0755
    English.lproj/MainMenu.nib/  old-style nib bundle: classes/info/keyedobjects.nib,
                                 FinderInfo with kHasBundle on the .nib directory
```

63 files (64 after snapshot 3's additions), 3+ directory levels,
sizes 0 B – 64 MiB. The fork's default policy captures the xattrs, BSD flags
and birth time; `kopia ls -l -@` shows them.

## Snapshot history

Tests that need "what changed between manifests" rely on this table. Manifest
IDs are not stable across rebuilds — read them from `snapshots.json`
(ordered oldest→newest).

| Snapshot | Delta vs previous |
|----------|-------------------|
| 1 | initial fixture tree above |
| 2 | **edit A**: appended a line to `docs/notes/meeting-01.md`; added `code/src/newfeature.go`; deleted `media/photo-30.jpg` |
| 3 | **edit B**: renamed `docs/report.pdf` → `docs/report-final.pdf`; added `docs/archive/old.txt`; rewrote `media/photo-05.jpg` with different (still deterministic) content |

## How tests consume this

- Go tests (`gokopiafp`, P1+) call `tools/mkrepo.sh` in `TestMain` or skip
  with a clear message when `/tmp/kopiabrowser-testrepo/.complete` is absent.
- Open the repo with config `/tmp/kopiabrowser-testrepo/config` and password
  `test-password`; resolve manifests via `snapshots.json` or
  `snapshot.ListSnapshots` for source `test@kopiabrowser:/tmp/kopiabrowser-testrepo/source`.
- Ranged-read tests target `media/bigasset.bin` (64 MiB): read interior
  ranges and byte-compare against locally regenerated `genbytes` output or
  the on-disk fixture copy in `source/`.
- Manual extension debugging: point a FileProvider domain at this repo — no
  Storj needed. See `prompts/runbook.md` §3.
