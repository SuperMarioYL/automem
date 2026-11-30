// Command automem is a zero-config, offline, single-binary persistent-memory
// layer for coding-agent CLIs. It captures an extractive summary of each agent
// session into an append-only JSONL store and recalls the most relevant prior
// summaries — lexical overlap times recency decay, no vector DB, no account,
// no API key, no daemon.
//
// This file wires the command tree onto a cobra root. The m1 commands
// (capture, recall, stats) are backed by the internal/* packages; install wires
// automem into the supported agents, and sync/team are the paid-tier stubs.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"

	"github.com/SuperMarioYL/automem/internal/capture"
	"github.com/SuperMarioYL/automem/internal/install"
	"github.com/SuperMarioYL/automem/internal/recall"
	"github.com/SuperMarioYL/automem/internal/stats"
	"github.com/SuperMarioYL/automem/internal/store"
)

// paidTierHint is the message the sync/team paid-tier stubs return. The local
// substrate works fully offline without them; cross-machine sync and shared
// team spaces are the one thing automem deliberately does not do for free.
const paidTierHint = "requires automem cloud — see lei6393.com/automem"

// version is the semantic version of the binary. It is overridden at release
// time via -ldflags "-X main.version=<tag>"; the default mirrors the VERSION
// file so a `go build` from source still reports something sensible.
var version = "0.8.0"

func main() {
	if err := newRootCmd().Execute(); err != nil {
		fmt.Fprintln(os.Stderr, "automem:", err)
		os.Exit(1)
	}
}

// newRootCmd builds the top-level `automem` command and attaches every
// subcommand. Keeping construction in a function (rather than a package-level
// var) makes the tree testable and keeps global state out of the binary.
func newRootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:   "automem",
		Short: "Offline memory layer so your coding agent remembers across restarts",
		Long: "automem is a single offline binary that gives any supported coding-agent CLI\n" +
			"persistent cross-session memory. It captures an extractive summary of each\n" +
			"session into ~/.automem/store.jsonl and recalls the most relevant prior\n" +
			"summaries by lexical overlap times recency decay — no vector DB, no account,\n" +
			"no API key, no daemon.",
		Version:       version,
		SilenceUsage:  true,
		SilenceErrors: true,
	}

	root.AddCommand(
		newCaptureCmd(),
		newRecallCmd(),
		newStatsCmd(),
		newForgetCmd(),
		newInstallCmd(),
		newSyncCmd(),
		newTeamCmd(),
	)

	return root
}

// openStore opens the default store (~/.automem, or $AUTOMEM_DIR). Every m1
// command funnels through here so the store location is resolved in exactly one
// place.
func openStore() (*store.Store, error) {
	return store.OpenDefault()
}

// hookPayload models the JSON metadata object Claude Code pipes to its hook
// commands on stdin (session_id, transcript_path, cwd, hook_event_name). There
// is no plain-text prompt on this stream — SessionStart fires before the user
// submits one — so capture/recall must parse it rather than read the blob as
// text. Only the fields automem reads are modeled; unknown fields are ignored
// by the JSON decoder.
type hookPayload struct {
	SessionID      string `json:"session_id"`
	TranscriptPath string `json:"transcript_path"`
	Cwd            string `json:"cwd"`
	HookEventName  string `json:"hook_event_name"`
}

// parseHookPayload returns the parsed Claude Code hook payload and ok=true when
// stdin is a JSON object carrying at least one of the known hook fields. A
// plain-text query or transcript (e.g. a human piping a prompt in) is not JSON
// or carries no hook fields, so ok=false and the caller falls back to treating
// the bytes as text — keeping the pre-v0.2.0 stdin behaviour for direct CLI use.
func parseHookPayload(data []byte) (hookPayload, bool) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return hookPayload{}, false
	}
	var p hookPayload
	if err := json.Unmarshal(trimmed, &p); err != nil {
		return hookPayload{}, false
	}
	// Require at least one recognized field so a hand-piped "{}" or an
	// unrelated JSON object doesn't hijack capture/recall.
	if p.SessionID == "" && p.TranscriptPath == "" && p.Cwd == "" && p.HookEventName == "" {
		return hookPayload{}, false
	}
	return p, true
}

// readTranscript returns the transcript source for capture: the named file if
// given, otherwise stdin. When stdin is Claude Code's JSON hook payload, the
// real transcript lives at its `transcript_path` field — read that file instead
// of parsing the JSON blob as a roleless transcript. The caller closes nothing —
// stdin isn't ours to close and files are wrapped to close on their own.
func readTranscript(cmd *cobra.Command, args []string) (io.Reader, func() error, error) {
	if len(args) == 1 && args[0] != "-" {
		f, err := os.Open(args[0])
		if err != nil {
			return nil, nil, fmt.Errorf("open transcript %s: %w", args[0], err)
		}
		return f, f.Close, nil
	}
	data, err := io.ReadAll(cmd.InOrStdin())
	if err != nil {
		return nil, nil, fmt.Errorf("read transcript from stdin: %w", err)
	}
	// Claude Code's Stop hook pipes a JSON metadata object on stdin; the actual
	// session transcript is the file at transcript_path.
	if p, ok := parseHookPayload(data); ok && p.TranscriptPath != "" {
		f, err := os.Open(p.TranscriptPath)
		if err != nil {
			return nil, nil, fmt.Errorf("open transcript from hook payload %s: %w", p.TranscriptPath, err)
		}
		return f, f.Close, nil
	}
	return bytes.NewReader(data), func() error { return nil }, nil
}

func newCaptureCmd() *cobra.Command {
	var agent string
	var cwd string
	var maxMsgs int

	cmd := &cobra.Command{
		Use:   "capture [transcript]",
		Short: "Append an extractive memory record from an agent session transcript",
		Long: "Read a session transcript (from the given file or stdin), extract a\n" +
			"deterministic summary — last-N user messages, touched paths, diff stat —\n" +
			"and append one record to ~/.automem/store.jsonl. No AI key, no network.",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			src, closeSrc, err := readTranscript(cmd, args)
			if err != nil {
				return err
			}
			defer closeSrc()

			transcript, err := capture.ParseTranscript(src)
			if err != nil {
				return err
			}

			if cwd == "" {
				// Best-effort: record where the session ran.
				cwd, _ = os.Getwd()
			}
			rec := capture.Extract(transcript, capture.Options{
				Agent:       agent,
				Cwd:         cwd,
				MaxUserMsgs: maxMsgs,
			})

			// An empty summary means the transcript produced no user messages, no
			// paths and no diff stat. Such a record has nothing to match on, so it
			// could never be recalled and would only inflate `automem stats`. Skip
			// it, and stay exit-0: this runs inside the Claude Code Stop hook, which
			// fires on sessions with nothing to remember too.
			if rec.Summary == "" {
				fmt.Fprintln(cmd.OutOrStdout(), "capture: nothing to remember (transcript had no user messages, paths, or diff stat); no record written")
				return nil
			}

			st, err := openStore()
			if err != nil {
				return err
			}
			stored, err := st.Append(rec)
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "captured %s (%d tag(s))\n", stored.ID, len(stored.Tags))
			return nil
		},
	}

	cmd.Flags().StringVar(&agent, "agent", "", `capturing agent label ("claude-code" | "aider")`)
	cmd.Flags().StringVar(&cwd, "cwd", "", "working directory to record (default: current dir)")
	cmd.Flags().IntVar(&maxMsgs, "max-msgs", 0, "max trailing user messages to keep in the summary (0 = default)")
	return cmd
}

func newRecallCmd() *cobra.Command {
	var topK int
	var noMark bool
	var printIDs bool

	cmd := &cobra.Command{
		Use:   "recall [query]",
		Short: "Print the top-K prior summaries most relevant to a query",
		Long: "Score every stored record by lexical overlap with the query times a\n" +
			"recency-decay kernel and print the top-K summaries, incrementing each\n" +
			"surfaced record's injected counter (the is-it-used signal).",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			query, err := recallQuery(cmd, args)
			if err != nil {
				return err
			}

			st, err := openStore()
			if err != nil {
				return err
			}
			records, err := st.Load()
			if err != nil {
				return err
			}

			results := recall.Recall(records, query, recall.Options{TopK: topK})
			if len(results) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "(no relevant memories)")
				return nil
			}

			out := cmd.OutOrStdout()
			for i, r := range results {
				fmt.Fprintf(out, "# memory %d/%d  (score %.3f)\n", i+1, len(results), r.Score)
				if printIDs {
					fmt.Fprintf(out, "# id %s\n", r.Record.ID)
				}
				fmt.Fprintln(out, r.Record.Summary)
				if i < len(results)-1 {
					fmt.Fprintln(out)
				}
			}

			// Mark surfaced records injected — the is-it-used signal. Skippable
			// so a dry preview doesn't pollute the counter.
			if !noMark {
				if _, err := st.MarkInjected(recall.IDs(results)); err != nil {
					return err
				}
			}
			return nil
		},
	}

	cmd.Flags().IntVarP(&topK, "top", "k", recall.DefaultTopK, "number of memories to surface")
	cmd.Flags().BoolVar(&noMark, "no-mark", false, "don't increment the injected counter (dry preview)")
	cmd.Flags().BoolVar(&printIDs, "print-ids", false, "print each surfaced record's ID (the argument `forget` takes)")
	return cmd
}

// recallQuery returns the recall query from the positional arg, or from stdin
// when no arg is given (so a hook can pipe the incoming prompt in). When stdin
// is Claude Code's JSON hook payload, there is no plain-text prompt
// (SessionStart fires before the user submits one) — fall back to the payload's
// `cwd` so recall surfaces records captured in the same project (recall matches
// the cwd tokens against each record's Cwd via recall.lexicalOverlap).
func recallQuery(cmd *cobra.Command, args []string) (string, error) {
	if len(args) == 1 && args[0] != "-" {
		return args[0], nil
	}
	data, err := io.ReadAll(cmd.InOrStdin())
	if err != nil {
		return "", fmt.Errorf("read query from stdin: %w", err)
	}
	if p, ok := parseHookPayload(data); ok && p.Cwd != "" {
		return p.Cwd, nil
	}
	return string(data), nil
}

func newStatsCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "stats",
		Short: "Print stored-vs-injected memory counts",
		Long: "Report how many records are stored and how many have been injected into\n" +
			"a later session — proof the memory is actually used, not just written.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			st, err := openStore()
			if err != nil {
				return err
			}
			records, err := st.Load()
			if err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), stats.Compute(records).Format())
			return nil
		},
	}
}

// newForgetCmd closes the CRUD loop on the memory store: captured summaries
// carry local file paths, so a memory tool needs a removal path. `forget <id>`
// deletes specific records (IDs come from `recall` output via --print-ids or
// the store file); `forget --all` empties the store after confirmation unless
// --yes is given.
func newForgetCmd() *cobra.Command {
	var all bool
	var yes bool

	cmd := &cobra.Command{
		Use:   "forget [id...]",
		Short: "Delete stored memories by ID (or --all)",
		Long: "Remove records from ~/.automem/store.jsonl. Pass one or more record\n" +
			"IDs (as printed by `automem recall --print-ids`), or --all to empty\n" +
			"the store. Deletion is atomic; unknown IDs are ignored.",
		Args: cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if all && len(args) > 0 {
				return fmt.Errorf("forget: pass either --all or record IDs, not both")
			}
			if !all && len(args) == 0 {
				return fmt.Errorf("forget: pass record IDs (see `automem recall --print-ids`) or --all")
			}
			st, err := openStore()
			if err != nil {
				return err
			}
			if all {
				if !yes {
					return fmt.Errorf("forget --all requires --yes (this empties every stored memory)")
				}
				n, err := st.DeleteAll()
				if err != nil {
					return err
				}
				fmt.Fprintf(cmd.OutOrStdout(), "forgot %d record(s)\n", n)
				return nil
			}
			n, err := st.Delete(args)
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "forgot %d record(s)\n", n)
			return nil
		},
	}

	cmd.Flags().BoolVar(&all, "all", false, "delete every stored record (requires --yes)")
	cmd.Flags().BoolVar(&yes, "yes", false, "confirm --all without prompting")
	return cmd
}

func newInstallCmd() *cobra.Command {
	var dryRun bool
	var force bool

	cmd := &cobra.Command{
		Use:   "install",
		Short: "Auto-wire supported coding agents (Claude Code, Aider)",
		Long: "Detect installed coding agents and wire automem into them: Claude Code\n" +
			"SessionStart/Stop hooks and an Aider wrapper on macOS and Linux. No manual\n" +
			"config — the next session already remembers the last.\n\n" +
			"The Aider wrapper is shipped best-effort and marked unverified; the Claude\n" +
			"Code hooks are the verified path.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			results, err := install.Run(install.Config{DryRun: dryRun, Force: force})
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			fmt.Fprintln(out, install.Report(results))
			if detail := install.Detail(results); detail != "" {
				fmt.Fprintln(out, detail)
			}
			return nil
		},
	}

	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "show what would be wired without writing any file")
	cmd.Flags().BoolVar(&force, "force", false, "overwrite an existing automem wiring instead of leaving it alone")
	return cmd
}

// newSyncCmd and newTeamCmd are the paid-tier stubs. They exist so the CLI
// surface is complete and so inbound interest is measurable (each invocation is
// a demand signal), but the feature itself is hosted and paid — the local
// substrate works fully offline without either.

func newSyncCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "sync",
		Short: "Cross-machine sync (paid tier)",
		Long: "Cross-machine memory sync is a hosted paid-tier feature. The local\n" +
			"substrate works fully offline without it.",
		Args:         cobra.ArbitraryArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			fmt.Fprintln(cmd.OutOrStdout(), paidTierHint)
			return nil
		},
	}
}

func newTeamCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "team",
		Short: "Shared team memory spaces (paid tier)",
		Long: "Shared team scopes with cross-machine sync and an audit log are a hosted\n" +
			"paid-tier feature on top of the free offline substrate.",
		Args:         cobra.ArbitraryArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			fmt.Fprintln(cmd.OutOrStdout(), paidTierHint)
			return nil
		},
	}
}
