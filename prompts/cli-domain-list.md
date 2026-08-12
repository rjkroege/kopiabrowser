# CLI proposal: domain/path coverage listing — merged into `cli-paths.md`

This proposal (listing the domain and path for each unique file, and finding
files present in only some domains) has been merged into
[`cli-paths.md`](cli-paths.md): both it and the path-dedup proposal are
queries over the same `(source, path, object_id)` index, built by the same
incremental walk against the shared kopia repository (`runbook.md` §1's "one
repository at a time" — a domain is a snapshot source in that one repo).

Rather than build two indexers/caches, `cli-paths.md` proposes one binary
(`kopia-paths`) with one `index` command and two report subcommands:

- `report duplicates` — same content, which paths (the original
  `cli-paths.md` scope).
- `report coverage` — same content, which domains/sources; `--only-partial`
  and `--missing-from` answer this doc's original questions.

See `cli-paths.md` §6 for the query design, §8 for example invocations
(including `report coverage --only-partial` / `--missing-from`), and the
"open question" under §6 for the domain-vs-source clarification originally
raised here.
