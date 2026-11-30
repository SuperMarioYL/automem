// Package capture turns a raw agent-session transcript into one store.Record —
// deterministically, with no AI provider, no network, and no key. That
// keyless-by-construction summary is automem's core bet: the "compression" is
// plain extraction, not an LLM call.
//
// The extractive summary is assembled from three signals the transcript
// already contains:
//
//   - the last N user messages (what the human actually asked for),
//   - the file paths touched during the session (the "what code" anchor),
//   - a one-line diff stat if the transcript reports one.
//
// Tags are the union of path tokens and language tokens derived from those
// paths, which is what recall does lexical matching against. Everything here is
// pure text processing: identical input always yields an identical Record body
// (modulo the ULID/timestamp the store assigns), which is what makes captures
// reproducible and testable.
package capture

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/SuperMarioYL/automem/internal/store"
)

// defaultMaxUserMsgs is how many trailing user messages the summary keeps.
// Enough to carry the intent of a session without bloating the store line.
const defaultMaxUserMsgs = 5

// maxSummaryRunes caps the summary length so one pathological session can't
// write a megabyte line. Truncation is on a rune boundary with an ellipsis.
const maxSummaryRunes = 2000

// Options tunes extraction. The zero value is valid and uses the defaults.
type Options struct {
	// Agent labels the capture source ("claude-code" | "aider" | ""). Stored
	// verbatim on the Record.
	Agent string
	// Cwd is the working directory at capture time. Stored verbatim.
	Cwd string
	// MaxUserMsgs overrides how many trailing user messages to keep (<=0 uses
	// the default).
	MaxUserMsgs int
}

// Transcript is the parsed, structured view of a session the extractor works
// from. Callers may hand ParseTranscript a raw text stream, or build this
// directly (e.g. an agent hook that already has structured turns).
type Transcript struct {
	// UserMessages are the human turns, in chronological order.
	UserMessages []string
	// Paths are file paths referenced during the session, de-duplicated and in
	// first-seen order.
	Paths []string
	// DiffStat is an optional one-line change summary (e.g. "3 files changed,
	// 40 insertions(+), 12 deletions(-)").
	DiffStat string
}

// Extract builds a store.Record body from a Transcript. The returned Record has
// Summary, Tags, Agent and Cwd populated; ID and TS are left zero for the store
// to assign at Append time (keeping capture pure and deterministic).
func Extract(t Transcript, opts Options) store.Record {
	maxMsgs := opts.MaxUserMsgs
	if maxMsgs <= 0 {
		maxMsgs = defaultMaxUserMsgs
	}

	summary := buildSummary(t, maxMsgs)
	tags := buildTags(t)

	return store.Record{
		Cwd:     opts.Cwd,
		Agent:   opts.Agent,
		Summary: summary,
		Tags:    tags,
	}
}

// buildSummary assembles the human-readable extractive summary. Structure is
// fixed so it is stable and skimmable:
//
//	<last user msg>
//	<earlier user msg>
//	files: a.go, b/c.py
//	diff: 3 files changed, 40 insertions(+)
//
// The most recent user message comes first because that's the freshest intent —
// the thing a future session most wants recalled.
func buildSummary(t Transcript, maxMsgs int) string {
	var b strings.Builder

	msgs := lastN(t.UserMessages, maxMsgs)
	// Newest first.
	for i := len(msgs) - 1; i >= 0; i-- {
		m := collapseSpace(msgs[i])
		if m == "" {
			continue
		}
		b.WriteString(m)
		b.WriteByte('\n')
	}

	if len(t.Paths) > 0 {
		b.WriteString("files: ")
		b.WriteString(strings.Join(dedupePreserveOrder(t.Paths), ", "))
		b.WriteByte('\n')
	}

	if ds := collapseSpace(t.DiffStat); ds != "" {
		b.WriteString("diff: ")
		b.WriteString(ds)
		b.WriteByte('\n')
	}

	return truncateRunes(strings.TrimRight(b.String(), "\n"), maxSummaryRunes)
}

// buildTags returns the lexical-match tokens: path segments (without extension
// noise) plus the language token implied by each file extension. Tags are
// lowercased, de-duplicated, and sorted so the stored form is deterministic.
func buildTags(t Transcript) []string {
	set := map[string]struct{}{}
	for _, p := range t.Paths {
		for _, tok := range pathTokens(p) {
			set[tok] = struct{}{}
		}
		if lang := langForPath(p); lang != "" {
			set[lang] = struct{}{}
		}
	}
	tags := make([]string, 0, len(set))
	for tok := range set {
		tags = append(tags, tok)
	}
	sort.Strings(tags)
	if tags == nil {
		tags = []string{}
	}
	return tags
}

// ---- transcript parsing -------------------------------------------------

// roleLine matches a "role: message" prefix at the start of a transcript line.
// Recognized roles: user/human (kept), assistant/ai/system (ignored for the
// user-message extraction but their bodies are still scanned for paths).
// Case-insensitive so the capitalized "User:"/"Assistant:" a human naturally
// writes parses the same as the lowercase "user:"/"assistant:" the tests use;
// without (?i) those lines never match, sawRole stays false, and the roleless
// fallback collapses the whole transcript into one user message.
var roleLine = regexp.MustCompile(`(?i)^\s*(user|human|assistant|ai|system)\s*:\s*(.*)$`)

// diffStatLine matches a git-style shortstat line anywhere in the transcript.
var diffStatLine = regexp.MustCompile(`\d+ files? changed(?:, \d+ insertions?\(\+\))?(?:, \d+ deletions?\(-\))?`)

// pathLike matches path-ish tokens: something with a slash or a known code
// extension, including absolute (/…) and home (~/…) paths. The optional
// leading (?:~/|/)? lets a capture begin at a path root so Claude-Code-style
// tool_use file paths are not silently dropped. The delimiter anchor
// (^|[\s"'`(]) is kept so prose is still not tagged.
var pathLike = regexp.MustCompile(`(?:^|[\s"'` + "`" + `(])((?:~/|/)?(?:[\w.-]+/)+[\w.-]+|[\w.-]+\.` + knownExtAlternation + `)`)

// ParseTranscript reads a session transcript from r and structures it. Two
// formats are understood, and a line is classified on its own:
//
//   - Plain text: lines beginning "user:" / "human:" contribute to
//     UserMessages (the text after the colon; a following indented/continuation
//     line is appended). Any line may contribute file paths (matched by
//     pathLike). A git shortstat line anywhere sets DiffStat (last one wins).
//   - Claude Code JSONL: the file at a hook payload's `transcript_path` is
//     JSONL — one JSON object per turn. A recognized entry contributes the
//     text of its message to UserMessages when the turn is a user turn, and is
//     otherwise ignored for UserMessages (its paths are still collected).
//
// Transcripts that carry no explicit roles (e.g. a bare prompt piped in) are
// treated as a single user message — so `echo "fix auth" | automem capture`
// still produces a useful record.
func ParseTranscript(r io.Reader) (Transcript, error) {
	var t Transcript
	seenPath := map[string]struct{}{}
	var curRole string
	var curMsg strings.Builder
	sawRole := false
	sawJSONL := false
	firstLine := true

	flush := func() {
		if curRole == "user" || curRole == "human" {
			msg := strings.TrimSpace(curMsg.String())
			if msg != "" {
				t.UserMessages = append(t.UserMessages, msg)
			}
		}
		curMsg.Reset()
	}

	err := forEachLine(r, func(line string) {
		// A UTF-8 BOM is invisible but is not whitespace to roleLine nor '{'
		// to the JSONL check, so a transcript written by a BOM-adding tool
		// would lose its first line to the flush below (curRole is still "").
		// Strip it from the first line only; a BOM anywhere else is data.
		if firstLine {
			line = strings.TrimPrefix(line, "\ufeff")
			firstLine = false
		}

		// Collect paths from every line, regardless of role.
		for _, p := range extractPaths(line) {
			if _, ok := seenPath[p]; !ok {
				seenPath[p] = struct{}{}
				t.Paths = append(t.Paths, p)
			}
		}
		// Track the latest diff stat.
		if m := diffStatLine.FindString(line); m != "" {
			t.DiffStat = m
		}

		// Claude Code's transcript (the file at the hook payload's
		// transcript_path) is JSONL, one JSON object per turn, not
		// "role: text". Translate a recognized entry into the same role/text
		// shape the rest of this loop understands, so the summary carries the
		// human's messages rather than a truncated JSON blob.
		if e, ok := parseClaudeCodeEntry(line); ok {
			sawRole, sawJSONL = true, true
			flush()
			curRole = e.role()
			curMsg.WriteString(e.text())
			return
		}

		// Inside a JSONL transcript, a line that starts like a JSON object but
		// does not decode is a corrupt or partially written record. Appending it
		// to the current turn would weld raw JSON onto the human's words — the
		// very defect the JSONL branch above exists to prevent — so drop it.
		if sawJSONL && looksLikeJSONObject(line) {
			return
		}

		if m := roleLine.FindStringSubmatch(line); m != nil {
			sawRole = true
			flush()
			curRole = strings.ToLower(m[1])
			curMsg.WriteString(m[2])
			return
		}
		// Continuation of the current turn.
		if curMsg.Len() > 0 {
			curMsg.WriteByte('\n')
		}
		curMsg.WriteString(line)
	})
	if err != nil {
		return Transcript{}, fmt.Errorf("capture: read transcript: %w", err)
	}

	// Snapshot the final buffer before flush resets it — needed for the
	// roleless fallback below.
	trailing := curMsg.String()
	flush()

	// No explicit roles at all → the whole thing is one user message.
	if !sawRole && len(t.UserMessages) == 0 {
		if whole := strings.TrimSpace(trailing); whole != "" {
			t.UserMessages = []string{whole}
		}
	}

	return t, nil
}

// forEachLine calls fn for every line of r, in order, with no per-line size
// limit. bufio.Scanner is deliberately not used: it fails the whole read with
// ErrTooLong once a single line exceeds its buffer (8 MiB), and a real Claude
// Code transcript legitimately carries multi-megabyte tool_result lines — one of
// them used to abort the capture and lose the session. Lines are handed over
// without their trailing "\n" or a CRLF's "\r".
func forEachLine(r io.Reader, fn func(string)) error {
	br := bufio.NewReader(r)
	for {
		line, err := br.ReadString('\n')
		if line != "" {
			line = strings.TrimSuffix(line, "\n")
			line = strings.TrimSuffix(line, "\r")
			fn(line)
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

// claudeCodeEntry is the subset of one Claude Code transcript line that capture
// needs. The transcript at a hook payload's `transcript_path` is JSONL — one
// JSON object per turn, e.g.
//
//	{"type":"user","message":{"role":"user","content":"refactor auth.py"},"cwd":"/proj"}
//	{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","name":"Edit","input":{"file_path":"/proj/src/auth.py"}}]}}
//
// Only the turn type/role and the message content are modeled; the decoder
// ignores every other field.
type claudeCodeEntry struct {
	Type    string `json:"type"`
	Message struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

// role is the turn's role, lowercased: the message role when present (the
// authoritative field), otherwise the entry type. The result is matched against
// the same "user"/"human" test the plain-text parser uses.
func (e claudeCodeEntry) role() string {
	if e.Message.Role != "" {
		return strings.ToLower(e.Message.Role)
	}
	return strings.ToLower(e.Type)
}

// text is the turn's human-readable text (see contentText).
func (e claudeCodeEntry) text() string { return contentText(e.Message.Content) }

// parseClaudeCodeEntry reports whether line is one Claude Code transcript JSONL
// entry and, if so, returns it. Recognition requires a JSON object carrying a
// `type` or `message.role`, so a plain-text transcript line (never JSON) and an
// unrelated JSON object both fall through to the text parser.
func parseClaudeCodeEntry(line string) (claudeCodeEntry, bool) {
	if !looksLikeJSONObject(line) {
		return claudeCodeEntry{}, false
	}
	var e claudeCodeEntry
	if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &e); err != nil {
		return claudeCodeEntry{}, false
	}
	if e.Type == "" && e.Message.Role == "" {
		return claudeCodeEntry{}, false
	}
	return e, true
}

// looksLikeJSONObject reports whether line is meant to be a JSON object — its
// first non-space byte is '{'. It both gates the Claude Code entry decoder and
// distinguishes a corrupt JSONL record from human prose.
func looksLikeJSONObject(line string) bool {
	s := strings.TrimSpace(line)
	return len(s) > 0 && s[0] == '{'
}

// contentText returns the human-readable text of a Claude Code message
// "content" field, which is either a bare string (a typed prompt) or an array of
// content blocks. Only text blocks contribute: a tool_use block carries no text,
// and a tool_result block carries tool output, which is not something the human
// asked for. Paths inside tool inputs are collected separately, by extractPaths
// scanning the raw line.
func contentText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return ""
	}
	parts := make([]string, 0, len(blocks))
	for _, b := range blocks {
		if b.Text == "" || (b.Type != "" && b.Type != "text") {
			continue
		}
		parts = append(parts, b.Text)
	}
	return strings.Join(parts, "\n")
}

// extractPaths pulls path-like tokens from a single line.
func extractPaths(line string) []string {
	matches := pathLike.FindAllStringSubmatch(line, -1)
	if matches == nil {
		return nil
	}
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		p := strings.Trim(m[1], `"'`+"`"+`(),`)
		// pathLike's final [\w.-]+ run also swallows a sentence-ending period
		// ("… in src/auth.py."), which used to be stored as a path with no
		// extension — no language tag, plus a duplicate "files:" entry next to
		// the correctly spelled path. No path segment ends in '.', so trim it.
		p = strings.TrimRight(p, ".")
		if p == "" {
			continue
		}
		out = append(out, p)
	}
	return out
}

// ---- token helpers ------------------------------------------------------

// pathTokens splits a path into lowercased segment/word tokens usable for
// lexical matching: directory names, the base name (with and without
// extension), so a query mentioning "auth" matches a record touching
// "src/auth.py".
func pathTokens(p string) []string {
	p = strings.TrimSpace(p)
	if p == "" {
		return nil
	}
	var toks []string
	base := path.Base(p)
	ext := path.Ext(base)
	stem := strings.TrimSuffix(base, ext)

	add := func(s string) {
		s = strings.ToLower(strings.TrimSpace(s))
		if len(s) >= 2 {
			toks = append(toks, s)
		}
	}
	add(base)
	add(stem)
	for _, seg := range strings.Split(path.Dir(p), "/") {
		add(seg)
	}
	// Split the stem on common separators so "user_auth" also yields "user"/"auth".
	for _, part := range splitAny(stem, "_-.") {
		add(part)
	}
	return toks
}

// langForPath maps a file extension to a coarse language token.
func langForPath(p string) string {
	switch strings.ToLower(path.Ext(p)) {
	case ".go":
		return "go"
	case ".py":
		return "python"
	case ".js", ".mjs", ".cjs":
		return "javascript"
	case ".ts", ".tsx":
		return "typescript"
	case ".rs":
		return "rust"
	case ".java":
		return "java"
	case ".rb":
		return "ruby"
	case ".c", ".h":
		return "c"
	case ".cpp", ".cc", ".hpp":
		return "cpp"
	case ".md":
		return "markdown"
	case ".sh", ".bash":
		return "shell"
	case ".yaml", ".yml":
		return "yaml"
	case ".json":
		return "json"
	default:
		return ""
	}
}

// knownExtAlternation is the regex alternation of extensions pathLike will
// recognize on an extension-only (slashless) token, e.g. "auth.py".
const knownExtAlternation = `(?:go|py|js|mjs|cjs|ts|tsx|rs|java|rb|c|h|cpp|cc|hpp|md|sh|bash|yaml|yml|json|toml|cfg|ini)\b`

// ---- small string utilities --------------------------------------------

func lastN(s []string, n int) []string {
	if n <= 0 || len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}

func dedupePreserveOrder(s []string) []string {
	seen := map[string]struct{}{}
	out := make([]string, 0, len(s))
	for _, v := range s {
		if _, ok := seen[v]; ok {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out
}

var wsRun = regexp.MustCompile(`\s+`)

// collapseSpace trims and collapses internal whitespace runs to single spaces,
// so multi-line user turns become one tidy summary line.
func collapseSpace(s string) string {
	return strings.TrimSpace(wsRun.ReplaceAllString(s, " "))
}

func truncateRunes(s string, max int) string {
	if max <= 0 {
		return s
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max-1]) + "…"
}

func splitAny(s, cutset string) []string {
	return strings.FieldsFunc(s, func(r rune) bool {
		return strings.ContainsRune(cutset, r)
	})
}
