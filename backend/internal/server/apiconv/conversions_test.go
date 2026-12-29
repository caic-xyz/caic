// Tests conversions between backend domain values and API v2 DTOs.

package apiconv

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	logv4 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/agenttest"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	"github.com/caic-xyz/caic/backend/internal/forge"
	"github.com/caic-xyz/caic/backend/internal/repo"
	"github.com/caic-xyz/caic/backend/internal/runtime"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	"github.com/caic-xyz/caic/backend/internal/task"
	"github.com/caic-xyz/caic/backend/internal/task/taskrun"
	"github.com/caic-xyz/caic/backend/internal/task/taskrun/taskruntest"
	"github.com/caic-xyz/caic/backend/internal/usage"
	"github.com/maruel/apisdkgen/apidto"
	"github.com/maruel/ksid"
)

func TestTaskBackgroundItems(t *testing.T) {
	t.Parallel()
	t.Run("shortens multiline and long labels", func(t *testing.T) {
		t.Parallel()
		at := time.Date(2026, 7, 8, 12, 0, 0, 0, time.UTC)
		got := taskBackgroundItems([]taskrun.BackgroundItem{
			{Kind: taskrun.BackgroundKindCommand, Label: "cat <<EOF\r\n" + strings.Repeat("private output\n", 100), StartedAt: at},
			{Kind: taskrun.BackgroundKindAgent, Label: strings.Repeat("🌱", 40), AgentKind: "Explore", StartedAt: at},
		})
		want := []v2.TaskBackgroundItem{
			{Kind: v2.TaskBackgroundItemKindAgent, Label: strings.Repeat("🌱", 23) + "…", AgentKind: "Explore", StartedAt: apidto.FromTime(at)},
			{Kind: v2.TaskBackgroundItemKindCommand, Label: "cat <<EOF…"},
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("background preview = %+v, want %+v", got, want)
		}
	})
	t.Run("keeps agents in a crowded preview", func(t *testing.T) {
		t.Parallel()
		items := make([]taskrun.BackgroundItem, 8)
		for i := range items[:7] {
			items[i] = taskrun.BackgroundItem{Kind: taskrun.BackgroundKindCommand, Label: "Run checks"}
		}
		items[7] = taskrun.BackgroundItem{Kind: taskrun.BackgroundKindAgent, ID: "agent-1"}
		got := taskBackgroundItems(items)
		if len(got) != 6 || got[0].Kind != v2.TaskBackgroundItemKindAgent || got[0].Label != "agent-1" {
			t.Fatalf("background preview = %+v, want six items including the agent ID first", got)
		}
	})
}

func mustNewTask(t testing.TB, id ksid.ID, prompt agent.Prompt) *taskrun.Task {
	tk, err := taskrun.NewTask(id, prompt, harness.Claude, "", "", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	return tk
}

func TestAgentHarness(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		harness v2.Harness
		want    harness.Name
	}{
		{v2.HarnessAntigravity, harness.Antigravity},
		{v2.HarnessClaude, harness.Claude},
		{v2.HarnessCodex, harness.Codex},
		{v2.HarnessDsh, harness.Dsh},
		{v2.HarnessOpenCode, harness.OpenCode},
		{v2.HarnessPi, harness.Pi},
	} {
		got, err := AgentHarness(test.harness)
		if err != nil {
			t.Fatal(err)
		}
		if got != test.want {
			t.Errorf("AgentHarness(%q) = %q, want %q", test.harness, got, test.want)
		}
	}
	if _, err := AgentHarness(v2.Harness("other")); err == nil {
		t.Error("AgentHarness(other) error = nil, want error")
	}
}

func TestForgeCheck(t *testing.T) {
	t.Parallel()

	queuedAt := time.Date(2026, time.June, 1, 10, 30, 0, 0, time.UTC)
	check := &forge.Check{
		Name:        "test",
		Owner:       "caic-xyz",
		Repo:        "caic",
		RunID:       12,
		JobID:       34,
		Status:      forge.CheckRunStatusCompleted,
		Conclusion:  forge.CheckRunConclusionSuccess,
		QueuedAt:    queuedAt,
		StartedAt:   queuedAt.Add(time.Minute),
		CompletedAt: queuedAt.Add(3 * time.Minute),
	}
	want := v2.ForgeCheck{
		Name:        "test",
		Owner:       "caic-xyz",
		Repo:        "caic",
		RunID:       12,
		JobID:       34,
		Status:      v2.CheckStatusCompleted,
		Conclusion:  v2.CheckConclusionSuccess,
		QueuedAt:    apidto.FromTime(queuedAt),
		StartedAt:   apidto.FromTime(queuedAt.Add(time.Minute)),
		CompletedAt: apidto.FromTime(queuedAt.Add(3 * time.Minute)),
	}
	got, err := ForgeCheck(check)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Errorf("ForgeCheck() = %#v, want %#v", got, want)
	}
	check.Status = forge.CheckRunStatus("other")
	if _, err := ForgeCheck(check); err == nil {
		t.Error("ForgeCheck(other status) error = nil, want error")
	}
}

func TestCIStatus(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		status forge.CIStatus
		want   v2.CIStatus
	}{
		{forge.CIStatusNone, ""},
		{forge.CIStatusPending, v2.CIStatusPending},
		{forge.CIStatusSuccess, v2.CIStatusSuccess},
		{forge.CIStatusFailure, v2.CIStatusFailure},
	} {
		got, err := CIStatus(test.status)
		if err != nil {
			t.Fatal(err)
		}
		if got != test.want {
			t.Errorf("CIStatus(%q) = %q, want %q", test.status, got, test.want)
		}
	}
	if _, err := CIStatus(forge.CIStatus("other")); err == nil {
		t.Error("CIStatus(other) error = nil, want error")
	}
}

func TestDiffStat(t *testing.T) {
	t.Parallel()

	if got := DiffStat(nil); got != nil {
		t.Errorf("DiffStat(nil) = %#v, want nil", got)
	}
	diff := logv4.DiffStat{{Path: "main.go", LinesAdded: 3, LinesDeleted: 1, Binary: true, OldSize: 1024, NewSize: 4096}}
	want := v2.DiffStat{{Path: "main.go", LinesAdded: 3, LinesDeleted: 1, OldSize: 1024, NewSize: 4096}}
	if got := DiffStat(diff); !reflect.DeepEqual(got, want) {
		t.Errorf("DiffStat() = %#v, want %#v", got, want)
	}
}

func TestRepoStates(t *testing.T) {
	t.Parallel()
	t.Run("nil", func(t *testing.T) {
		t.Parallel()
		if got := RepoStates(nil, nil); got != nil {
			t.Errorf("RepoStates(nil) = %#v, want nil", got)
		}
	})

	t.Run("fills repository names and drops unmatched indexes", func(t *testing.T) {
		t.Parallel()
		repos := []v2.TaskRepo{{Name: "caic"}, {Name: "genai"}}
		states := []logv4.RepoState{
			{RepoIndex: 0, Branch: "caic-3", Ahead: 2, Behind: 1, ChangedFiles: 4, ChangedSubmodules: 1, LinesAdded: 10, LinesDeleted: 3, UncommittedFiles: 2, Conflicts: 1, Operation: "merge",
				SubmoduleStats: []logv4.SubmoduleDiffStat{{Path: "deps/caic", Files: 2, Added: 8, Deleted: 1}}},
			{RepoIndex: 5, Branch: "orphan"},
		}
		want := []v2.GitRepositoryState{{
			Name:              "caic",
			Branch:            "caic-3",
			Ahead:             2,
			Behind:            1,
			ChangedFiles:      4,
			ChangedSubmodules: 1,
			SubmoduleStats:    []v2.SubmoduleDiffStat{{Path: "deps/caic", Files: 2, Added: 8, Deleted: 1}},
			LinesAdded:        10,
			LinesDeleted:      3,
			UncommittedFiles:  2,
			Conflicts:         1,
			Operation:         "merge",
		}}
		if got := RepoStates(states, repos); !reflect.DeepEqual(got, want) {
			t.Errorf("RepoStates() = %#v, want %#v", got, want)
		}
	})

	t.Run("all indexes unmatched", func(t *testing.T) {
		t.Parallel()
		states := []logv4.RepoState{{RepoIndex: 5, Branch: "orphan"}}
		if got := RepoStates(states, []v2.TaskRepo{{Name: "caic"}}); got != nil {
			t.Errorf("RepoStates() = %#v, want nil", got)
		}
	})
}

func TestForgePRState(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		state forge.PRState
		want  v2.ForgePRState
	}{
		{forge.PRStateOpen, v2.ForgePRStateOpen},
		{forge.PRStateClosed, v2.ForgePRStateClosed},
		{forge.PRStateMerged, v2.ForgePRStateMerged},
		{"", ""},
	} {
		got, err := ForgePRState(test.state)
		if err != nil {
			t.Fatal(err)
		}
		if got != test.want {
			t.Errorf("ForgePRState(%q) = %q, want %q", test.state, got, test.want)
		}
	}
	if _, err := ForgePRState(forge.PRState("other")); err == nil {
		t.Error("ForgePRState(other) error = nil, want error")
	}
}

func TestHarness(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		harness harness.Name
		want    v2.Harness
	}{
		{harness.Antigravity, v2.HarnessAntigravity},
		{harness.Claude, v2.HarnessClaude},
		{harness.Codex, v2.HarnessCodex},
		{harness.Dsh, v2.HarnessDsh},
		{harness.OpenCode, v2.HarnessOpenCode},
		{harness.Pi, v2.HarnessPi},
	} {
		got, err := Harness(test.harness)
		if err != nil {
			t.Fatal(err)
		}
		if got != test.want {
			t.Errorf("Harness(%q) = %q, want %q", test.harness, got, test.want)
		}
	}
	if _, err := Harness(harness.Name("other")); err == nil {
		t.Error("Harness(other) error = nil, want error")
	}
}

func TestParseHarness(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name string
		want v2.Harness
	}{
		{string(harness.Antigravity), v2.HarnessAntigravity},
		{string(harness.Claude), v2.HarnessClaude},
		{string(harness.Codex), v2.HarnessCodex},
		{string(harness.Dsh), v2.HarnessDsh},
		{string(harness.OpenCode), v2.HarnessOpenCode},
		{string(harness.Pi), v2.HarnessPi},
	} {
		got, err := ParseHarness(test.name)
		if err != nil {
			t.Fatal(err)
		}
		if got != test.want {
			t.Errorf("ParseHarness(%q) = %q, want %q", test.name, got, test.want)
		}
	}
	if _, err := ParseHarness("other"); err == nil {
		t.Error("ParseHarness(other) error = nil, want error")
	}
}

func TestRepoForge(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		forge forge.Kind
		want  v2.Forge
	}{
		{"", ""},
		{forge.KindGitHub, v2.ForgeGitHub},
		{forge.KindGitLab, v2.ForgeGitLab},
	} {
		got, err := RepoForge(test.forge)
		if err != nil {
			t.Fatal(err)
		}
		if got != test.want {
			t.Errorf("RepoForge(%q) = %q, want %q", test.forge, got, test.want)
		}
	}
	if _, err := RepoForge(forge.Kind("other")); err == nil {
		t.Error("RepoForge(other) error = nil, want error")
	}
}

func TestSafetyIssues(t *testing.T) {
	t.Parallel()

	if got := SafetyIssues(nil); got != nil {
		t.Errorf("SafetyIssues(nil) = %#v, want nil", got)
	}
	issues := []repo.SafetyIssue{{File: "secret.env", Kind: "secret", Detail: "possible credential"}}
	want := []v2.SafetyIssue{{File: "secret.env", Kind: "secret", Detail: "possible credential"}}
	if got := SafetyIssues(issues); !reflect.DeepEqual(got, want) {
		t.Errorf("SafetyIssues() = %#v, want %#v", got, want)
	}
}

func TestStatsEvent(t *testing.T) {
	t.Parallel()

	ts := time.Date(2026, time.March, 20, 10, 30, 0, 0, time.UTC)
	stats := &runtime.Stats{Ts: ts, CPUPerc: 12.5, CPUCeiling: 1.5, CPUQuota: new(2.5), RuntimeCPUs: 8, MemUsed: 100, MemLimit: 200, MemPerc: 50, NetRx: 300, NetTx: 400, BlockRead: 500, BlockWrite: 600, DiskUsed: 700}
	want := v2.EventStats{
		Ts: ts.UnixMilli(), CPUPerc: 12.5, CPUCeiling: new(1.5), CPUQuota: new(2.5), RuntimeCPUs: new(8), MemUsed: 100, MemLimit: 200,
		MemPerc: 50, NetRx: 300, NetTx: 400, BlockRead: 500, BlockWrite: 600, DiskUsed: 700,
	}
	if got := Stats(stats); !reflect.DeepEqual(got, want) {
		t.Errorf("StatsEvent() = %#v, want %#v", got, want)
	}
	stats.CPUQuota = new(0.0)
	stats.CPUError = "runtime CPU info unavailable"
	got := Stats(stats)
	if got.CPUQuota == nil || *got.CPUQuota != 0 || got.CPUCeiling == nil || *got.CPUCeiling != 1.5 || got.CPUError != "runtime CPU info unavailable" {
		t.Fatalf("configured ceiling with unrestricted quota = %+v", got)
	}
	got = Stats(&runtime.Stats{})
	if got.CPUCeiling != nil || got.CPUQuota != nil || got.RuntimeCPUs != nil {
		t.Fatalf("unknown observations must be null: %+v", got)
	}
}

func TestTaskState(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		state task.State
		want  v2.TaskState
	}{
		{task.StatePending, v2.TaskStatePending},
		{task.StateBranching, v2.TaskStateBranching},
		{task.StateProvisioning, v2.TaskStateProvisioning},
		{task.StateStarting, v2.TaskStateStarting},
		{task.StateRunning, v2.TaskStateRunning},
		{task.StateWaiting, v2.TaskStateWaiting},
		{task.StateAsking, v2.TaskStateAsking},
		{task.StateHasPlan, v2.TaskStateHasPlan},
		{task.StateStopping, v2.TaskStateStopping},
		{task.StateStopped, v2.TaskStateStopped},
		{task.StatePurging, v2.TaskStatePurging},
		{task.StateCrashed, v2.TaskStateCrashed},
		{task.StateFailed, v2.TaskStateFailed},
		{task.StatePurged, v2.TaskStatePurged},
	} {
		got, err := TaskState(test.state)
		if err != nil {
			t.Fatal(err)
		}
		if got != test.want {
			t.Errorf("TaskState(%q) = %q, want %q", test.state, got, test.want)
		}
	}
	if _, err := TaskState(task.State("bogus")); err == nil {
		t.Error("TaskState(bogus) error = nil, want error")
	}
}

func TestTask(t *testing.T) {
	t.Parallel()
	t.Run("ResourceUsage", func(t *testing.T) {
		t.Parallel()
		tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "test"})
		got, err := Task(&TaskInput{Task: tk, Snapshot: tk.Snapshot()})
		if err != nil || got.ResourceUsage != nil {
			t.Fatalf("unsampled resource usage = %+v, %v", got.ResourceUsage, err)
		}
		tk.PushStats(tk.RuntimeInstanceID(), &runtime.Stats{Ts: time.Unix(123, 0), CPUPerc: 160, CPUCeiling: 2, MemUsed: 900, MemLimit: 1000})
		got, err = Task(&TaskInput{Task: tk, Snapshot: tk.Snapshot()})
		if err != nil {
			t.Fatal(err)
		}
		s := got.ResourceUsage
		if s == nil || s.Ts != 123000 || s.CPUPerc != 160 || s.CPUCeiling == nil || *s.CPUCeiling != 2 || s.MemUsed != 900 || s.MemLimit != 1000 {
			t.Fatalf("resource usage = %+v", s)
		}
	})
	t.Run("CPUThrottleWithoutResourceUsage", func(t *testing.T) {
		t.Parallel()
		tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "test"})
		id := runtime.NewID("docker", "container")
		tk.SetRuntimeConnectionInfo(id, runtime.ConnectionTarget{}, "", 0)
		tk.SetCPUThrottled(id, true)
		got, err := Task(&TaskInput{Task: tk, Snapshot: tk.Snapshot()})
		if err != nil || !got.CPUThrottled || got.ResourceUsage != nil {
			t.Fatalf("throttle = %t, resources = %+v, err = %v", got.CPUThrottled, got.ResourceUsage, err)
		}
	})
	t.Run("NativeContextOccupancy", func(t *testing.T) {
		t.Parallel()
		zero := 0
		tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "test"})
		tk.SeedTimelineParts(nil, agenttest.TimedMessages([]agent.Message{
			&agent.UsageMessage{Usage: agent.Usage{InputTokens: 123, CacheReadInputTokens: 456}},
			&agent.UsageMessage{ContextUsed: &zero},
		}), nil)
		got, err := Task(&TaskInput{Task: tk, Snapshot: tk.Snapshot()})
		if err != nil {
			t.Fatal(err)
		}
		if got.ContextUsed == nil || *got.ContextUsed != 0 || got.ActiveInputTokens != 123 || got.ActiveCacheReadTokens != 456 {
			t.Fatalf("context/usage = %+v", got)
		}
		encoded, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]jsontext.Value
		if err := json.Unmarshal(encoded, &fields); err != nil {
			t.Fatal(err)
		}
		if string(fields["contextUsed"]) != "0" {
			t.Fatalf("contextUsed = %s", fields["contextUsed"])
		}
	})
	t.Run("UnmappedRepos", func(t *testing.T) {
		t.Parallel()
		tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "test"})
		tk.SeedTimelineParts(nil, agenttest.TimedMessages([]agent.Message{
			agent.NewUnmappedReposMessage([]logv4.UnmappedRepo{
				{ContainerPath: "/home/user/src/parser", URL: "git@example.com:org/parser.git", Branch: "fix", Changed: 1, Stashes: 2, AtRisk: true},
				{ContainerPath: "/home/user/src/broken", Error: "fatal: bad object HEAD", AtRisk: true},
			}),
		}), nil)
		got, err := Task(&TaskInput{Task: tk, Snapshot: tk.Snapshot()})
		if err != nil {
			t.Fatal(err)
		}
		encoded, err := json.Marshal(got.UnmappedRepos)
		if err != nil {
			t.Fatal(err)
		}
		want := `[{"containerPath":"/home/user/src/parser","url":"https://example.com/org/parser","branch":"fix","changed":1,"untracked":0,"unpushed":0,"stashes":2,"atRisk":true},` +
			`{"containerPath":"/home/user/src/broken","error":"fatal: bad object HEAD","changed":0,"untracked":0,"unpushed":0,"stashes":0,"atRisk":true}]`
		if string(encoded) != want {
			t.Fatalf("unmappedRepos =\n%s\nwant\n%s", encoded, want)
		}
		purged := tk.Snapshot()
		purged.State = task.StatePurged
		got, err = Task(&TaskInput{Task: tk, Snapshot: purged})
		if err != nil {
			t.Fatal(err)
		}
		if got.UnmappedRepos != nil {
			t.Fatalf("purged task unmappedRepos = %+v, want none", got.UnmappedRepos)
		}
	})
	t.Run("CostKnown", func(t *testing.T) {
		t.Parallel()
		tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "test"})
		got, err := Task(&TaskInput{Task: tk, Snapshot: tk.Snapshot()})
		if err != nil {
			t.Fatal(err)
		}
		if got.CostKnown {
			t.Fatal("unreported cost became known")
		}
		unknownZero := tk.Snapshot()
		unknownZero.CostKnown = true
		got, err = Task(&TaskInput{Task: tk, Snapshot: unknownZero})
		if err != nil {
			t.Fatal(err)
		}
		if !got.CostKnown || got.CostUSD != 0 {
			t.Fatalf("known zero cost = %+v", got)
		}
		zeroProof := unknownZero
		zeroProof.CostKnown = true
		zeroProof.CostComplete = true
		conflicting := &task.Result{State: task.StatePurged, CostKnown: true, CostUSD: .25}
		projected, err := Task(&TaskInput{Task: tk, Snapshot: zeroProof, Result: conflicting})
		if err != nil || !projected.CostKnown || projected.CostUSD != .25 || projected.CostComplete {
			t.Fatalf("zero proof certified a different stored amount: %+v %v", projected, err)
		}

		result := &task.Result{State: task.StatePurged, CostKnown: true}
		got, err = Task(&TaskInput{Task: tk, Snapshot: tk.Snapshot(), Result: result})
		if err != nil {
			t.Fatal(err)
		}
		if !got.CostKnown {
			t.Fatal("result-known cost was dropped")
		}
	})
	t.Run("CurrentPlanUsesCapturedSnapshot", func(t *testing.T) {
		t.Parallel()
		tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "test"})
		messages := []agent.Message{
			&agent.ToolUseMessage{ToolUseID: "write", Name: "Write", Input: []byte(`{"file_path":"/home/user/.claude/plans/p.md","content":"first plan"}`)},
			&agent.ToolUseMessage{ToolUseID: "root-exit", Name: "ExitPlanMode"},
			agent.ContextCleared(),
		}
		tk.SeedTimelineParts(nil, agenttest.TimedMessages(messages[:2]), nil)
		snapshot := tk.Snapshot()
		tk = mustNewTask(t, tk.ID, tk.InitialPrompt)
		tk.SeedTimelineParts(nil, agenttest.TimedMessages(messages), nil)
		captured, err := Task(&TaskInput{Task: tk, Snapshot: snapshot})
		if err != nil {
			t.Fatal(err)
		}
		if captured.CurrentPlan == nil || captured.CurrentPlan.ToolUseID != "root-exit" || captured.CurrentPlan.Content != "first plan" {
			t.Fatalf("captured plan = %+v", captured.CurrentPlan)
		}
		current, err := Task(&TaskInput{Task: tk, Snapshot: tk.Snapshot()})
		if err != nil {
			t.Fatal(err)
		}
		if current.CurrentPlan != nil {
			t.Fatalf("cleared plan = %+v", current.CurrentPlan)
		}
	})
	t.Run("OverageDoesNotBlock", func(t *testing.T) {
		t.Parallel()
		tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "test"})
		tk.SeedTimelineParts(nil, agenttest.TimedMessages([]agent.Message{&agent.RateLimitMessage{
			Status:         "rejected",
			ResetsAt:       time.Now().Add(time.Hour),
			RateLimitType:  "five_hour",
			IsUsingOverage: true,
		}}), nil)

		got, err := Task(&TaskInput{Task: tk, Snapshot: tk.Snapshot()})
		if err != nil {
			t.Fatal(err)
		}
		if got.RateLimit.Blocked {
			t.Error("RateLimit.Blocked = true while overage is active")
		}
	})

	t.Run("RunningTaskIsNotBlocked", func(t *testing.T) {
		t.Parallel()
		// Some providers let a turn continue past a rejected window.
		tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "test"})
		tk.Restore(task.StateRunning, time.Now())
		tk.SeedTimelineParts(nil, agenttest.TimedMessages([]agent.Message{&agent.RateLimitMessage{
			Status:      agent.RateLimitStatusRejected,
			ResetsAt:    time.Now().Add(time.Hour),
			QuotaWindow: "5h",
		}}), nil)

		got, err := Task(&TaskInput{Task: tk, Snapshot: tk.Snapshot()})
		if err != nil {
			t.Fatal(err)
		}
		if got.State != v2.TaskStateRunning || got.RateLimit.Blocked {
			t.Errorf("state = %s, RateLimit = %#v, want running and unblocked", got.State, got.RateLimit)
		}
	})

	t.Run("RetainsBlockAcrossQuotaWindows", func(t *testing.T) {
		t.Parallel()
		now := time.Now()
		tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "test"})
		tk.SeedTimelineParts(nil, agenttest.TimedMessages([]agent.Message{
			&agent.RateLimitMessage{
				Status:        agent.RateLimitStatusRejected,
				ResetsAt:      now.Add(time.Hour),
				QuotaProvider: agent.QuotaProviderClaudeCode,
				QuotaWindow:   "5h",
			},
			&agent.RateLimitMessage{
				Status:        agent.RateLimitStatusAllowedWarning,
				ResetsAt:      now.Add(7 * 24 * time.Hour),
				QuotaProvider: agent.QuotaProviderClaudeCode,
				QuotaWindow:   "7d",
			},
		}), nil)
		tk.Restore(task.StateWaiting, time.Now())

		gotTask, err := Task(&TaskInput{Task: tk, Snapshot: tk.Snapshot()})
		if err != nil {
			t.Fatal(err)
		}
		got := gotTask.RateLimit
		if !got.Blocked || got.QuotaGroup != v2.QuotaProviderClaudeCode || got.Window != "5h" {
			t.Errorf("RateLimit = %#v, want active 5h block", got)
		}
	})
	t.Run("AllowsEmptyQuotaProvider", func(t *testing.T) {
		t.Parallel()
		tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "test"})
		tk.SeedTimelineParts(nil, agenttest.TimedMessages([]agent.Message{&agent.RateLimitMessage{
			Status:      agent.RateLimitStatusRejected,
			ResetsAt:    time.Now().Add(time.Hour),
			QuotaWindow: "5h",
		}}), nil)
		tk.Restore(task.StateWaiting, time.Now())

		got, err := Task(&TaskInput{Task: tk, Snapshot: tk.Snapshot()})
		if err != nil {
			t.Fatal(err)
		}
		if !got.RateLimit.Blocked || got.RateLimit.QuotaGroup != "" {
			t.Errorf("RateLimit = %#v, want blocked with empty quota group", got.RateLimit)
		}
	})
	t.Run("RejectsUnsupportedQuotaProvider", func(t *testing.T) {
		t.Parallel()
		tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "test"})
		tk.SeedTimelineParts(nil, agenttest.TimedMessages([]agent.Message{&agent.RateLimitMessage{
			Status:        agent.RateLimitStatusRejected,
			ResetsAt:      time.Now().Add(time.Hour),
			QuotaProvider: agent.QuotaProvider("other"),
			QuotaWindow:   "5h",
		}}), nil)
		tk.Restore(task.StateWaiting, time.Now())

		if _, err := Task(&TaskInput{Task: tk, Snapshot: tk.Snapshot()}); err == nil {
			t.Fatal("Task() error = nil, want unsupported quota provider error")
		}
	})
	t.Run("IncludesForkAndDelegationOrigins", func(t *testing.T) {
		t.Parallel()
		forkedFromTaskID := ksid.NewID()
		parentTaskID := ksid.NewID()
		tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "test"})
		tk.ForkedFromTaskID = forkedFromTaskID
		tk.ParentTaskID = parentTaskID

		got, err := Task(&TaskInput{Task: tk, Snapshot: tk.Snapshot()})
		if err != nil {
			t.Fatal(err)
		}
		if got.ForkedFromTaskID != forkedFromTaskID {
			t.Errorf("ForkedFromTaskID = %s, want %s", got.ForkedFromTaskID, forkedFromTaskID)
		}
		if got.ParentTaskID != parentTaskID {
			t.Errorf("ParentTaskID = %s, want %s", got.ParentTaskID, parentTaskID)
		}
	})
	t.Run("IncludesStoppedDiskUsage", func(t *testing.T) {
		t.Parallel()
		tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "test"})
		taskruntest.SetState(tk, task.StateStopped)
		tk.UpdateDiskUsage(tk.DiskUsageTarget(), 1024)

		live, err := Task(&TaskInput{Task: tk, Snapshot: tk.Snapshot()})
		if err != nil {
			t.Fatal(err)
		}
		if live.StoppedDiskUsedBytes != 1024 {
			t.Fatalf("live stopped disk = %v, want 1024", live.StoppedDiskUsedBytes)
		}

		durableDisk := int64(2048)
		durable, err := Task(&TaskInput{
			Task:     tk,
			Snapshot: tk.Snapshot(),
			Result:   &task.Result{State: task.StateStopped, DiskUsedBytes: &durableDisk},
		})
		if err != nil {
			t.Fatal(err)
		}
		if durable.StoppedDiskUsedBytes != durableDisk {
			t.Fatalf("durable stopped disk = %v, want %d", durable.StoppedDiskUsedBytes, durableDisk)
		}

		taskruntest.SetState(tk, task.StateStopping)
		reviveFailure := &task.Result{State: task.StateFailed, Err: errors.New("revive failed")}
		for _, tc := range []struct {
			err  error
			want string
		}{{nil, ""}, {errors.New("stop failed"), "stop failed"}} {
			stopping, err := Task(&TaskInput{Task: tk, Snapshot: tk.Snapshot(), Result: reviveFailure, StopErr: tc.err})
			if err != nil {
				t.Fatal(err)
			}
			if stopping.Error != tc.want {
				t.Fatalf("stopping error = %q, want %q", stopping.Error, tc.want)
			}
		}

		taskruntest.SetState(tk, task.StateWaiting)
		notStopped, err := Task(&TaskInput{Task: tk, Snapshot: tk.Snapshot()})
		if err != nil {
			t.Fatal(err)
		}
		if notStopped.StoppedDiskUsedBytes != -1 {
			t.Fatalf("active stopped disk = %v, want -1", notStopped.StoppedDiskUsedBytes)
		}

		oldTask := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "old task"})
		taskruntest.SetState(oldTask, task.StateStopped)
		old, err := Task(&TaskInput{Task: oldTask, Snapshot: oldTask.Snapshot()})
		if err != nil {
			t.Fatal(err)
		}
		if old.StoppedDiskUsedBytes != -1 {
			t.Fatalf("old stopped disk = %v, want -1", old.StoppedDiskUsedBytes)
		}
	})
	t.Run("IncludesStartupFailure", func(t *testing.T) {
		t.Parallel()
		tk := mustNewTask(t, ksid.NewID(), agent.Prompt{Text: "test"})
		taskruntest.SetState(tk, task.StateFailed)

		got, err := Task(&TaskInput{
			Task:     tk,
			Snapshot: tk.Snapshot(),
			Result: &task.Result{
				State: task.StateFailed,
				StartupFailure: &logv4.StartupFailure{
					Harness: "claude",
					Phase:   "agent startup",
					Cause:   "handshake rejected configuration",
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if got.StartupFailure == nil || got.StartupFailure.Harness != v2.HarnessClaude || got.StartupFailure.Phase != "agent startup" || got.StartupFailure.Cause != "handshake rejected configuration" {
			t.Fatalf("StartupFailure = %#v", got.StartupFailure)
		}
	})
}

func TestProcessInfos(t *testing.T) {
	t.Parallel()

	startedAt := time.Date(2026, time.March, 20, 10, 30, 0, 0, time.UTC)
	got := ProcessInfos([]runtime.ProcessInfo{{
		PID:       42,
		PPID:      1,
		PGRP:      42,
		User:      "user",
		State:     "S",
		Priority:  20,
		Nice:      5,
		Threads:   3,
		OpenFDs:   new(17),
		CPU:       1.5,
		Mem:       2.5,
		RSSBytes:  2_097_152,
		CPUTime:   3 * time.Second,
		StartedAt: startedAt,
		Command:   "agent run",
	}})
	want := []v2.ProcessInfo{{
		PID:       42,
		PPID:      1,
		PGRP:      42,
		User:      "user",
		State:     "S",
		Priority:  20,
		Nice:      5,
		Threads:   3,
		OpenFDs:   new(17),
		CPU:       1.5,
		Mem:       2.5,
		RSSBytes:  2_097_152,
		CPUTime:   apidto.FromDuration(3 * time.Second),
		StartedAt: apidto.FromTime(startedAt),
		Command:   "agent run",
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ProcessInfos() = %#v, want %#v", got, want)
	}
}

func TestProviderQuota(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.June, 1, 10, 0, 0, 0, time.UTC)
	resetsAt := time.Date(2026, time.June, 1, 10, 30, 0, 0, time.UTC)
	got, err := ProviderQuota(&usage.ProviderQuota{
		Provider:  agent.QuotaProviderAnthropic,
		Label:     "Anthropic",
		AuthKind:  usage.AuthKindOAuth,
		FetchedAt: now,
		RateLimits: []usage.QuotaRateLimit{
			{Window: "5h", Utilization: 0.425, ResetsAt: resetsAt},
		},
		Balance: usage.QuotaBalance{
			Currency:     "USD",
			Total:        12.75,
			Granted:      2.25,
			ToppedUp:     10.5,
			ExtraEnabled: true,
			UsedCredits:  3.5,
			MonthlyLimit: 25,
			Utilization:  0.14,
		},
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	want := v2.ProviderQuota{
		Provider:    v2.QuotaProviderAnthropic,
		Label:       "Anthropic",
		AuthKind:    v2.ProviderAuthKindOAuth,
		FetchStatus: v2.ProviderFetchStatusFresh,
		RateLimits: []v2.QuotaRateLimit{
			{Label: "5h", Window: "5h", Utilization: 0.425, ResetsAt: apidto.FromTime(resetsAt)},
		},
		Balance: v2.QuotaBalance{
			Currency:     "USD",
			Total:        12.75,
			Granted:      2.25,
			ToppedUp:     10.5,
			ExtraEnabled: true,
			UsedCredits:  3.5,
			MonthlyLimit: 25,
			Utilization:  0.14,
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ProviderQuota() = %#v, want %#v", got, want)
	}
	if _, err := ProviderQuota(&usage.ProviderQuota{Provider: agent.QuotaProvider("other"), AuthKind: usage.AuthKindOAuth}, now); err == nil {
		t.Error("ProviderQuota(other provider) error = nil, want error")
	}

	t.Run("WindowLabel", func(t *testing.T) {
		t.Parallel()
		got, err := ProviderQuota(&usage.ProviderQuota{
			Provider:   agent.QuotaProviderAntigravity,
			AuthKind:   usage.AuthKindOAuth,
			RateLimits: []usage.QuotaRateLimit{{Label: "7d", Window: "gemini-weekly", Utilization: 0.1}},
		}, now)
		if err != nil {
			t.Fatal(err)
		}
		if len(got.RateLimits) != 1 || got.RateLimits[0].Label != "7d" || got.RateLimits[0].Window != "gemini-weekly" {
			t.Fatalf("rate limits = %#v", got.RateLimits)
		}
	})

	t.Run("UnassessedWindows", func(t *testing.T) {
		t.Parallel()
		got, err := ProviderQuota(&usage.ProviderQuota{
			Provider:  agent.QuotaProviderAntigravity,
			AuthKind:  usage.AuthKindOAuth,
			FetchedAt: now,
			UnassessedWindows: []usage.UnassessedQuotaWindow{
				{Group: "Claude and GPT models", Window: "3p-monthly"},
				{Group: "Future model pool"},
			},
		}, now)
		if err != nil {
			t.Fatal(err)
		}
		want := []v2.UnassessedQuotaWindow{
			{Group: "Claude and GPT models", Window: "3p-monthly"},
			{Group: "Future model pool"},
		}
		if !reflect.DeepEqual(got.UnassessedWindows, want) || len(got.RateLimits) != 0 {
			t.Fatalf("unassessed quota conversion = %#v", got)
		}
	})

	t.Run("PricingPhase", func(t *testing.T) {
		t.Parallel()
		// Monday 10:00 UTC is not near DeepSeek's peak windows.
		got, err := ProviderQuota(&usage.ProviderQuota{Provider: agent.QuotaProviderDeepSeek, AuthKind: usage.AuthKindAPIKey}, now)
		if err != nil {
			t.Fatal(err)
		}
		if got.PricingPhase != "off-peak" || !got.PricingTransitionAt.IsZero() {
			t.Errorf("PricingPhase = %q/%v, want off-peak", got.PricingPhase, got.PricingTransitionAt)
		}
		// Non-time-dependent providers carry no phase.
		got, err = ProviderQuota(&usage.ProviderQuota{Provider: agent.QuotaProviderAnthropic, AuthKind: usage.AuthKindOAuth}, now)
		if err != nil {
			t.Fatal(err)
		}
		if got.PricingPhase != "" || !got.PricingTransitionAt.IsZero() {
			t.Errorf("PricingPhase = %q/%v, want empty", got.PricingPhase, got.PricingTransitionAt)
		}
	})

	for _, test := range []struct {
		name  string
		quota usage.ProviderQuota
		want  v2.ProviderFetchStatus
	}{
		{name: "unknown", quota: usage.ProviderQuota{}, want: v2.ProviderFetchStatusUnknown},
		{name: "stale", quota: usage.ProviderQuota{FetchedAt: now.Add(-usage.CacheTTL)}, want: v2.ProviderFetchStatusStale},
		{name: "failed", quota: usage.ProviderQuota{FetchedAt: now, FetchError: true}, want: v2.ProviderFetchStatusError},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			got := providerFetchStatus(&test.quota, now)
			if got != test.want {
				t.Errorf("providerFetchStatus() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestQuotaProvider(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name string
		in   agent.QuotaProvider
		want v2.QuotaProvider
	}{
		{name: "empty", in: "", want: ""},
		{name: "known", in: agent.QuotaProviderClaudeCode, want: v2.QuotaProviderClaudeCode},
		{name: "antigravity", in: agent.QuotaProviderAntigravity, want: v2.QuotaProviderAntigravity},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			got, err := QuotaProvider(test.in)
			if err != nil {
				t.Fatal(err)
			}
			if got != test.want {
				t.Errorf("QuotaProvider(%q) = %q, want %q", test.in, got, test.want)
			}
		})
	}
	if _, err := QuotaProvider(agent.QuotaProvider("other")); err == nil {
		t.Error("QuotaProvider(other) error = nil, want error")
	}
}
