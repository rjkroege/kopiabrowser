# Goal: Useful queries and ergonomics in kopia-paths

## Prompt preamble

> Repo: `/Users/rjkroege/tools/kopiabrowser`. Use `ugrep` for code search. For
> all Go commands set `GOMODCACHE=/Users/rjkroege/.go-mod`. The kopia library
> lives in the `kopia/` git subtree (branch lineage `better-storj`); never
> modify `fruitbasket-example/`; any change under `kopia/` must be its own
> commit, separate from commits touching the rest of the tree. Read `design.md`
> §4, §5.1, §8, `runbook.md` §0, §1, §8, and `kopia-repo-backed-index.md`
> first. `runbook.md` §1's **"one repository at a time"** matters here: a
> `DomainConfig` records only a *source*, and every domain shares the single
> imported `kopia/config` — so "domain" in this tool means **kopia snapshot
> source** (`user@host:/path`), which a `DomainConfig` maps 1:1 to, not a
> separate repository. `kopia-repo-backed-index.md` is the precedent for the
> incremental-reindex trick this tool reuses (unchanged directory ObjectID ⇒
> skip re-walk of that subtree). This tool is standalone read-only tooling
> (like `tools/kvdump.go`), never part of the FileProvider extension: it opens
> the repository directly via `gokopiafp.OpenRepository` and never touches
> `store.bbolt` or `store/prefetch/`. If your change adds or moves a log,
> store, or debugging tool, update `runbook.md` in the same change.

Then read document cli-paths.md

## 1. kopia-paths report duplicates
This report is too big. I can't handle the scale. Change as follows:

- need a `--all` flag for all duplicates anywhere in the repository
- but by default, limit the report to duplicates within the source/prefix
- support both inferred and specified prefix and source.


## 2. kopia-paths teiichi
The `ls` command doesn't currently answer the questions that I want to resolve.

My actual goal is to be able to resolve the following question:  given files inside
a live mount, is there another copy *in the right place*. *In the right place* in
the live mount is a fuzzy concept. I think the best way to resolve this is:

- a cli option `--canon` that takes a prefix either absolute or w.r.t. the mount point.
This prefix defines the canonical place for the file(s).
The command reports for each file argument its location w.r.t. prefix as in:

```
filename	path w.r.t. prefix
...
```

With the -v, --invert-match option, the command should only print arguments
*not* in the canonical place.

## 3. kopia-paths ls needs to tell me *where* the files are with a -w option. E.g.

```
; kopia-paths ls -w
sortme/from-gounod/funpics/tumblr_m97w2mh7qs1qzax1xo1_500.png   146490 bytes
	place 1
	place 2
	place 3
	...
```

If all the files in the inferred prefix are in all places, list the places only once. As in:

```
files-list section
---
all found in:
	place 1
	place 2
	...
```

## 3. collapse the output
kopia-paths ls -w doesn't collapse the output as I'd intended. change as follows:

- starting with all files
- for each subgroup of files that share the same list of sources
	list all of those files and
	list their sources
- until all files consumed



kopia-paths ls --canon moviez/example *


kopia-paths ls -w

## 4. kopia-paths ls -0 for xargs -0

Many paths contain inconvenient characters. Modify `kopia-paths ls` to take
a `-0` flag where the paths are separated by NUL as described for input to
the xargs command (man xargs, the -0 flag) so that:

```
kopia-paths ls --canon moviez -0 -v * | xargs -0 ...blah...
```