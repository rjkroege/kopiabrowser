# narsil-mcp skills

Ongoing notes on using narsil-mcp for code understanding in this repo.
Referenced from `always.md`. Append to this list as new useful
queries/workflows are found.

Earlier note (no entries at the time) — the `prompts/` reorganization (issue 001) was done via
direct file reads/grep, not narsil-mcp, since the work was about the
markdown docs themselves rather than code search. Next session that does
real code-understanding work against `gokopiafp`/`app/` should activate
`.mcp.json` (per `always.md`) and start logging useful query patterns here
(e.g. which narsil tools were actually worth reaching for vs. plain
`grep`/`Explore`, for a given kind of question).

## Entries

- **2026-09-20 (096, reading the vendored kopia).** `get_index_status` shows
  the repo indexed at ~1217 files / 9267 symbols and it *includes `kopia/`*, so
  narsil answers questions about the vendored fork directly.
  - `search_code` works with an **identifier** (`LoadConfigFromFile` returned the
    definition and every caller, ranked). It returned **0 results for a full
    literal signature** (`func Open(ctx context.Context, configFile string, …)`) —
    query the identifier, then read the file.
  - `find_references` on a symbol (`writeToFile`) gave the complete list of
    config-file writers in one call — the fastest way to answer "where does X get
    written", better than grep because it excludes comments and tests
    (`exclude_tests: true`).
  - `find_symbols` with a regex `pattern` plus a `file_pattern` glob returned 0
    symbols; not yet worked out which form it wants. Fall back to `search_code`
    or `grep -n '^func '`.
  - Plain `grep`/reads were still the right tool for reading a whole function
    body (`open.go`, `connect.go`) once narsil had located it.

