# Changelog

All notable changes to this project are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [0.8.0] - 2026-12-01

### Fixed

- **A blank session no longer becomes an empty memory** — `capture` appended
  whatever the extractor returned, so an empty or whitespace-only transcript
  (`printf '' | automem capture`, or a wired Stop hook firing on a session with
  no human turns) wrote a record with `"summary":""` and no tags. That record can
  never be recalled — it has no token to match — and it permanently inflated the
  `automem stats` headline. `capture` now prints
  `capture: nothing to remember (…)` and writes nothing; the exit status stays 0
  because the same code runs inside the Claude Code Stop hook.
- **One bad transcript line no longer loses or corrupts the capture** — the
  transcript was read with a `bufio.Scanner` capped at 8 MiB per line, so a single
  long `tool_result` line failed the whole read with
  `bufio.Scanner: token too long` and the session was never stored; and a JSONL
  line that started with `{` but did not decode (a partial write, a session cut
  mid-record) was appended verbatim to the pending user turn, welding raw JSON
  onto the human's words — the fidelity defect v0.7.0 fixed for well-formed
  entries. The transcript is now read with a line reader that has no per-line
  limit, and once a transcript is recognized as Claude Code JSONL an undecodable
  JSON line is skipped instead of becoming prose.
- **A transcript saved with a UTF-8 BOM no longer loses its first message** —
  U+FEFF is neither whitespace to the role regex nor `{` to the JSONL check, so a
  BOM-prefixed first line matched neither and was discarded by the first flush:
  `user: fix the auth bug in auth.py` stored only `files: auth.py`, and a
  BOM-prefixed JSONL transcript stored an empty summary. A leading BOM is now
  stripped before the line is classified.
- **A sentence-final file path keeps its extension** — `pathLike`'s `[\w.-]+` run
  swallowed the period that ends the sentence, so `… in src/auth.py.` was stored
  as `src/auth.py.`: no `python` language tag (recall's path-weighted signal), a
  `files:` line naming a path that does not exist, and a duplicate entry beside
  the correctly spelled path. Trailing periods are trimmed from the extracted
  token.

## [0.7.0] - 2026-10-26

### Fixed

- **capture now parses Claude Code's JSONL transcript** — the Stop hook hands
  capture the file at its `transcript_path`, which is JSONL (one JSON object per
  turn), not `user: text`. `ParseTranscript` only understood the plain-text
  role format, so the roleless fallback collapsed the whole file into one user
  message and the stored summary was the raw JSON text truncated at the 2000-rune
  cap. Every memory captured on the "verified" Claude Code path therefore carried
  a JSON blob instead of what the human asked for — the one thing the tool exists
  to preserve. A recognized JSONL entry now contributes its message text (user
  turns only) and tool inputs' paths as before; `tool_use`/`tool_result` blocks
  never leak into the summary.
- **`examples/README.md` documented output the binary never prints** — its
  "Expected `recall` output" block claimed `score 1.000` and a pre-v0.4.0
  role-prefixed single-line summary. The real output for the documented query is
  `score 1.333` with the last user messages printed newest-first, one per line.
- **The version-lockstep guard was blind to `web/site.json`** — it asserted
  `VERSION == main.version == CHANGELOG head` and its comment claimed the repo had
  no `web/site.json`, which stopped being true when v0.6.0 added the site. A
  release that forgot the site's `meta.content_version` would publish a stale
  version with CI still green; the guard now covers both site version fields.
- **`CHANGELOG.md` link references** — the `[Unreleased]` link still compared from
  `v0.5.0` (re-including the released v0.6.0 commits) and there was no `[0.6.0]:`
  definition, so the 0.6.0 heading rendered as literal text on GitHub.

## [0.6.0] - 2026-09-19

### Fixed

- **The shipped v0.5.0 code is actually on main** (`VERSION`, `cmd/automem`
  `version`, `CHANGELOG`). The v0.5.0 version-drift lockstep commit was tagged
  and released but never pushed back to main, so main carried 0.3.0 version
  strings and a CHANGELOG missing the 0.4.0/0.5.0 entries since 2026-09-04 —
  any build from main misreported its version. The lockstep commit is now
  cherry-picked onto main ahead of this release.

### Added

- **`automem forget` — close the CRUD loop on the memory store**. Captured
  summaries carry local file paths, and until now there was no way to remove a
  record. `forget <id>...` deletes specific records (IDs surfaced by the new
  `recall --print-ids`), `forget --all --yes` empties the store; both rewrite
  atomically under the store's sidecar flock so a concurrent capture cannot be
  lost in the rewrite window, and unknown IDs are a no-op.

### Changed

- **The product site now carries `content_version` + a changelog**
  (`web/site.json`), so a version bump rides the push and Pages rebuilds
  without a manual refresh.

## [0.5.0] - 2026-09-04

### Fixed

- **Version-drift lockstep** — the in-repo `VERSION` file, the `main.version`
  var that a `go build` from source reports via `automem --version`, and the
  head of this changelog were out of lockstep with the shipped tags: v0.4.0
  shipped `VERSION=0.3.0` and a changelog that stopped at `0.1.0`. All three
  surfaces now read `0.5.0`, the missing `v0.2.0`/`v0.3.0`/`v0.4.0` entries are
  backfilled below, and a `TestVersionLockstep` regression test asserts
  `VERSION == main.version == CHANGELOG head` going forward (it failed on the
  v0.4.0 tag, proving the drift was real rather than cosmetic).

## [0.4.0] - 2026-08-27

### Fixed

- **Case-insensitive transcript role parsing** — capture's `roleLine` regex was
  compiled case-sensitive, so transcripts using the natural capitalized
  `User:`/`Assistant:` prefixes (the shipped onboarding transcript and the demo
  gif source) did not parse as roles: the whole transcript collapsed into one
  user message instead of the intended last-N user messages, and recall printed
  a run-on blob. The regex is now case-insensitive (`(?i)`).
- **Preserve foreign Claude Code hook fields** — `automem install`'s merge of
  SessionStart/Stop hooks round-tripped foreign (user-owned) hook entries
  through a typed struct that modeled only `matcher`+`hooks`+`type`+`command`,
  silently deleting any extra field (e.g. `timeout`, `note`) on the next install.
  Foreign entries are now kept in their raw form so unknown fields survive
  untouched, honouring the "preserve every key" contract.

## [0.3.0] - 2026-08-21

### Fixed

- **Capture absolute and home-relative paths** — the `pathLike` regex silently
  dropped absolute (`/Users/…/auth.go`) and home (`~/projects/auth.go`) paths
  because its delimiter anchor could not start a match at a leading `/` or `~`.
  Real Claude Code transcripts carry absolute paths in tool calls, so the
  primary integration produced records missing the very path/language tags that
  are recall's strongest signal (`pathTagWeight=2.0`). The regex now anchors at
  a path root so absolute and `~/` paths extract correctly.

## [0.2.0] - 2026-08-02

### Added

- **Claude Code hook JSON stdin parsing** — capture and recall now detect
  Claude Code's JSON hook payload on stdin and extract `transcript_path` (for
  capture) and `cwd` (for recall) instead of reading the JSON blob as text, so
  the wired hooks work end-to-end; recall's cwd-derived tokens also surface
  records captured in the same project via the record's `Cwd`.
- **Concurrency-safe store rewrite** — `MarkInjected`'s Load→rewrite now holds
  a sidecar advisory flock (`syscall.Flock`) across the read-modify-write so a
  concurrent capture's append (or another recall's `Injected` bump) is no
  longer silently clobbered by the atomic temp+rename.

### Changed

- Adopted the Apache 2.0 license.

## [0.1.0] - 2026-07-04

### Added

- **Store, capture & recall core** — append-only JSONL store (`~/.automem/store.jsonl`),
  deterministic extractive capture (no API key), lexical-overlap × recency-decay
  recall (top-K, no vector DB), and a stored-vs-injected stats counter.
- **Auto-install for coding agents** — `automem install` wires Claude Code
  `SessionStart`/`Stop` hooks and an Aider wrapper on macOS and Linux so a fresh
  two-session flow remembers across restarts with no manual config.
- **Demo & paid-tier stubs** — `automem sync` and `automem team` paid-tier stubs,
  a vhs `demo.tape` rendering the install → two-sessions → `stats` flow, and a
  bilingual README (English primary, Simplified Chinese sibling).

[Unreleased]: https://github.com/SuperMarioYL/automem/compare/v0.8.0...HEAD
[0.8.0]: https://github.com/SuperMarioYL/automem/releases/tag/v0.8.0
[0.7.0]: https://github.com/SuperMarioYL/automem/releases/tag/v0.7.0
[0.6.0]: https://github.com/SuperMarioYL/automem/releases/tag/v0.6.0
[0.5.0]: https://github.com/SuperMarioYL/automem/releases/tag/v0.5.0
[0.4.0]: https://github.com/SuperMarioYL/automem/releases/tag/v0.4.0
[0.3.0]: https://github.com/SuperMarioYL/automem/releases/tag/v0.3.0
[0.2.0]: https://github.com/SuperMarioYL/automem/releases/tag/v0.2.0
[0.1.0]: https://github.com/SuperMarioYL/automem/releases/tag/v0.1.0
