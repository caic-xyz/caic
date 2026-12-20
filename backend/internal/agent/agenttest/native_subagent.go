// Parses records into native-subagent observations, replays recorded and minimized task logs through the live wire parser and the task-log parser, and projects the harness-neutral contract each log pins.

package agenttest

import (
	"bufio"
	"bytes"
	"fmt"
	"iter"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/caic-xyz/caic/backend/internal/agent"
	v4 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"
)

// NativeSubagentEvidence is the canonical lifecycle observation stream for one
// task log. Live is the wire parser reading the prompt request, then the native
// harness records in order. PerPayload groups observations by the native
// payload that produced them. Replay reads every record of the task log through
// the task-log parser, as restart and settled-history replay do.
//
// Adapters are stateful, so each field is produced by a fresh wire format.
type NativeSubagentEvidence struct {
	// Prompt is the native prompt request the task log delivered, or nil. A
	// harness that settles cards on the prompt response needs it to correlate
	// that response.
	Prompt []byte
	// Payloads are the task log's native harness records in file order. Tests
	// split them to model a restart between two records.
	Payloads   [][]byte
	PerPayload [][]agent.NativeSubagent
	Live       []agent.NativeSubagent
	Replay     []agent.NativeSubagent
}

// LoadNativeSubagentEvidence reads a recorded or minimized task log, extracts
// its delivered prompt request and native harness payloads, and parses them
// live and replayed.
//
// Live skips the client records that precede the prompt: they are the session
// handshake, and a restart, like the smoke replay, delivers only the prompt.
// Replay keeps them, so the live/replay agreement that [NativeSubagentEvidence.Contract]
// checks proves the lifecycle does not depend on them.
func LoadNativeSubagentEvidence(t testing.TB, path string, newWire func() agent.WireFormat) NativeSubagentEvidence {
	prompt, native, ok := nativePayloads(t, path)
	if !ok {
		t.Fatalf("%s holds a client record after its delivered prompt, or client records without one", path)
	}
	evidence := NativeSubagentEvidence{Prompt: prompt, Payloads: native}
	evidence.PerPayload, evidence.Live = liveSubagents(t, prompt, native, newWire())
	evidence.Replay = replaySubagents(t, path, newWire())
	return evidence
}

// RunningSplit returns the number of leading payloads whose observations leave
// at least one card running. A test that restarts caic mid-turn replays that
// prefix inside the container, holds, and lets the remaining recorded payloads
// settle the restored card from live records.
func (e *NativeSubagentEvidence) RunningSplit(t testing.TB) int {
	var observations []agent.NativeSubagent
	for index, group := range e.PerPayload {
		observations = append(observations, group...)
		if _, active := FoldNativeSubagents(observations); active > 0 {
			return index + 1
		}
	}
	t.Fatalf("native-subagent recording never observes a running card: %#v", e.Live)
	return 0
}

// Contract returns the contract this evidence fixture pins. Live parsing and
// task-log replay must agree before the contract is trusted.
func (e *NativeSubagentEvidence) Contract(t testing.TB) NativeSubagentContract {
	live := Contract(e.Live)
	if got := Contract(e.Replay); !got.Equal(live) {
		t.Fatalf("replay contract = %s, want the live contract %s", got, live)
	}
	return live
}

// NativeRecords returns a task log's native harness records as the harness
// wrote them, one per line, without caic's requests.
func NativeRecords(t testing.TB, path string) string {
	_, payloads, _ := nativePayloads(t, path)
	var b strings.Builder
	for _, p := range payloads {
		b.Write(p)
		b.WriteByte('\n')
	}
	return b.String()
}

// nativePayloads returns the prompt request a task log delivered, or nil, and
// its native harness payloads in file order. ok reports whether the prompt is
// the log's last client record: the client records before it are the session
// handshake. A client record after the prompt is a reply or a second turn,
// which neither a restart nor the smoke replay can deliver.
func nativePayloads(t testing.TB, path string) (prompt []byte, payloads [][]byte, ok bool) {
	var inputs int
	var delivering bool
	ok = true
	parser, err := agent.NewLogRecordParser(&Wire{
		Output: func(line []byte) ([]agent.Message, error) {
			payloads = append(payloads, append([]byte(nil), line...))
			return nil, nil
		},
		Input: func(line []byte) ([]agent.Message, error) {
			inputs++
			if prompt != nil {
				ok = false
			}
			if delivering {
				prompt = append([]byte(nil), line...)
			}
			return nil, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	for line := range logLines(t, path) {
		record, err := parser.ParseRecord(line)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		// The input a delivery start identifies follows it immediately.
		delivering = slices.ContainsFunc(record.Messages, func(m agent.TimedMessage) bool {
			s, isSystem := m.Message.(*agent.SystemMessage)
			return isSystem && s.Subtype == v4.SystemSubtypeInputDeliveryStarted
		})
	}
	if len(payloads) == 0 {
		t.Fatalf("%s has no native harness records", path)
	}
	if inputs > 0 && prompt == nil {
		ok = false
	}
	return prompt, payloads, ok
}

// logLines yields the non-blank physical records of the task log at path.
func logLines(t testing.TB, path string) iter.Seq[[]byte] {
	return func(yield func([]byte) bool) {
		file, err := os.Open(filepath.Clean(path))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := file.Close(); err != nil {
				t.Error(err)
			}
		})
		scanner := bufio.NewScanner(file)
		scanner.Buffer(make([]byte, 64*1024), 32<<20)
		for scanner.Scan() {
			if len(bytes.TrimSpace(scanner.Bytes())) == 0 {
				continue
			}
			if !yield(scanner.Bytes()) {
				return
			}
		}
		if err := scanner.Err(); err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
	}
}

// liveSubagents parses raw harness payloads exactly as a live session does and
// groups the observations by the payload that produced them.
func liveSubagents(t testing.TB, prompt []byte, payloads [][]byte, wire agent.WireFormat) (perPayload [][]agent.NativeSubagent, all []agent.NativeSubagent) {
	if prompt != nil {
		if _, err := wire.ParseInput(prompt); err != nil {
			t.Fatalf("live parse of the prompt request: %v", err)
		}
	}
	perPayload = make([][]agent.NativeSubagent, 0, len(payloads))
	for index, payload := range payloads {
		messages, err := wire.ParseOutput(payload)
		if err != nil {
			t.Fatalf("live parse of native record %d: %v", index, err)
		}
		group := NativeSubagents(messages)
		perPayload = append(perPayload, group)
		all = append(all, group...)
	}
	return perPayload, all
}

// replaySubagents parses every record of the task log at path through the
// task-log parser, which is the restart and settled-history path.
func replaySubagents(t testing.TB, path string, wire agent.WireFormat) []agent.NativeSubagent {
	parser, err := agent.NewLogRecordParser(wire)
	if err != nil {
		t.Fatal(err)
	}
	var out []agent.NativeSubagent
	for line := range logLines(t, path) {
		record, err := parser.ParseRecord(line)
		if err != nil {
			t.Fatalf("replay of %s: %v", path, err)
		}
		out = append(out, TimedNativeSubagents(record.Messages)...)
	}
	return out
}

// RestartNativeSubagents models a restart or relay adoption: the prompt
// request, if any, and history are replayed through the wire with their
// messages discarded, exactly like session reconnect, and the live tail then
// continues on that same wire. The returned observations are the tail's, and
// they must settle the same canonical identities the history produced.
func RestartNativeSubagents(t testing.TB, prompt []byte, history, tail [][]byte, wire agent.WireFormat) []agent.NativeSubagent {
	parser, err := agent.NewLogRecordParser(wire)
	if err != nil {
		t.Fatal(err)
	}
	if prompt != nil {
		if _, err := parser.ParseRecord(v3Record("input", prompt)); err != nil {
			t.Fatalf("replay of the prompt request: %v", err)
		}
	}
	for index, payload := range history {
		if _, err := parser.ParseRecord(v3Record("agent", payload)); err != nil {
			t.Fatalf("warm history record %d: %v", index, err)
		}
	}
	out := make([]agent.NativeSubagent, 0, len(tail))
	for index, payload := range tail {
		record, err := parser.ParseRecord(v3Record("agent", payload))
		if err != nil {
			t.Fatalf("live tail record %d: %v", index, err)
		}
		out = append(out, TimedNativeSubagents(record.Messages)...)
	}
	return out
}

// v3Record wraps one native payload in a canonical record of kind "agent" or
// "input". The framing preserves the native JSON bytes.
func v3Record(kind string, payload []byte) []byte {
	var buf bytes.Buffer
	buf.WriteString(`{"t":"` + kind + `","ts":1.000,"msg":`)
	buf.Write(payload)
	buf.WriteByte('}')
	return buf.Bytes()
}

// ParseNativeSubagents parses records through wire as a live session does and
// returns every native-subagent observation it emits, in order.
func ParseNativeSubagents[T string | []byte](t testing.TB, wire agent.WireFormat, records ...T) []agent.NativeSubagent {
	out := make([]agent.NativeSubagent, 0, len(records))
	for index, record := range records {
		messages, err := wire.ParseOutput([]byte(record))
		if err != nil {
			t.Fatalf("record %d: %v", index, err)
		}
		out = append(out, NativeSubagents(messages)...)
	}
	return out
}

// NativeSubagents returns the native-subagent observations among messages, in
// order.
func NativeSubagents(messages []agent.Message) []agent.NativeSubagent {
	var out []agent.NativeSubagent
	for _, message := range messages {
		if subagent, ok := message.(*agent.NativeSubagentMessage); ok {
			out = append(out, subagent.Subagent)
		}
	}
	return out
}

// TimedNativeSubagents returns the native-subagent observations among timed
// messages, such as one parsed task-log record's, in order.
func TimedNativeSubagents(messages []agent.TimedMessage) []agent.NativeSubagent {
	var out []agent.NativeSubagent
	for _, message := range messages {
		if subagent, ok := message.Message.(*agent.NativeSubagentMessage); ok {
			out = append(out, subagent.Subagent)
		}
	}
	return out
}

// FoldNativeSubagents folds observations into the canonical card set, exactly
// like the task-wide native-activity view does, and counts the cards still
// running. Unknown, paused, and terminal cards are not active.
func FoldNativeSubagents(observations []agent.NativeSubagent) (cards []agent.NativeSubagent, active int) {
	var timeline agent.NativeSubagentTimeline
	for i := range observations {
		timeline.Apply(&observations[i])
	}
	return timeline.Subagents(), timeline.Active()
}

// NativeSubagentContractCard is one card's harness-neutral shape. A boolean
// fact is true only when the harness reported it for that card.
type NativeSubagentContractCard struct {
	// Identity is the harness-native identity scheme, for example "claude:task".
	Identity string
	Scope    agent.NativeSubagentScope
	Status   agent.NativeSubagentStatus
	GroupID  bool
	// Background reports whether the harness launched the delegation detached
	// from the parent turn.
	Background bool
	ToolUseID  bool
	Label      bool
	Kind       bool
	Model      bool
	Effort     bool
	Prompt     bool
	Result     bool
}

// NativeSubagentContract is the harness-neutral shape one evidence fixture pins
// for a native-subagent scenario. It is what a caic-managed recording must
// reproduce: how many cards the harness reports, which harness-native identity
// scheme names each one, whether it is a single agent or an aggregate batch, how
// it settles, which optional facts the harness exposed, and the lifecycle
// vocabulary the harness actually reported.
//
// The contract deliberately excludes harness-owned values (native IDs, labels,
// prompts, results, timestamps) so a live recording can be compared with a
// minimized fixture without pretending the harness must say the same words.
type NativeSubagentContract struct {
	// Cards is the folded card set in first-observed order.
	Cards []NativeSubagentContractCard
	// Statuses lists the distinct observed lifecycle statuses in first-observed
	// order, ignoring observations the fold drops.
	Statuses []agent.NativeSubagentStatus
	// Active counts cards still running after folding.
	Active int
}

// Contract folds observations exactly like the task-wide native-activity view
// and projects them into the shape a fixture pins.
func Contract(observations []agent.NativeSubagent) NativeSubagentContract {
	cards, active := FoldNativeSubagents(observations)
	out := NativeSubagentContract{Active: active}
	for i := range cards {
		out.Cards = append(out.Cards, NativeSubagentContractCard{
			Identity:   nativeIdentityScheme(cards[i].ID),
			Scope:      cards[i].Scope,
			Status:     cards[i].Status,
			GroupID:    cards[i].GroupID != "",
			Background: cards[i].Background,
			ToolUseID:  cards[i].ToolUseID != "",
			Label:      cards[i].Label != "",
			Kind:       cards[i].Kind != "",
			Model:      cards[i].Model != "",
			Effort:     cards[i].Effort != "",
			Prompt:     cards[i].Prompt != "",
			Result:     cards[i].Result != "",
		})
	}
	for i := range observations {
		if observations[i].ID == "" {
			// The fold cannot correlate an observation without an identity.
			continue
		}
		if !slices.Contains(out.Statuses, observations[i].Status) {
			out.Statuses = append(out.Statuses, observations[i].Status)
		}
	}
	return out
}

// Equal reports whether two contracts pin the same observable facts.
func (c NativeSubagentContract) Equal(other NativeSubagentContract) bool {
	return c.Active == other.Active && slices.Equal(c.Cards, other.Cards) && slices.Equal(c.Statuses, other.Statuses)
}

// String renders the contract for failure messages.
func (c NativeSubagentContract) String() string {
	statuses := make([]string, 0, len(c.Statuses))
	for _, status := range c.Statuses {
		statuses = append(statuses, string(status))
	}
	parts := make([]string, 0, len(c.Cards))
	for _, card := range c.Cards {
		parts = append(parts, fmt.Sprintf("{identity:%s scope:%q status:%q group:%t background:%t tool:%t label:%t kind:%t model:%t effort:%t prompt:%t result:%t}",
			card.Identity, card.Scope, card.Status, card.GroupID, card.Background, card.ToolUseID, card.Label, card.Kind, card.Model, card.Effort, card.Prompt, card.Result))
	}
	return fmt.Sprintf("cards:[%s] statuses:[%s] active:%d", strings.Join(parts, " "), strings.Join(statuses, " "), c.Active)
}

// NativeSubagentEvidencePrompt returns the delegation prompt one evidence
// fixture was recorded with, so a live acceptance drives the identical request.
func NativeSubagentEvidencePrompt(t testing.TB, path string) string {
	parser, err := agent.NewLogRecordParser(&Wire{Output: func([]byte) ([]agent.Message, error) { return nil, nil }})
	if err != nil {
		t.Fatal(err)
	}
	for line := range logLines(t, path) {
		record, err := parser.ParseRecord(line)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		for _, message := range record.Messages {
			if meta, ok := message.Message.(*agent.MetaMessage); ok && meta.Prompt != "" {
				return meta.Prompt
			}
		}
	}
	t.Fatalf("%s has no caic_meta prompt", path)
	return ""
}

// nativeIdentityScheme returns the harness-native identity scheme of an ID, for
// example "claude:task" for "claude:task:agent-1".
func nativeIdentityScheme(id string) string {
	parts := strings.SplitN(id, ":", 3)
	if len(parts) < 2 {
		return id
	}
	return parts[0] + ":" + parts[1]
}
