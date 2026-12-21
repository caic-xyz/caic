// Tests Codex native-subagent correlation, concurrent child tool ownership, and commands that outlive their turn over recorded and synthetic app-server events.

package codex

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/maruel/genai/providers/codex"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/agenttest"
)

// collabItem builds one app-server item notification for a collab tool call.
func collabItem(method, tool, itemID string, receivers []string, prompt string, states map[string]codexAgentState) []byte {
	item := map[string]any{
		"id":     itemID,
		"type":   "collabAgentToolCall",
		"tool":   tool,
		"prompt": prompt,
	}
	item["senderThreadId"] = "parent"
	if len(receivers) > 0 {
		item["receiverThreadIds"] = receivers
	}
	if len(states) > 0 {
		item["agentsStates"] = states
	}
	data, err := json.Marshal(map[string]any{"method": method, "params": map[string]any{"item": item, "threadId": "t"}})
	if err != nil {
		panic(err)
	}
	return data
}

// activityItem builds one app-server sub-agent activity notification.
func activityItem(kind, itemID, agentThreadID string) []byte {
	return activityItemAt(kind, itemID, agentThreadID, "/root/work")
}

// activityItemAt builds one sub-agent activity with an explicit agent path.
func activityItemAt(kind, itemID, agentThreadID, agentPath string) []byte {
	item := map[string]any{
		"id":   itemID,
		"type": "subAgentActivity",
	}
	if kind != "" {
		item["kind"] = kind
	}
	if agentThreadID != "" {
		item["agentThreadId"] = agentThreadID
	}
	if agentPath != "" {
		item["agentPath"] = agentPath
	}
	data, err := json.Marshal(map[string]any{"method": "item/started", "params": map[string]any{"item": item, "threadId": "parent"}})
	if err != nil {
		panic(err)
	}
	return data
}

// threadStatusItem builds one app-server thread status notification.
func threadStatusItem(threadID, status string) []byte {
	data, err := json.Marshal(map[string]any{
		"method": "thread/status/changed",
		"params": map[string]any{"threadId": threadID, "status": map[string]any{"type": status}},
	})
	if err != nil {
		panic(err)
	}
	return data
}

// turnCompletedItem builds one app-server turn completion notification.
func turnCompletedItem(threadID, status string) []byte {
	data, err := json.Marshal(map[string]any{
		"method": "turn/completed",
		"params": map[string]any{"threadId": threadID, "turn": map[string]any{"id": "turn_1", "status": status}},
	})
	if err != nil {
		panic(err)
	}
	return data
}

type codexAgentState struct {
	Status  string  `json:"status"`
	Message *string `json:"message,omitzero"`
}

func TestCodexNativeSubagentAdapter(t *testing.T) {
	t.Parallel()
	t.Run("spawn maps receivers and states settle known threads", func(t *testing.T) {
		t.Parallel()
		wire := New("", nil).NewWire()
		spawn := collabItem("item/started", "spawnAgent", "item1", []string{"th1", "th2"}, "Do work", nil)
		msg := "child finished"
		done := collabItem("item/completed", "spawnAgent", "item1", nil, "", map[string]codexAgentState{
			"th1": {Status: "completed", Message: &msg},
			"th2": {Status: "errored"},
		})
		got := agenttest.ParseNativeSubagents(t, wire, spawn, done)
		byThread := map[string]agent.NativeSubagent{}
		for _, s := range got {
			byThread[s.ID] = s
		}
		if len(byThread) != 2 {
			t.Fatalf("lifecycles = %#v", got)
		}
		if s := byThread["codex:thread:th1"]; s.Status != agent.NativeSubagentStatusCompleted || s.Result != "child finished" || s.Prompt != "Do work" || s.GroupID != "item1" {
			t.Fatalf("th1 = %#v", s)
		}
		if s := byThread["codex:thread:th2"]; s.Status != agent.NativeSubagentStatusFailed {
			t.Fatalf("th2 = %#v", s)
		}
	})
	t.Run("wait and close never invent spawns", func(t *testing.T) {
		t.Parallel()
		wire := New("", nil).NewWire()
		wait := collabItem("item/started", "wait", "item2", nil, "", map[string]codexAgentState{
			"unknown-thread": {Status: "completed"},
		})
		if got := agenttest.ParseNativeSubagents(t, wire, wait); len(got) != 0 {
			t.Fatalf("wait produced %d cards, want 0: %#v", len(got), got)
		}
	})
	t.Run("restart settles the restored receiver identity", func(t *testing.T) {
		t.Parallel()
		// A restart or relay adoption replays the spawn through the wire before
		// the live stream continues, so the later agent state settles the same
		// thread identity instead of leaving the card running.
		history := collabItem("item/started", "spawnAgent", "item1", []string{"th1"}, "Do work", nil)
		tail := collabItem("item/completed", "wait", "item2", []string{"th1"}, "", map[string]codexAgentState{
			"th1": {Status: "completed", Message: new("done")},
		})
		warmWire := New("", nil).NewWire()
		restored := agenttest.ParseNativeSubagents(t, warmWire, history)
		if len(restored) != 1 || restored[0].Status != agent.NativeSubagentStatusUnknown {
			t.Fatalf("restored = %#v, want one spawned receiver", restored)
		}
		live := agenttest.RestartNativeSubagents(t, nil, [][]byte{history}, [][]byte{tail}, New("", nil).NewWire())
		observations := make([]agent.NativeSubagent, 0, len(restored)+len(live))
		observations = append(observations, restored...)
		observations = append(observations, live...)
		cards, active := agenttest.FoldNativeSubagents(observations)
		if len(cards) != 1 || cards[0].Status != agent.NativeSubagentStatusCompleted || active != 0 {
			t.Fatalf("cards = %#v active = %d, want one completed card after restart", cards, active)
		}
		if cards[0].ID != restored[0].ID {
			t.Fatalf("card ID = %q, want the restored identity %q", cards[0].ID, restored[0].ID)
		}
	})
	t.Run("activity kinds map to the reported lifecycle", func(t *testing.T) {
		t.Parallel()
		for _, test := range []struct {
			kind codex.SubAgentActivityKind
			want agent.NativeSubagentStatus
		}{
			{codex.SubAgentActivityKindStarted, agent.NativeSubagentStatusRunning},
			{codex.SubAgentActivityKindInteracted, agent.NativeSubagentStatusRunning},
			{codex.SubAgentActivityKindInterrupted, agent.NativeSubagentStatusInterrupted},
			{codex.SubAgentActivityKindCompleted, agent.NativeSubagentStatusCompleted},
			{"", agent.NativeSubagentStatusUnknown},
			{"reticulating", agent.NativeSubagentStatusUnknown},
		} {
			if got := subAgentActivityStatus(test.kind); got != test.want {
				t.Fatalf("subAgentActivityStatus(%q) = %q, want %q", test.kind, got, test.want)
			}
		}
	})
	t.Run("activity observations report only changed facts", func(t *testing.T) {
		t.Parallel()
		wire := New("", nil).NewWire()
		started := activityItem("started", "call_1", "th1")
		interacted := activityItem("interacted", "msg_1", "th1")
		interrupted := activityItem("interrupted", "msg_2", "th1")
		completed := activityItem("completed", "subagent-completed-1", "th1")
		got := agenttest.ParseNativeSubagents(t, wire, started, interacted, interrupted, completed)
		// interacted repeats running, and a terminal interruption cannot be
		// reopened by a later completion.
		want := []agent.NativeSubagentStatus{
			agent.NativeSubagentStatusRunning,
			agent.NativeSubagentStatusInterrupted,
		}
		if len(got) != len(want) {
			t.Fatalf("observations = %#v, want %d", got, len(want))
		}
		for i, observation := range got {
			if observation.Status != want[i] || observation.ID != "codex:thread:th1" {
				t.Fatalf("observation %d = %#v, want %q", i, observation, want[i])
			}
			if observation.Label != "work" {
				t.Fatalf("observation %d label = %q, want the harness agent name", i, observation.Label)
			}
		}
		// Only a started activity proves a spawn. An interaction, interruption, or
		// completion cannot invent an agent the wire has not seen start, and the
		// root thread must never become a card even though children interact with
		// it.
		if got := agenttest.ParseNativeSubagents(t, New("", nil).NewWire(), activityItem("", "call_1", "th1")); len(got) != 0 {
			t.Fatalf("unknown kind = %#v, want none without a spawn", got)
		}
		if got := agenttest.ParseNativeSubagents(t, New("", nil).NewWire(), activityItem("interacted", "msg_1", "th1")); len(got) != 0 {
			t.Fatalf("interaction without spawn = %#v, want none", got)
		}
		if got := agenttest.ParseNativeSubagents(t, New("", nil).NewWire(), activityItemAt("started", "call_1", "root", codexRootAgentPath)); len(got) != 0 {
			t.Fatalf("root activity = %#v, want none", got)
		}
		// A started activity is detached, so an active card can outlive the
		// parent turn.
		if got := agenttest.ParseNativeSubagents(t, New("", nil).NewWire(), activityItem("started", "call_1", "th1")); len(got) != 1 || !got[0].Background {
			t.Fatalf("started activity = %#v, want one background card", got)
		}
		// An activity without an agent thread identity cannot be correlated.
		if got := agenttest.ParseNativeSubagents(t, New("", nil).NewWire(), activityItem("started", "call_1", "")); len(got) != 0 {
			t.Fatalf("identity-less activity = %#v, want none", got)
		}
	})
	t.Run("restart settles the restored activity identity", func(t *testing.T) {
		t.Parallel()
		// Activities carry the agent thread ID on every kind, so a completion
		// after a restart settles the identity the history already shows.
		history := activityItem("started", "call_1", "th1")
		tail := activityItem("completed", "subagent-completed-1", "th1")
		restored := agenttest.ParseNativeSubagents(t, New("", nil).NewWire(), history)
		if len(restored) != 1 || restored[0].Status != agent.NativeSubagentStatusRunning {
			t.Fatalf("restored = %#v, want one running agent", restored)
		}
		live := agenttest.RestartNativeSubagents(t, nil, [][]byte{history}, [][]byte{tail}, New("", nil).NewWire())
		observations := make([]agent.NativeSubagent, 0, len(restored)+len(live))
		observations = append(observations, restored...)
		observations = append(observations, live...)
		cards, active := agenttest.FoldNativeSubagents(observations)
		if len(cards) != 1 || cards[0].Status != agent.NativeSubagentStatusCompleted || active != 0 {
			t.Fatalf("cards = %#v active = %d, want one completed agent after restart", cards, active)
		}
		if cards[0].ID != restored[0].ID {
			t.Fatalf("card ID = %q, want the restored identity %q", cards[0].ID, restored[0].ID)
		}
	})
	t.Run("activity spawns are settled by collaboration states", func(t *testing.T) {
		t.Parallel()
		// Both item types address the same agent by thread ID, so a wait that
		// reports agent state must settle a card the activity path created, and
		// vice versa.
		wire := New("", nil).NewWire()
		spawn := activityItem("started", "call_1", "th1")
		settle := collabItem("item/completed", "wait", "item2", []string{"th1"}, "", map[string]codexAgentState{
			"th1": {Status: "completed", Message: new("joke delivered")},
		})
		got := agenttest.ParseNativeSubagents(t, wire, spawn, settle)
		if len(got) != 2 || got[0].Status != agent.NativeSubagentStatusRunning || got[1].Status != agent.NativeSubagentStatusCompleted {
			t.Fatalf("observations = %#v, want running then completed", got)
		}
		if got[1].ID != got[0].ID || got[1].Result != "joke delivered" {
			t.Fatalf("settled = %#v, want the same identity with the reported message", got[1])
		}
		cards, active := agenttest.FoldNativeSubagents(got)
		if len(cards) != 1 || cards[0].Status != agent.NativeSubagentStatusCompleted || active != 0 {
			t.Fatalf("cards = %#v active = %d, want one settled agent", cards, active)
		}
		// The reverse order must correlate the same way.
		reversed := agenttest.ParseNativeSubagents(t, New("", nil).NewWire(), collabItem("item/completed", "spawnAgent", "item1", []string{"th2"}, "Do work", nil),
			activityItem("completed", "subagent-completed-1", "th2"))
		if len(reversed) != 2 || reversed[1].Status != agent.NativeSubagentStatusCompleted || reversed[0].ID != reversed[1].ID {
			t.Fatalf("reversed observations = %#v, want one settled agent", reversed)
		}
	})
	t.Run("resolved model and effort supersede the requested ones", func(t *testing.T) {
		t.Parallel()
		// A spawn call reports what the agent requested; the started activity
		// reports what Codex resolved, whichever order they arrive in.
		requested := func(method string) []byte {
			return []byte(`{"method":"` + method + `","params":{"item":{"id":"spawn","type":"collabAgentToolCall","tool":"spawnAgent","senderThreadId":"parent","receiverThreadIds":["th1"],"model":"gpt-requested","reasoningEffort":"low"},"threadId":"parent"}}`)
		}
		resolved := []byte(`{"method":"item/started","params":{"item":{"id":"spawn","type":"subAgentActivity","kind":"started","agentThreadId":"th1","agentPath":"/root/work","model":"gpt-resolved","reasoningEffort":"high"},"threadId":"parent"}}`)
		for name, lines := range map[string][][]byte{
			"resolved last":  {requested("item/started"), resolved},
			"resolved first": {resolved, requested("item/completed")},
		} {
			cards, _ := agenttest.FoldNativeSubagents(agenttest.ParseNativeSubagents(t, New("", nil).NewWire(), lines...))
			if len(cards) != 1 || cards[0].Model != "gpt-resolved" || cards[0].Effort != "high" {
				t.Errorf("%s: cards = %#v, want the resolved model and effort", name, cards)
			}
		}
		cards, _ := agenttest.FoldNativeSubagents(agenttest.ParseNativeSubagents(t, New("", nil).NewWire(), requested("item/started")))
		if len(cards) != 1 || cards[0].Model != "gpt-requested" || cards[0].Effort != "low" {
			t.Errorf("cards = %#v, want the requested model and effort before Codex resolves them", cards)
		}
	})
	t.Run("unknown agent states produce no cards", func(t *testing.T) {
		t.Parallel()
		// A coordination call only settles a thread the wire has already seen as a
		// spawn, so a completed state for an unknown thread produces no card.
		got := agenttest.ParseNativeSubagents(t, New("", nil).NewWire(), []byte(`{"method":"item/completed","params":{"item":{"id":"i","type":"collabAgentToolCall","tool":"spawnAgent","agentsStates":{"ghost":{"status":"completed"}}}}}`))
		if len(got) != 0 {
			t.Fatalf("unknown thread produced %d cards, want 0", len(got))
		}
	})
	t.Run("child thread lifecycle settles a spawned card", func(t *testing.T) {
		t.Parallel()
		// A spawned child's own thread status reports whether it is working.
		// Idle is resumable, so it stays non-terminal; a failed turn is terminal
		// and a later idle cannot reopen it. The root thread's status is ignored.
		got := agenttest.ParseNativeSubagents(t, New("", nil).NewWire(),
			activityItem("started", "call_1", "th1"),
			threadStatusItem("th1", "idle"),
			threadStatusItem("th1", "active"),
			threadStatusItem("th1", "idle"),
			turnCompletedItem("th1", "failed"),
			threadStatusItem("th1", "idle"),
		)
		want := []agent.NativeSubagentStatus{
			agent.NativeSubagentStatusRunning,
			agent.NativeSubagentStatusPaused,
			agent.NativeSubagentStatusRunning,
			agent.NativeSubagentStatusPaused,
			agent.NativeSubagentStatusFailed,
		}
		if len(got) != len(want) {
			t.Fatalf("observations = %#v, want %d", got, len(want))
		}
		for i, observation := range got {
			if observation.Status != want[i] || observation.ID != "codex:thread:th1" || !observation.Background {
				t.Fatalf("observation %d = %#v, want %q with a background card", i, observation, want[i])
			}
		}
		if got := agenttest.ParseNativeSubagents(t, New("", nil).NewWire(), threadStatusItem("parent", "active")); len(got) != 0 {
			t.Fatalf("root status = %#v, want no card", got)
		}
	})
	t.Run("child turn result never ends the parent turn", func(t *testing.T) {
		t.Parallel()
		wire := New("", nil).NewWire()
		if _, err := wire.ParseOutput([]byte(`{"jsonrpc":"2.0","method":"thread/started","params":{"thread":{"id":"parent"}}}`)); err != nil {
			t.Fatal(err)
		}
		// A child thread's completion is not the parent turn.
		msgs, err := wire.ParseOutput(turnCompletedItem("th1", "completed"))
		if err != nil {
			t.Fatal(err)
		}
		for _, message := range msgs {
			if _, ok := message.(*agent.ResultMessage); ok {
				t.Fatalf("child turn emitted a parent result: %#v", msgs)
			}
		}
		// The root thread's own completion still ends the parent turn.
		msgs, err = wire.ParseOutput(turnCompletedItem("parent", "completed"))
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, message := range msgs {
			if _, ok := message.(*agent.ResultMessage); ok {
				found = true
			}
		}
		if !found {
			t.Fatalf("parent turn result = %#v, want a ResultMessage", msgs)
		}
	})
}

func TestBackgroundCommand(t *testing.T) {
	t.Parallel()
	// Minimized from a task log: the agent ended its turn while its
	// unified-exec smoke test still ran, and Codex reported the process exit
	// 8 minutes later with the original turn ID.
	const (
		threadStarted = `{"method":"thread/started","params":{"thread":{"id":"thread-root"}}}`
		childStarted  = `{"method":"thread/started","params":{"thread":{"id":"thread-child","parentThreadId":"thread-root"}}}`
		started       = `{"method":"item/started","params":{"item":{"type":"commandExecution","id":"exec-smoke","command":"/bin/bash -lc 'go test -tags=smoke ./... > /tmp/smoke.log 2>&1'","cwd":"/src","processId":"3159","source":"unifiedExecStartup","status":"inProgress","aggregatedOutput":null,"exitCode":null,"durationMs":null},"threadId":"thread-root","turnId":"turn-1"}}`
		idle          = `{"method":"thread/status/changed","params":{"threadId":"thread-root","status":{"type":"idle"}}}`
		turnCompleted = `{"method":"turn/completed","params":{"threadId":"thread-root","turn":{"id":"turn-1","status":"completed"}}}`
		completed     = `{"method":"item/completed","params":{"item":{"type":"commandExecution","id":"exec-smoke","command":"/bin/bash -lc 'go test -tags=smoke ./... > /tmp/smoke.log 2>&1'","cwd":"/src","processId":"3159","source":"unifiedExecStartup","status":"completed","aggregatedOutput":null,"exitCode":0,"durationMs":1663959},"threadId":"thread-root","turnId":"turn-1"}}`
	)
	// feed returns, per line, the background commands and results in emission
	// order.
	feed := func(t *testing.T, lines ...string) ([][]string, []*agent.BackgroundCommandMessage) {
		wire := New("", nil).NewWire()
		kinds := make([][]string, len(lines))
		var commands []*agent.BackgroundCommandMessage
		for i, line := range lines {
			msgs, err := wire.ParseOutput([]byte(line))
			if err != nil {
				t.Fatalf("line %d: %v", i, err)
			}
			for _, msg := range msgs {
				switch m := msg.(type) {
				case *agent.BackgroundCommandMessage:
					kinds[i] = append(kinds[i], "command:"+string(m.Command.Status))
					commands = append(commands, m)
				case *agent.ResultMessage:
					kinds[i] = append(kinds[i], "result")
				}
			}
		}
		return kinds, commands
	}
	t.Run("OutlivesTurn", func(t *testing.T) {
		t.Parallel()
		kinds, commands := feed(t, threadStarted, started, idle, turnCompleted, completed)
		if !slices.Equal(kinds[3], []string{"result", "command:running"}) || !slices.Equal(kinds[4], []string{"command:completed"}) {
			t.Fatalf("kinds = %q, want the result, the command running, then completed", kinds)
		}
		running, done := commands[0].Command, commands[1].Command
		// Codex starts no turn when the process ends.
		if running.ID != "codex:exec:thread-root:exec-smoke" || running.ToolUseID != "exec-smoke" || running.Label != "/bin/bash -lc 'go test -tags=smoke ./... > /tmp/smoke.log 2>&1'" || running.Watch || running.WakesAgent {
			t.Fatalf("running = %#v, want the reported command, not waking the agent", running)
		}
		if done.ID != running.ID || done.ExitCode == nil || *done.ExitCode != 0 {
			t.Fatalf("completed = %#v, want exit code 0", done)
		}
	})
	t.Run("Failed", func(t *testing.T) {
		t.Parallel()
		// Minimized from a task log: the process was killed (143).
		failed := strings.Replace(strings.Replace(completed, `"status":"completed"`, `"status":"failed"`, 1), `"exitCode":0`, `"exitCode":143`, 1)
		_, commands := feed(t, threadStarted, started, turnCompleted, failed)
		if len(commands) != 2 || commands[1].Command.Status != agent.BackgroundCommandStatusFailed || commands[1].Command.ExitCode == nil || *commands[1].Command.ExitCode != 143 {
			t.Fatalf("commands = %#v, want a failed command with exit code 143", commands)
		}
	})
	t.Run("SettledInTurn", func(t *testing.T) {
		t.Parallel()
		if _, commands := feed(t, threadStarted, started, completed, turnCompleted); len(commands) != 0 {
			t.Fatalf("commands = %#v, want none for a command that ended in its turn", commands)
		}
	})
	t.Run("ReplayedStart", func(t *testing.T) {
		t.Parallel()
		// Minimized from a task log: a relay reattach replayed the start of
		// a command that then completed inside its turn.
		if _, commands := feed(t, threadStarted, started, started, completed, turnCompleted); len(commands) != 0 {
			t.Fatalf("commands = %#v, want none for a command that ended in its turn", commands)
		}
	})
	t.Run("ChildThread", func(t *testing.T) {
		t.Parallel()
		// Minimized from a task log: a child's command outlived the
		// child's turn and Codex reported its exit on the child thread.
		child := func(line string) string {
			return strings.ReplaceAll(line, `"threadId":"thread-root"`, `"threadId":"thread-child"`)
		}
		_, commands := feed(t, threadStarted, childStarted, child(started), child(turnCompleted), child(completed))
		if len(commands) != 2 || commands[0].Command.Status != agent.BackgroundCommandStatusRunning || commands[1].Command.Status != agent.BackgroundCommandStatusCompleted {
			t.Fatalf("commands = %#v, want the child command running, then completed", commands)
		}
		for _, m := range commands {
			if m.Command.ID != "codex:exec:thread-child:exec-smoke" || !m.Source.IsChild() || m.Source.ThreadID != "thread-child" {
				t.Fatalf("command = %#v from %#v, want the child's thread-qualified card", m.Command, m.Source)
			}
		}
	})
}

func TestCodexWaitLabel(t *testing.T) {
	t.Parallel()
	// Codex names no receiver for wait; the label counts the subagents
	// running when it starts. Minimized from task logs.
	for _, tc := range []struct {
		name   string
		before [][]byte
		detail string
		target string
	}{
		{"none running", nil, "", ""},
		{"one running", [][]byte{activityItemAt("started", "spawn1", "th1", "/root/review")}, "review", "codex:thread:th1"},
		{"two running", [][]byte{activityItemAt("started", "spawn1", "th1", "/root/review"), activityItemAt("started", "spawn2", "th2", "/root/fix")}, "2 running agents", ""},
		{"paused agent", [][]byte{activityItemAt("started", "spawn1", "th1", "/root/review"), threadStatusItem("th1", "idle")}, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wire := New("", nil).NewWire()
			agenttest.ParseNativeSubagents(t, wire, tc.before...)
			msgs, err := wire.ParseOutput(collabItem("item/started", "wait", "wait1", nil, "", nil))
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range msgs {
				use, ok := m.(*agent.ToolUseMessage)
				if !ok {
					continue
				}
				if use.Detail != tc.detail || use.InputView.BackgroundID != tc.target {
					t.Fatalf("use = %#v, want detail %q and target %q", use, tc.detail, tc.target)
				}
				return
			}
			t.Fatalf("msgs = %#v, want a wait tool use", msgs)
		})
	}
}

// TestNativeSubagentJokeEvidence replays the Codex 0.177.3 recording of the
// standardized delegation request. The recording carries the spawn as a
// sub-agent activity item, the child thread's idle and active status changes,
// the completed activity, and the receiverless collaboration wait that must
// never produce a card, so the canonical result is one agent that runs, pauses,
// resumes, and completes.
func TestNativeSubagentJokeEvidence(t *testing.T) {
	t.Parallel()
	evidence := agenttest.LoadNativeSubagentEvidence(t, "testdata/native-subagent-joke.jsonl", func() agent.WireFormat {
		return New("", nil).NewWire()
	})

	// The started activity proves the agent runs, the child thread's idle and
	// active status pause and resume it, and the completed activity settles it.
	// The receiverless wait is not evidence of anything.
	want := []agent.NativeSubagentStatus{
		agent.NativeSubagentStatusRunning,
		agent.NativeSubagentStatusPaused,
		agent.NativeSubagentStatusRunning,
		agent.NativeSubagentStatusCompleted,
	}
	for _, test := range []struct {
		name         string
		observations []agent.NativeSubagent
	}{
		{"live", evidence.Live},
		{"replay", evidence.Replay},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if len(test.observations) != len(want) {
				t.Fatalf("observations = %#v, want %d", test.observations, len(want))
			}
			for i, observation := range test.observations {
				if observation.Status != want[i] {
					t.Fatalf("observation %d status = %q, want %q", i, observation.Status, want[i])
				}
			}
			cards, active := agenttest.FoldNativeSubagents(test.observations)
			if len(cards) != 1 {
				t.Fatalf("cards = %#v, want one native agent", cards)
			}
			card := cards[0]
			if card.ID != "codex:thread:01a293ea-24d6-78b2-9927-e7ba71c2990e" {
				t.Fatalf("identity = %#v, want the reported agent thread", card)
			}
			if card.Label != "readme_joke" || card.ToolUseID != "call_c691bfbd887a4a4ca73265f2a2fee9bb" {
				t.Fatalf("metadata = %#v, want the harness-provided agent name and spawn call", card)
			}
			if card.Status != agent.NativeSubagentStatusCompleted || active != 0 {
				t.Fatalf("outcome = %#v active = %d, want a settled agent", card, active)
			}
			if !card.Background {
				t.Fatalf("card = %#v, want a detached agent", card)
			}
		})
	}
}

// TestNativeSubagentModelEvidence replays records minimized from a recorded
// multi-agent task. Codex reports the child's resolved model and effort only on
// its started activity. Later activities omit both, so the settled card must
// keep them.
func TestNativeSubagentModelEvidence(t *testing.T) {
	t.Parallel()
	evidence := agenttest.LoadNativeSubagentEvidence(t, "testdata/multi-agent-children-excerpt.jsonl", func() agent.WireFormat {
		return New("", nil).NewWire()
	})
	contract := evidence.Contract(t)
	for _, card := range contract.Cards {
		if !card.Model || !card.Effort {
			t.Fatalf("contract = %s, want the reported model and effort on every card", contract)
		}
	}
	for _, test := range []struct {
		name         string
		observations []agent.NativeSubagent
	}{
		{"live", evidence.Live},
		{"replay", evidence.Replay},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			cards, active := agenttest.FoldNativeSubagents(test.observations)
			if len(cards) != 2 || active != 0 {
				t.Fatalf("cards = %#v active = %d, want two settled agents", cards, active)
			}
			for _, card := range cards {
				if card.Model != "gpt-6.2-sol" || card.Effort != "medium" || card.Status != agent.NativeSubagentStatusCompleted {
					t.Fatalf("card = %#v, want the completed agent's reported model and effort", card)
				}
			}
		})
	}
}

// TestConcurrentChildToolsEvidence pins a seven-record excerpt of a
// local Codex task. The command and IDs are sanitized; the notification ordering,
// enclosing actor, child tool failure and suppressed child completion remain.
func TestConcurrentChildToolsEvidence(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("testdata/concurrent-child-tools-excerpt.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	for _, physical := range []bool{false, true} {
		t.Run("physical="+strconv.FormatBool(physical), func(t *testing.T) {
			t.Parallel()
			wire := New("", nil).NewWire()
			parser, err := agent.NewLogRecordParser(wire)
			if err != nil {
				t.Fatal(err)
			}
			var messages []agent.Message
			for line := range bytes.SplitSeq(bytes.TrimSpace(data), []byte{'\n'}) {
				if !physical {
					var raw struct {
						Kind    string         `json:"t"`
						Message jsontext.Value `json:"msg"`
					}
					if err := json.Unmarshal(line, &raw); err != nil {
						t.Fatal(err)
					}
					if raw.Kind != "agent" {
						continue
					}
					msgs, err := wire.ParseOutput(raw.Message)
					if err != nil {
						t.Fatal(err)
					}
					messages = append(messages, msgs...)
				} else {
					record, err := parser.ParseRecord(line)
					if err != nil {
						t.Fatal(err)
					}
					for _, timed := range record.Messages {
						messages = append(messages, timed.Message)
					}
				}
			}
			var starts, results, output, usage, observations int
			for _, m := range messages {
				switch m := m.(type) {
				case *agent.InitMessage, *agent.MetaMessage:
					continue
				case *agent.RawMessage:
					continue
				case *agent.NativeSubagentMessage:
					observations++
					if m.Subagent.ID != "codex:thread:child" || m.Source.IsChild() || m.Source.ThreadID != "root" {
						t.Fatalf("actor confused with subject: %+v", m)
					}
					continue
				case *agent.ToolUseMessage:
					starts++
				case *agent.ToolResultMessage:
					results++
				case *agent.ToolOutputDeltaMessage:
					output++
				case *agent.UsageMessage:
					usage++
					if m.ReportedModel != "" {
						t.Fatalf("unknown child model guessed from parent: %q", m.ReportedModel)
					}
				case *agent.ResultMessage:
					t.Fatal("child completion escaped as parent result")
				}
				s := m.Provenance()
				if s.AgentID != "codex:thread:child" || s.ThreadID != "child" || s.TurnID != "child-turn" || s.RootThreadID != "root" {
					t.Fatalf("lost child source on %T: %+v", m, s)
				}
			}
			if starts != 1 || results != 1 || output != 1 || usage != 1 || observations != 1 {
				t.Fatalf("events starts=%d results=%d output=%d usage=%d cards=%d", starts, results, output, usage, observations)
			}
			// Reusing this warmed wire proves child completion did not consume
			// accumulated usage while the parent is still in flight.
			msgs, err := wire.ParseOutput([]byte(`{"method":"turn/completed","params":{"threadId":"root","turn":{"id":"root-turn","status":"completed"}}}`))
			if err != nil {
				t.Fatal(err)
			}
			if len(msgs) != 1 {
				t.Fatalf("root result = %v", msgs)
			}
			r, ok := msgs[0].(*agent.ResultMessage)
			if !ok {
				t.Fatalf("root result type = %T", msgs[0])
			}
			if r.Source.IsChild() || r.Usage.InputTokens != 10 || r.Usage.OutputTokens != 2 {
				t.Fatalf("root usage is not inclusive: %+v", r)
			}
		})
	}
}
