// test helpers: JSONL fixture parsing, turn boundaries, Markdown export golden tests, message names

// Package agenttest provides shared test helpers and doubles for agent packages.
package agenttest

import (
	"bufio"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode"

	"github.com/caic-xyz/caic/backend/internal/agent"
	v4 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"
)

// TimedMessages supplies semantic fixture messages with zero producer timestamps.
func TimedMessages(messages []agent.Message) []agent.TimedMessage {
	entries := make([]agent.TimedMessage, len(messages))
	for i, message := range messages {
		entries[i].Message = message
	}
	return entries
}

// TurnBoundaries renders the root turn boundaries in messages, in order: "I"
// for a prompt, "S" for a turn start, "R" for a result, "Q" for a result
// after which the turn continues, and "E" for a reported turn end.
func TurnBoundaries(messages []agent.Message) string {
	var b strings.Builder
	for _, msg := range messages {
		if msg.Provenance().IsChild() {
			continue
		}
		switch m := msg.(type) {
		case *agent.UserInputMessage:
			b.WriteByte('I')
		case *agent.TurnStartedMessage:
			b.WriteByte('S')
		case *agent.TurnEndedMessage:
			b.WriteByte('E')
		case *agent.ResultMessage:
			if m.TurnContinues {
				b.WriteByte('Q')
			} else {
				b.WriteByte('R')
			}
		}
	}
	return b.String()
}

// ParseJSONL parses every non-empty physical fixture record with parser.
func ParseJSONL(t testing.TB, path string, parser agent.MessageParser) []agent.Message {
	file, err := os.Open(filepath.Clean(path))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := file.Close(); err != nil {
			t.Error(err)
		}
	})

	physical, err := agent.NewLogRecordParser(parser)
	if err != nil {
		t.Fatal(err)
	}
	var out []agent.Message
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64*1024), 10*1024*1024)
	for line := 1; scanner.Scan(); line++ {
		data := scanner.Bytes()
		if strings.TrimSpace(string(data)) == "" {
			continue
		}
		record, err := physical.ParseRecord(data)
		if err != nil {
			t.Fatalf("parse %s:%d: %v", path, line, err)
		}
		for _, msg := range record.Messages {
			out = append(out, msg.Message)
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("scan %s: %v", path, err)
	}
	return out
}

// DiscussionExporter loads and renders one physical task log.
type DiscussionExporter func(string, agent.Backends) (string, error)

// updateExports rewrites each recording's Markdown export instead of
// comparing it.
var updateExports = flag.Bool("update-exports", false, "rewrite testdata/*.md from the task logs beside them")

// RunExportDiscussionGolden compares the Markdown export of every task log in
// testdata/ with the .md file beside it. Run the test with -args
// -update-exports to rewrite them, then review the diff.
func RunExportDiscussionGolden(t *testing.T, export DiscussionExporter, backend agent.Backend) {
	files, err := filepath.Glob("testdata/*.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("no .jsonl files in testdata")
	}
	for _, f := range files {
		t.Run(strings.TrimSuffix(filepath.Base(f), ".jsonl"), func(t *testing.T) {
			t.Parallel()
			got, err := export(f, agent.Backends{backend.Harness(): backend})
			if err != nil {
				t.Fatal(err)
			}
			golden := strings.TrimSuffix(f, ".jsonl") + ".md"
			if *updateExports {
				if err := os.WriteFile(golden, []byte(got), 0o600); err != nil {
					t.Fatal(err)
				}
				return
			}
			want, err := os.ReadFile(filepath.Clean(golden))
			if err != nil {
				t.Fatalf("%v; run with -args -update-exports to create it", err)
			}
			if got != string(want) {
				t.Errorf("%s is stale; run with -args -update-exports to rewrite it\n--- got ---\n%s", golden, got)
			}
		})
	}
}

// Name labels a message by its Go type in snake case, without the package
// and the Message suffix: [*agent.ToolUseMessage] is "tool_use".
func Name(m agent.Message) string {
	name := strings.TrimSuffix(strings.TrimPrefix(fmt.Sprintf("%T", m), "*agent."), "Message")
	var b strings.Builder
	for i, r := range name {
		if unicode.IsUpper(r) {
			if i > 0 {
				b.WriteByte('_')
			}
			r = unicode.ToLower(r)
		}
		b.WriteRune(r)
	}
	return b.String()
}

// SkillLoadPaths returns the path of each skill load in a recorded task log, in
// order, with "compact" for each compaction boundary. It returns inferred loads
// even when no tool result confirms them.
func SkillLoadPaths(t testing.TB, path string, parser agent.MessageParser) []string {
	var out []string
	for _, msg := range ParseJSONL(t, path, parser) {
		switch m := msg.(type) {
		case *agent.SkillLoadMessage:
			out = append(out, m.Path)
		case *agent.SystemMessage:
			if m.Subtype == v4.SystemSubtypeCompactBoundary {
				out = append(out, "compact")
			}
		}
	}
	return out
}
