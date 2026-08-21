# Baseline Rules

- use narsil-mcp for code understanding. activate .mcp.json if not already done. persist an ongoing list of narsil skills in `prompts/skills-narsil.md`

- when watching `fileproviderd` reconciliation state for a storm/recurrence
  investigation, persist an ongoing list of techniques (dump-hang
  workarounds, storm-vs-benign discriminators, long-run watch pattern) in
  `prompts/skills-reconciliation-monitoring.md`

- open documents for my review and editing using the command `editinacme -nw`

- never interfere with the production kopia repository on this machine. Use
the installed and in path kopia command as needed for read-only inquiry

- each work-item will start at a clean context

- read the contents of prompts/* to understand where we are

- there needs to be a single document in prompts corresponding to each pr. 

- each such document will have a standard header such as the following yaml example:

```
Frontmatter schema:
```yaml
---
id: NNN
title: &lt;clear sentence&gt;
status: backlog
priority: medium
type: bug | feature | refactor | research
created: YYYY-MM-DD
updated: YYYY-MM-DD
tags: []
------
```

- you will make this and write proposal and notes to this file.

- these are markdown files. there is a tool mq in path useful for extracting content from markdown files. persist an ongoing list of mq skills in `prompts/skills-mq.md`

- Ensure such file should contain these sections:
   - Goal
   - Context
   - Task
   - Acceptance criteria
   - Notes

- before starting any issue, read `prompts/design.md` in full (architecture
  ground truth) and `prompts/runbook.md` in full (build/ops procedures and
  recovery commands). Then read only the current issue's own file, plus any
  files it explicitly cross-references.

- do not read the rest of `prompts/*` unless the issue file tells you to —
  each issue file is self-contained by design.

- every split-out issue file's "Context" section should state
   its own specific cross-references (e.g. "see design.md §5.1") rather than
   repeating a generic reading list
