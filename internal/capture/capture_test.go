package capture

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseTranscriptRolesAndPaths(t *testing.T) {
	raw := `user: refactor auth.py to use dataclasses
assistant: sure, editing src/auth.py now
user: also add a test in tests/test_auth.py
system: done
3 files changed, 40 insertions(+), 12 deletions(-)`

	tr, err := ParseTranscript(strings.NewReader(raw))
	if err != nil {
		t.Fatalf("ParseTranscript: %v", err)
	}

	if len(tr.UserMessages) != 2 {
		t.Fatalf("expected 2 user messages, got %d: %v", len(tr.UserMessages), tr.UserMessages)
	}
	if !strings.Contains(tr.UserMessages[0], "refactor auth.py") {
		t.Errorf("first user message wrong: %q", tr.UserMessages[0])
	}
	if !containsAll(tr.Paths, "auth.py", "src/auth.py", "tests/test_auth.py") {
		t.Errorf("paths not all extracted: %v", tr.Paths)
	}
	if tr.DiffStat == "" || !strings.Contains(tr.DiffStat, "3 files changed") {
		t.Errorf("diff stat not captured: %q", tr.DiffStat)
	}
}

// TestParseTranscriptCapitalizedRoles guards the case-insensitivity fix: the
// shipped onboarding transcript (examples/session.transcript) and the demo
// source use capitalized "User:"/"Assistant:" prefixes — the natural form a
// human writes. Before the (?i) flag these lines did not match roleLine, so
// sawRole stayed false and the roleless fallback collapsed the entire
// transcript (user AND assistant turns) into a single user message. After the
// fix, capitalized roles parse just like the lowercase variant.
func TestParseTranscriptCapitalizedRoles(t *testing.T) {
	raw := `User: refactor auth.py to use dataclasses
Assistant: Done. Converted the models in auth.py to @dataclass.
User: keep the old constructor working`

	tr, err := ParseTranscript(strings.NewReader(raw))
	if err != nil {
		t.Fatalf("ParseTranscript: %v", err)
	}
	if len(tr.UserMessages) != 2 {
		t.Fatalf("expected 2 user messages for capitalized roles, got %d: %v", len(tr.UserMessages), tr.UserMessages)
	}
	if !strings.Contains(tr.UserMessages[0], "refactor auth.py") {
		t.Errorf("first user message wrong: %q", tr.UserMessages[0])
	}
	if !strings.Contains(tr.UserMessages[1], "keep the old constructor") {
		t.Errorf("second user message wrong: %q", tr.UserMessages[1])
	}
	if !containsAll(tr.Paths, "auth.py") {
		t.Errorf("paths not extracted: %v", tr.Paths)
	}
}

func TestParseTranscriptRolelessIsOneUserMessage(t *testing.T) {
	tr, err := ParseTranscript(strings.NewReader("fix the login bug in auth.go"))
	if err != nil {
		t.Fatalf("ParseTranscript: %v", err)
	}
	if len(tr.UserMessages) != 1 {
		t.Fatalf("roleless transcript should be 1 user message, got %d", len(tr.UserMessages))
	}
	if !containsAll(tr.Paths, "auth.go") {
		t.Errorf("expected auth.go path, got %v", tr.Paths)
	}
}

// TestParseTranscriptClaudeCodeJSONL guards the JSONL fix: the Claude Code Stop
// hook hands capture the file at its transcript_path, which is JSONL (one JSON
// object per turn) rather than "role: text". Before the fix no roleLine matched,
// sawRole stayed false, and the roleless fallback collapsed the whole file into
// one user message — so the stored summary was the raw JSON text truncated at
// maxSummaryRunes instead of the human's messages.
func TestParseTranscriptClaudeCodeJSONL(t *testing.T) {
	raw := strings.Join([]string{
		`{"type":"user","message":{"role":"user","content":"refactor auth.py to use dataclasses"},"cwd":"/proj/api","sessionId":"abc"}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Edit","input":{"file_path":"/proj/api/src/auth.py"}}]},"cwd":"/proj/api"}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"text","text":"also make sure the old constructor keeps working for callers we don't own"}]},"cwd":"/proj/api"}`,
	}, "\n")

	tr, err := ParseTranscript(strings.NewReader(raw))
	if err != nil {
		t.Fatalf("ParseTranscript: %v", err)
	}

	if len(tr.UserMessages) != 2 {
		t.Fatalf("expected 2 user messages from JSONL transcript, got %d: %q", len(tr.UserMessages), tr.UserMessages)
	}
	if !strings.Contains(tr.UserMessages[0], "refactor auth.py to use dataclasses") {
		t.Errorf("first user message wrong: %q", tr.UserMessages[0])
	}
	if !strings.Contains(tr.UserMessages[1], "old constructor keeps working") {
		t.Errorf("second user message wrong: %q", tr.UserMessages[1])
	}
	if !containsAll(tr.Paths, "/proj/api/src/auth.py") {
		t.Errorf("tool_use file_path not extracted: %v", tr.Paths)
	}

	// The whole point: the summary must be human text, not a JSON dump.
	rec := Extract(tr, Options{Agent: "claude-code", Cwd: "/proj/api"})
	if strings.Contains(rec.Summary, `{"type":`) || strings.Contains(rec.Summary, "sessionId") {
		t.Errorf("summary carries the raw JSON blob instead of the messages:\n%s", rec.Summary)
	}
	if !strings.HasPrefix(rec.Summary, "also make sure the old constructor keeps working") {
		t.Errorf("summary should lead with the newest user message, got:\n%s", rec.Summary)
	}
}

// TestParseTranscriptClaudeCodeJSONLExcludesToolResult guards against turning
// tool output into a "user message": Claude Code records tool results as
// role=user entries whose content is a tool_result block, and that is not
// something the human asked for.
func TestParseTranscriptClaudeCodeJSONLExcludesToolResult(t *testing.T) {
	raw := strings.Join([]string{
		`{"type":"user","message":{"role":"user","content":"fix the parser"},"cwd":"/proj"}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok: 42 tests passed"}]},"cwd":"/proj"}`,
	}, "\n")

	tr, err := ParseTranscript(strings.NewReader(raw))
	if err != nil {
		t.Fatalf("ParseTranscript: %v", err)
	}
	if len(tr.UserMessages) != 1 {
		t.Fatalf("expected only the typed prompt as a user message, got %d: %q", len(tr.UserMessages), tr.UserMessages)
	}
	if strings.Contains(tr.UserMessages[0], "tests passed") {
		t.Errorf("tool_result output leaked into UserMessages: %q", tr.UserMessages[0])
	}
}

func TestExtractIsDeterministic(t *testing.T) {
	tr := Transcript{
		UserMessages: []string{"first", "second", "third"},
		Paths:        []string{"src/auth.py", "src/auth.py"},
		DiffStat:     "1 file changed, 2 insertions(+)",
	}
	a := Extract(tr, Options{Agent: "claude-code", Cwd: "/tmp"})
	b := Extract(tr, Options{Agent: "claude-code", Cwd: "/tmp"})

	if a.Summary != b.Summary {
		t.Errorf("summary not deterministic:\n%q\n%q", a.Summary, b.Summary)
	}
	if !reflect.DeepEqual(a.Tags, b.Tags) {
		t.Errorf("tags not deterministic: %v vs %v", a.Tags, b.Tags)
	}
	// ID/TS must be left for the store to assign (pure extraction).
	if a.ID != "" || a.TS != 0 {
		t.Errorf("Extract should not assign ID/TS, got ID=%q TS=%d", a.ID, a.TS)
	}
}

func TestExtractSummaryNewestFirstAndSignals(t *testing.T) {
	tr := Transcript{
		UserMessages: []string{"old message", "newest message"},
		Paths:        []string{"a/b.go"},
		DiffStat:     "1 file changed",
	}
	rec := Extract(tr, Options{})
	lines := strings.Split(rec.Summary, "\n")
	if lines[0] != "newest message" {
		t.Errorf("summary should lead with newest user message, got %q", lines[0])
	}
	if !strings.Contains(rec.Summary, "files: a/b.go") {
		t.Errorf("summary missing files line: %q", rec.Summary)
	}
	if !strings.Contains(rec.Summary, "diff: 1 file changed") {
		t.Errorf("summary missing diff line: %q", rec.Summary)
	}
}

func TestExtractTagsHavePathAndLangTokens(t *testing.T) {
	tr := Transcript{Paths: []string{"src/user_auth.py"}}
	rec := Extract(tr, Options{})

	if !containsAll(rec.Tags, "python") {
		t.Errorf("expected language tag 'python', got %v", rec.Tags)
	}
	// Path stem split on '_' should yield both "user" and "auth".
	if !containsAll(rec.Tags, "auth", "user") {
		t.Errorf("expected split path tokens auth+user, got %v", rec.Tags)
	}
	// Tags must be sorted (deterministic).
	if !isSorted(rec.Tags) {
		t.Errorf("tags not sorted: %v", rec.Tags)
	}
}

func TestExtractMaxUserMsgsBounded(t *testing.T) {
	msgs := []string{"m1", "m2", "m3", "m4", "m5", "m6", "m7"}
	rec := Extract(Transcript{UserMessages: msgs}, Options{MaxUserMsgs: 2})
	// Only the two most recent messages, newest first.
	lines := strings.Split(rec.Summary, "\n")
	if len(lines) != 2 || lines[0] != "m7" || lines[1] != "m6" {
		t.Errorf("MaxUserMsgs=2 should keep m7,m6, got %v", lines)
	}
}

func TestExtractEmptyTranscriptDoesNotPanic(t *testing.T) {
	rec := Extract(Transcript{}, Options{})
	if rec.Summary != "" {
		t.Errorf("empty transcript should give empty summary, got %q", rec.Summary)
	}
	if rec.Tags == nil {
		t.Error("Tags should be non-nil empty slice, got nil")
	}
}

func TestExtractPathsAbsoluteAndHome(t *testing.T) {
	// Regression for the pathLike bug: absolute (/…) and home (~/…) paths
	// were silently dropped because the capture could not begin with / or ~.
	// Claude Code tool_use lines carry absolute file_path values, so this was
	// starving recall's strongest (pathTagWeight=2.0) signal in the primary
	// integration.
	cases := []struct {
		name string
		line string
		want string
	}{
		{
			name: "absolute path in JSON file_path",
			line: `{"file_path":"/Users/yulei/proj/auth.go"}`,
			want: "/Users/yulei/proj/auth.go",
		},
		{
			name: "home-relative path",
			line: "edited ~/projects/auth.go just now",
			want: "~/projects/auth.go",
		},
		{
			name: "absolute path under /home",
			line: "see /home/yulei/proj/server.go",
			want: "/home/yulei/proj/server.go",
		},
		{
			name: "bare leading slash without segments is not a path",
			line: "see / alone",
			want: "",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := extractPaths(c.line)
			if c.want == "" {
				if len(got) != 0 {
					t.Errorf("extractPaths(%q): expected no paths, got %v", c.line, got)
				}
				return
			}
			if !containsAll(got, c.want) {
				t.Errorf("extractPaths(%q): want %q in %v", c.line, c.want, got)
			}
		})
	}
}

// TestParseTranscriptOversizedLine guards the size-cap fix: ParseTranscript used
// to read the transcript with a bufio.Scanner capped at 8 MiB per line, so one
// long tool_result line failed the whole read ("bufio.Scanner: token too long")
// and the session was never stored — including the perfectly readable human
// turns on either side of it. Real Claude Code transcripts carry such lines.
func TestParseTranscriptOversizedLine(t *testing.T) {
	huge := strings.Repeat("X", 9*1024*1024) // 9 MiB, over the old 8 MiB cap
	raw := strings.Join([]string{
		`{"type":"user","message":{"role":"user","content":"refactor auth.py to use dataclasses"}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_result","tool_use_id":"t1","content":"` + huge + `"}]}}`,
		`{"type":"user","message":{"role":"user","content":"also keep the old constructor working"}}`,
	}, "\n")

	tr, err := ParseTranscript(strings.NewReader(raw))
	if err != nil {
		t.Fatalf("one oversized line must not fail the capture: %v", err)
	}
	if len(tr.UserMessages) != 2 {
		t.Fatalf("expected both user turns around the oversized line, got %d: %q", len(tr.UserMessages), tr.UserMessages)
	}
	if !strings.Contains(tr.UserMessages[0], "refactor auth.py") || !strings.Contains(tr.UserMessages[1], "old constructor") {
		t.Errorf("user messages lost around the oversized line: %q", tr.UserMessages)
	}
	// Tool output must never leak into the summary, even when it is huge.
	if rec := Extract(tr, Options{}); strings.Contains(rec.Summary, "XXXX") {
		t.Errorf("tool_result text leaked into the summary")
	}
}

// TestParseTranscriptCorruptJSONLLineIsSkipped guards the corrupt-line fix: a
// JSONL line that starts with '{' but does not decode (a partial write, a
// session cut mid-record) fell through to the continuation branch and was
// appended verbatim to the pending user turn, welding raw JSON onto the human's
// words — the exact fidelity defect v0.7.0 fixed for well-formed entries.
func TestParseTranscriptCorruptJSONLLineIsSkipped(t *testing.T) {
	raw := strings.Join([]string{
		`{"type":"user","message":{"role":"user","content":"fix auth.py"}}`,
		`{"type":"user","message":{"role":"user","content":"now update the tests for the new constructor`, // truncated
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"done"}]}}`,
	}, "\n")

	tr, err := ParseTranscript(strings.NewReader(raw))
	if err != nil {
		t.Fatalf("ParseTranscript: %v", err)
	}
	if len(tr.UserMessages) != 1 || tr.UserMessages[0] != "fix auth.py" {
		t.Fatalf("corrupt JSONL line should be dropped, got %q", tr.UserMessages)
	}
	rec := Extract(tr, Options{})
	if strings.Contains(rec.Summary, `{"type":`) || strings.Contains(rec.Summary, "new constructor") {
		t.Errorf("corrupt JSONL line leaked into the summary:\n%s", rec.Summary)
	}
}

// TestParseTranscriptStripsUTF8BOM guards the BOM fix: U+FEFF is neither
// whitespace to roleLine nor '{' to the JSONL check, so a BOM-prefixed first
// line matched neither and was discarded by the first flush — silently losing
// the freshest user message the summary is built around.
func TestParseTranscriptStripsUTF8BOM(t *testing.T) {
	raw := "\ufeffuser: fix the auth bug in auth.py\nassistant: ok\n"

	tr, err := ParseTranscript(strings.NewReader(raw))
	if err != nil {
		t.Fatalf("ParseTranscript: %v", err)
	}
	if len(tr.UserMessages) != 1 || tr.UserMessages[0] != "fix the auth bug in auth.py" {
		t.Fatalf("BOM-prefixed user line lost, got %q", tr.UserMessages)
	}
	rec := Extract(tr, Options{})
	if !strings.HasPrefix(rec.Summary, "fix the auth bug in auth.py") {
		t.Errorf("summary should lead with the BOM-prefixed user message, got:\n%s", rec.Summary)
	}
}

// TestParseTranscriptStripsUTF8BOMJSONL is the same guard for the JSONL shape
// Claude Code actually writes: with a BOM the first entry never decoded, so the
// stored summary was empty (or missing its first turn).
func TestParseTranscriptStripsUTF8BOMJSONL(t *testing.T) {
	raw := "\ufeff" + strings.Join([]string{
		`{"type":"user","message":{"role":"user","content":"refactor the payments module"}}`,
		`{"type":"assistant","message":{"role":"assistant","content":"done"}}`,
	}, "\n")

	tr, err := ParseTranscript(strings.NewReader(raw))
	if err != nil {
		t.Fatalf("ParseTranscript: %v", err)
	}
	if len(tr.UserMessages) != 1 || tr.UserMessages[0] != "refactor the payments module" {
		t.Fatalf("BOM-prefixed JSONL first turn lost, got %q", tr.UserMessages)
	}
}

// TestExtractPathsTrailingSentencePeriod guards the path-trim fix: pathLike's
// [\w.-]+ run swallows a sentence-ending period, so "src/auth.py." was stored as
// a path with no extension — losing the "python" language tag (recall's
// path-weighted signal) and printing the path twice in the "files:" line.
func TestExtractPathsTrailingSentencePeriod(t *testing.T) {
	if got := extractPaths("fix the auth flow in src/auth.py."); !containsAll(got, "src/auth.py") || containsAny(got, "src/auth.py.") {
		t.Fatalf("sentence-final path not trimmed: %v", got)
	}

	tr, err := ParseTranscript(strings.NewReader("user: open src/auth.py and fix src/auth.py.\n"))
	if err != nil {
		t.Fatalf("ParseTranscript: %v", err)
	}
	rec := Extract(tr, Options{})
	lines := strings.Split(rec.Summary, "\n")
	if files := lines[len(lines)-1]; files != "files: src/auth.py" {
		t.Errorf("files line should name src/auth.py exactly once, got:\n%s", rec.Summary)
	}
	if !containsAll(rec.Tags, "python") {
		t.Errorf("language tag lost for the trimmed path: %v", rec.Tags)
	}
	for _, tag := range rec.Tags {
		if strings.HasSuffix(tag, ".") {
			t.Errorf("tag %q kept the sentence period: %v", tag, rec.Tags)
		}
	}
}

// --- helpers ---

func containsAll(haystack []string, wants ...string) bool {
	set := map[string]struct{}{}
	for _, h := range haystack {
		set[h] = struct{}{}
	}
	for _, w := range wants {
		if _, ok := set[w]; !ok {
			return false
		}
	}
	return true
}

func isSorted(s []string) bool {
	for i := 1; i < len(s); i++ {
		if s[i-1] > s[i] {
			return false
		}
	}
	return true
}

func containsAny(haystack []string, want string) bool {
	for _, h := range haystack {
		if h == want {
			return true
		}
	}
	return false
}
