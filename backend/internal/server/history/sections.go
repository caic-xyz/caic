// Indexes context boundaries, compact invocation facts, the running turn, and payload-free activity state during raw projection.

package history

import (
	"cmp"
	"crypto/sha256"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/caic-xyz/caic/backend/internal/agent"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	"github.com/maruel/apisdkgen/apidto"
)

type sectionIndex struct {
	revision           uint64
	closed             []v2.HistorySection
	current            v2.HistorySection
	last               v2.HistoryPosition
	lastResult         v2.HistoryPosition
	firstAfterResult   v2.HistoryPosition
	sessionID          string
	facts              []summaryFact
	closedFacts        [][]summaryFact
	lastResultFact     int
	routingDirty       bool
	activityHomesDirty bool
	routingRevision    uint64
	turns              []v2.HistoryTurn
	tools              map[toolKey]toolStart
	totals             map[string]v2.HistoryToolTiming
	activities         map[string]v2.HistoryActivity
	activityOrigins    map[string]v2.HistoryPosition
	activityRuns       map[string][]activityRun // In execution order; the last is the activity's current run.
	backgroundCommands []v2.HistoryBackgroundCommand
	backgroundIndex    map[string]int
	transcripts        map[string]struct{}
	routing            map[activityRoute]uint64
	pendingScopes      map[string]map[string]uint64
	transcriptOrigins  map[transcriptOrigin]transcriptObservation
	runningPositions   map[string]transcriptObservation
	lifecycleAnchors   map[string]time.Time
	metadata           v2.HistoryMetadata
	waiting            int
	// The pending start follows TurnMetrics: the first root prompt or root
	// activity since the last root result starts the next turn unless a context
	// clear discards it. A failed delivery discards a prompt that no root output
	// accepted; activity is output, so it accepts the prompt it follows.
	promptPos      v2.HistoryPosition
	promptAccepted bool
	promptWait     int // Turn whose wait the pending prompt ended, or -1.
	startAt        time.Time
	startPos       v2.HistoryPosition
	// asks holds the open root questions' tool use IDs. askIdle reports that
	// the pending turn only waits for answers since askMark; askMS sums its
	// earlier such waits.
	asks    map[string]struct{}
	askIdle bool
	askMS   int64
	askMark int64
	idles   idleFold
	// halted reports that the harness process exited during the pending turn:
	// its start stands, but the turn no longer runs until root input or
	// activity resumes it.
	halted bool
	// A prompt that returned with a detached tool may receive unsolicited
	// follow-up. Keep that output with its launching context through the next input.
	afterBackgroundPrompt bool
	// contextMeter folds raw root records as the task's context meter does,
	// with the session identity contextSession tracks as the task does.
	contextMeter   agent.ContextMeter
	contextSession agent.SessionMetadata
	// turnStarts holds the position that started each turn in turns, which
	// bounds the projected records a turn timeline scans.
	turnStarts        []v2.HistoryPosition
	model             string
	effort            string
	initialDigest     [32]byte
	initialEligible   bool
	rootContent       bool
	actorRecords      map[string][]uint64
	delegationRecords map[delegationScope][]uint64
	setupRecords      []uint64
}

func newSectionIndex() sectionIndex {
	return sectionIndex{
		current: v2.HistorySection{ID: "1", Skills: []v2.EventSkillLoad{}},
		tools:   map[toolKey]toolStart{}, totals: map[string]v2.HistoryToolTiming{},
		activities: map[string]v2.HistoryActivity{}, activityOrigins: map[string]v2.HistoryPosition{}, activityRuns: map[string][]activityRun{}, backgroundCommands: []v2.HistoryBackgroundCommand{}, backgroundIndex: map[string]int{}, transcripts: map[string]struct{}{}, routing: map[activityRoute]uint64{}, pendingScopes: map[string]map[string]uint64{}, transcriptOrigins: map[transcriptOrigin]transcriptObservation{}, runningPositions: map[string]transcriptObservation{}, lifecycleAnchors: map[string]time.Time{}, waiting: -1, promptWait: -1, asks: map[string]struct{}{},
		idles: idleFold{asks: map[agent.ToolKey]struct{}{}, quotas: map[quotaKey]time.Time{}},
		turns: []v2.HistoryTurn{}, lastResultFact: -1, actorRecords: map[string][]uint64{}, delegationRecords: map[delegationScope][]uint64{},
	}
}

func (s *sectionIndex) append(e *v2.HistoryEvent) {
	m := &e.Message
	if m.Init != nil || m.Result != nil || m.ToolResult != nil || m.NativeSubagent != nil || m.BackgroundCommand != nil || m.BackgroundRetired != nil || m.UserInput != nil || m.SkillLoad != nil || m.Todo != nil || m.Log != nil || m.CommitSnapshot != nil || m.System != nil {
		s.revision++
	}
	p := eventPosition(e)
	s.accrueAsk(m.Ts)
	s.observeTool(m)
	s.observeActivity(e)
	rootBoundary := !historyChild(&m.Source) && (m.Init != nil || m.System != nil && (m.System.Subtype == v2.EventSystemSubtypeCompactBoundary || m.System.Subtype == v2.EventSystemSubtypeContextCleared))
	if !rootBoundary && (m.Source.AgentID == "" || m.Kind == v2.EventKindRateLimit && m.RateLimit != nil && m.RateLimit.RateLimitType != "thread_goal") {
		s.addFact(m)
	}
	if s.current.Body == nil {
		s.current.Body = &v2.HistorySlice{First: p, Last: p}
	}
	s.current.Body.Last = p
	if s.lastResult.RecordID != 0 && s.firstAfterResult.RecordID == 0 {
		if s.afterBackgroundPrompt && !rootBoundary && m.UserInput == nil {
			s.lastResult = p
			s.lastResultFact = len(s.facts) - 1
		} else {
			s.firstAfterResult = p
		}
	}
	if rootEvent(m) {
		if (m.Init != nil || m.UserInput != nil) && m.Ts > 0 && (s.metadata.SetupEndedAt.IsZero() || m.Ts < s.metadata.SetupEndedAt.UnixMilli()) {
			s.metadata.SetupEndedAt = apidto.FromTime(historyTime(m.Ts))
		}
		boundary := m.Kind == v2.EventKindSystem && m.System != nil && (m.System.Subtype == v2.EventSystemSubtypeCompactBoundary || m.System.Subtype == v2.EventSystemSubtypeContextCleared)
		// An init without a session identity reports an unknown origin, such as a
		// replayed message_start record. It must not split the running session.
		changedInit := m.Init != nil && m.Init.SessionID != "" && m.Init.SessionID != s.sessionID
		if boundary || changedInit && (s.current.Boundary == nil || s.current.Boundary.Message.System == nil || s.lastResult.RecordID != 0) {
			if s.current.Boundary != nil {
				s.close(e)
			}
			b := *e
			s.current.Boundary = &b
			if boundary {
				s.sessionID = ""
			}
		}
		if s.promptPos.RecordID != 0 && acceptedOutput(m.Kind) {
			s.promptAccepted = true
		}
		if m.System != nil {
			switch m.System.Subtype {
			case v2.EventSystemSubtypeContextCleared:
				// A cleared context abandons its unfinished turn; compaction continues it.
				s.clearPrompt()
			case v2.EventSystemSubtypeInputDeliveryFailed:
				// An undelivered prompt neither starts a turn nor ends the previous
				// turn's wait. Projected history omits delivery completion, so only
				// root output proves that the prompt was accepted.
				// TODO: Project prompt delivery completion into history. Today a
				// failed steer that follows a delivered prompt with no root output
				// yet discards that prompt here, so the turn starts later than
				// task.TurnMetrics reports. Fix it by recording delivery completion
				// in the projected events and treating a delivered prompt like
				// promptAccepted.
				if !s.promptAccepted {
					if s.promptWait >= 0 {
						t := &s.turns[s.promptWait]
						t.WaitMS, t.WaitInput = nil, nil
						s.waiting = s.promptWait
					}
					if s.startPos == s.promptPos {
						s.startAt, s.startPos = time.Time{}, v2.HistoryPosition{}
					}
					s.promptPos, s.promptAccepted, s.promptWait = v2.HistoryPosition{}, false, -1
				}
			default:
			}
		}
		if m.Init != nil {
			if m.Init.SessionID != "" {
				s.sessionID = m.Init.SessionID
			}
			s.model = m.Init.ReportedModel
			s.effort = m.Init.ReportedEffort
			s.current.ReportedModel = s.model
			if s.metadata.InitialInit == nil {
				init := *e
				s.metadata.InitialInit = &init
			}
		}
		if m.Usage != nil && m.Usage.ReportedModel != "" {
			s.model = m.Usage.ReportedModel
		}
		if m.UserInput != nil {
			if s.metadata.InitialInput == nil {
				s.metadata.InitialInput = &p
				s.initialDigest = sha256.Sum256([]byte(m.UserInput.Text))
				s.initialEligible = !s.rootContent
			}
			if s.promptPos.RecordID == 0 {
				s.promptPos = p
			}
			s.observeStart(p, m.Ts)
			if s.waiting >= 0 {
				t := &s.turns[s.waiting]
				if !t.At.IsZero() && m.Ts > t.At.UnixMilli() {
					wait := m.Ts - t.At.UnixMilli()
					t.WaitMS = &wait
					t.WaitInput = &p
				}
				s.promptWait = s.waiting
				s.waiting = -1
			}
		}
		if m.Todo != nil {
			todo := *m.Todo
			todo.Todos = slices.Clone(m.Todo.Todos)
			s.metadata.Todo = &todo
		}
		if m.Log != nil {
			if s.metadata.Setup == nil {
				s.metadata.Setup = &v2.HistorySlice{First: p, Last: p}
			} else {
				s.metadata.Setup.Last = p
			}
		}
		if m.SkillLoad != nil {
			s.addSkill(*m.SkillLoad)
		}
		s.observeAsk(m)
		if m.Result != nil && !historyChild(&m.Source) {
			r := m.Result
			model := r.Usage.ReportedModel
			if model == "" {
				model = s.model
			}
			// A turn without any root prompt or activity starts at its result.
			s.observeStart(p, m.Ts)
			duration := int64(math.Round(r.Duration * 1000))
			if duration == 0 && !s.startAt.IsZero() {
				// As in the task's turn metrics, a harness that reports no
				// duration, such as an ACP agent, takes the elapsed time.
				duration = max(0, m.Ts-s.startAt.UnixMilli())
				s.facts[len(s.facts)-1].duration = float64(duration) / 1000
			}
			s.turns = append(s.turns, v2.HistoryTurn{HistoryPosition: p, Number: len(s.turns) + 1, SectionID: s.current.ID, StartedAt: apidto.FromTime(s.startAt), At: apidto.FromTime(historyTime(m.Ts)), Model: model, Effort: s.effort, Usage: r.Usage, DurationMS: duration, DurationAPIMS: int64(math.Round(r.DurationAPI * 1000)), AskMS: min(s.askMS, duration), Cost: r.Cost, ContextTokens: s.contextMeter.Tokens()})
			s.turnStarts = append(s.turnStarts, s.startPos)
			s.waiting = len(s.turns) - 1
			s.clearPrompt()
		}
		if m.CommitSnapshot != nil && !m.CommitSnapshot.Baseline && len(s.turns) > 0 {
			s.turns[len(s.turns)-1].ChangeStat = m.CommitSnapshot.ChangeStat
		}
		switch m.Kind {
		case v2.EventKindText, v2.EventKindTextDelta, v2.EventKindThinking, v2.EventKindThinkingDelta, v2.EventKindToolUse, v2.EventKindToolResult, v2.EventKindResult:
			s.rootContent = true
		default:
		}
		if !historyChild(&m.Source) && turnActivity(m.Kind) {
			s.observeStart(p, m.Ts)
		}
		if m.Result != nil && !historyChild(&m.Source) {
			s.lastResult = p
			s.firstAfterResult = v2.HistoryPosition{}
			s.lastResultFact = len(s.facts) - 1
			s.afterBackgroundPrompt = len(m.Result.PendingToolUseIDs) != 0
		}
	}
	s.noteAskIdle(m.Ts)
	s.noteIdle(m.Ts)
	s.last = p
	s.indexRecords(e)
}

func (s *sectionIndex) indexRecords(e *v2.HistoryEvent) {
	m := &e.Message
	if id := m.Source.AgentID; id != "" {
		s.actorRecords[id] = appendRecord(s.actorRecords[id], e.RecordID)
	}
	if n := m.NativeSubagent; n != nil {
		s.actorRecords[n.ID] = appendRecord(s.actorRecords[n.ID], e.RecordID)
	}
	if r := m.BackgroundRetired; r != nil {
		if _, ok := s.activities[r.ID]; ok {
			s.actorRecords[r.ID] = appendRecord(s.actorRecords[r.ID], e.RecordID)
		}
	}
	if m.Source.AgentID == "" && m.Source.DelegationToolUseID != "" {
		namespace := m.Source.RootThreadID
		if namespace == "" {
			namespace = m.Source.ThreadID
		}
		key := delegationScope{tool: m.Source.DelegationToolUseID, namespace: namespace}
		s.delegationRecords[key] = appendRecord(s.delegationRecords[key], e.RecordID)
	}
	if !historyChild(&m.Source) && (m.Log != nil || m.Init != nil && s.metadata.InitialInit != nil && e.RecordID == s.metadata.InitialInit.RecordID) {
		s.setupRecords = appendRecord(s.setupRecords, e.RecordID)
	}
}

func (s *sectionIndex) close(e *v2.HistoryEvent) {
	end := s.last
	if s.lastResult.RecordID != 0 {
		end = s.lastResult
	}
	closed := s.current
	if closed.Body != nil {
		body := *closed.Body
		body.Last = end
		if end.RecordID < body.First.RecordID || end.RecordID == body.First.RecordID && end.Index < body.First.Index {
			closed.Body = nil
		} else {
			closed.Body = &body
		}
	}
	boundary := *e
	closed.EndBoundary = &boundary
	factCut := len(s.facts)
	if s.lastResultFact >= 0 {
		factCut = s.lastResultFact + 1
	}
	countSection(&closed, s.factGroups(s.facts[:factCut]))
	var deferred []summaryFact
	for i := range s.facts[:factCut] {
		f := &s.facts[i]
		if f.source.DelegationToolUseID != "" {
			deferred = slices.Clone(s.facts[:factCut])
			break
		}
	}
	s.closedFacts = append(s.closedFacts, deferred)
	s.closed = append(s.closed, closed)
	first := s.firstAfterResult
	if first.RecordID == 0 {
		first = eventPosition(e)
	}
	s.current = v2.HistorySection{ID: strconv.Itoa(len(s.closed) + 1), Body: &v2.HistorySlice{First: first, Last: eventPosition(e)}, ReportedModel: s.model, Skills: []v2.EventSkillLoad{}}
	s.lastResult = v2.HistoryPosition{}
	s.firstAfterResult = v2.HistoryPosition{}
	s.afterBackgroundPrompt = false
	s.facts = slices.Clone(s.facts[factCut:])
	s.lastResultFact = -1
	s.activityHomesDirty = true
}

// clearPrompt discards the pending turn start, as a result or a context clear
// does.
func (s *sectionIndex) clearPrompt() {
	s.halted = false
	clear(s.asks)
	s.askIdle = false
	s.askMS = 0
	s.askMark = 0
	s.promptPos = v2.HistoryPosition{}
	s.promptAccepted = false
	s.promptWait = -1
	s.startAt = time.Time{}
	s.startPos = v2.HistoryPosition{}
}

// observeStart records the first root prompt or activity since the last result.
// Either starts the running turn, or resumes a halted one.
func (s *sectionIndex) observeStart(p v2.HistoryPosition, ts int64) {
	if s.halted {
		s.halted = false
		s.revision++
	}
	if s.startPos.RecordID == 0 {
		s.startAt = historyTime(ts)
		s.startPos = p
		s.revision++
	}
}

// observeContext folds one raw record into the root context size and the idle
// state.
func (s *sectionIndex) observeContext(msg agent.Message) {
	s.contextMeter.Observe(msg, s.contextSession.SessionID)
	s.contextSession.Apply(msg)
	s.idles.observe(msg)
}

// observeTurnEnd closes a turn that its end left open: the end's projected
// result, if any, already closed it.
func (s *sectionIndex) observeTurnEnd(msg agent.Message) {
	if _, ok := msg.(*agent.TurnEndedMessage); ok && !msg.Provenance().IsChild() && s.startPos.RecordID != 0 {
		s.clearPrompt()
		s.revision++
	}
}

// observeAsk tracks the root agent's open questions: each is open from its
// ask event to the tool result that carries the user's answer.
func (s *sectionIndex) observeAsk(m *v2.EventMessage) {
	if historyChild(&m.Source) {
		return
	}
	if m.Ask != nil && m.Ask.ToolUseID != "" && m.Ts > 0 {
		if _, ok := s.asks[m.Ask.ToolUseID]; !ok {
			s.asks[m.Ask.ToolUseID] = struct{}{}
			s.revision++
		}
	}
	if m.ToolResult != nil {
		if _, ok := s.asks[m.ToolResult.ToolUseID]; ok {
			delete(s.asks, m.ToolResult.ToolUseID)
			s.revision++
		}
	}
}

// accrueAsk adds the wait since askMark to askMS when the turn only waited
// for answers until the event at ts. Only events change that state, so it
// holds between them.
func (s *sectionIndex) accrueAsk(ts int64) {
	if s.askIdle && ts > s.askMark {
		s.askMS += ts - s.askMark
		s.askMark = ts
	}
}

// noteAskIdle records whether the turn only waits for answers after the event
// at ts. A change alters the running turn, so it revises the metadata.
func (s *sectionIndex) noteAskIdle(ts int64) {
	idle := len(s.asks) > 0 && s.idle()
	if idle == s.askIdle {
		return
	}
	s.askIdle = idle
	if idle && ts > 0 {
		s.askMark = ts
	}
	s.revision++
}

// idle reports that the turn does nothing but wait for answers: no tool call
// of this turn other than a question, subagent, or background command runs.
// Work that runs while a question is open is the agent's time, not the user's.
// A watch only observes, so it is not work, as in task.TurnMetrics.
// A tool call from an earlier turn that never got a result does not count.
func (s *sectionIndex) idle() bool {
	start := s.startAt.UnixMilli()
	for key, tool := range s.tools {
		if _, ok := s.asks[key.id]; !ok && tool.ts >= start {
			return false
		}
	}
	for id := range s.activities {
		if s.activities[id].Status == string(v2.EventNativeSubagentStatusRunning) {
			return false
		}
	}
	for i := range s.backgroundCommands {
		if c := &s.backgroundCommands[i]; c.Status == "running" && !c.Watch {
			return false
		}
	}
	return true
}

// runningTurn reports the turn in progress, if any.
func (s *sectionIndex) runningTurn() *v2.HistoryRunningTurn {
	if s.startPos.RecordID == 0 || s.halted {
		return nil
	}
	turn := &v2.HistoryRunningTurn{Number: len(s.turns) + 1, SectionID: s.current.ID, StartedAt: apidto.FromTime(s.startAt), AskMS: s.askMS}
	if s.askIdle {
		turn.AskingSince = apidto.FromTime(historyTime(s.askMark))
	}
	return turn
}

func (s *sectionIndex) addSkill(load v2.EventSkillLoad) {
	for _, seen := range s.current.Skills {
		if load.Path != "" && seen.Path == load.Path || load.Path == "" && seen.Path == "" && seen.Skill == load.Skill {
			return
		}
	}
	s.current.Skills = append(s.current.Skills, load)
}

func (s *sectionIndex) snapshot() ([]v2.HistorySection, v2.HistoryMetadata) {
	if s.routingDirty {
		for i, facts := range s.closedFacts {
			if len(facts) > 0 {
				countSection(&s.closed[i], s.factGroups(facts))
			}
		}
	}
	if s.routingDirty || s.activityHomesDirty {
		s.reanchorActivities()
		s.routingDirty = false
		s.activityHomesDirty = false
	}
	out := make([]v2.HistorySection, 0, len(s.closed)+1)
	for i := range s.closed {
		section := s.closed[i]
		section.Skills = resolvedSkills(section.Skills)
		out = append(out, section)
	}
	current := s.current
	if current.Body != nil {
		body := *current.Body
		current.Body = &body
	}
	current.Skills = resolvedSkills(current.Skills)
	countSection(&current, s.factGroups(s.facts))
	out = append(out, current)
	s.addSectionAsks(out)
	metadata := s.metadata
	metadata.RoutingRevision = s.routingRevision
	metadata.Routing = []v2.HistoryRoute{}
	for route := range s.routing {
		metadata.Routing = append(metadata.Routing, v2.HistoryRoute{ToolUseID: route.tool, Namespace: route.namespace, AgentID: route.id})
	}
	for tool, scopes := range s.pendingScopes {
		for namespace := range scopes {
			metadata.Routing = append(metadata.Routing, v2.HistoryRoute{ToolUseID: tool, Namespace: namespace})
		}
	}
	slices.SortFunc(metadata.Routing, func(a, b v2.HistoryRoute) int {
		if n := strings.Compare(a.ToolUseID, b.ToolUseID); n != 0 {
			return n
		}
		if n := strings.Compare(a.Namespace, b.Namespace); n != 0 {
			return n
		}
		return strings.Compare(a.AgentID, b.AgentID)
	})

	if metadata.Setup != nil {
		setup := *metadata.Setup
		metadata.Setup = &setup
	}
	metadata.Turns = slices.Clone(s.turns)
	metadata.RunningTurn = s.runningTurn()
	metadata.Idle = s.idles.appendSpan(slices.Clone(s.idles.spans), 0)
	metadata.Tools = make([]v2.HistoryToolTiming, 0, len(s.totals))
	for _, t := range s.totals {
		metadata.Tools = append(metadata.Tools, t)
	}
	slices.SortFunc(metadata.Tools, func(a, b v2.HistoryToolTiming) int {
		if a.DurationMS > b.DurationMS {
			return -1
		}
		if a.DurationMS < b.DurationMS {
			return 1
		}
		return strings.Compare(a.Name, b.Name)
	})
	metadata.Activities = make([]v2.HistoryActivity, 0, len(s.activities))
	for id := range s.activities {
		a := s.activities[id]
		a.BodyThrough, a.OwnershipThrough = s.activityBounds(&a)
		if len(s.activityRuns[id]) > 1 {
			a.Runs = s.runsOf(&a)
		}
		metadata.Activities = append(metadata.Activities, a)
	}
	slices.SortFunc(metadata.Activities, func(a, b v2.HistoryActivity) int {
		if a.First.RecordID < b.First.RecordID {
			return -1
		}
		if a.First.RecordID > b.First.RecordID {
			return 1
		}
		return strings.Compare(a.ID, b.ID)
	})
	metadata.BackgroundCommands = slices.Clone(s.backgroundCommands)
	return out, metadata
}

// runsOf returns every run of a, whose own fields hold the current run.
func (s *sectionIndex) runsOf(a *v2.HistoryActivity) []v2.HistoryActivityRun {
	runs := s.activityRuns[a.ID]
	out := make([]v2.HistoryActivityRun, len(runs))
	for i := range runs {
		out[i] = runs[i].HistoryActivityRun
		out[i].SectionID = s.sectionAt(runs[i].first)
	}
	last := &out[len(out)-1]
	last.RunID = a.RunID
	last.Status = a.Status
	last.StartedAt = a.StartedAt
	last.EndedAt = a.EndedAt
	return out
}

// startRun makes the run that e reports first the current run of a. The first
// lifecycle report names the initial run, which transcript may have opened.
func (s *sectionIndex) startRun(a *v2.HistoryActivity, e *v2.HistoryEvent) {
	if !a.StartedAt.IsZero() || !a.EndedAt.IsZero() {
		runs := s.activityRuns[a.ID]
		previous := &runs[len(runs)-1]
		previous.RunID = a.RunID
		previous.Status = a.Status
		previous.StartedAt = a.StartedAt
		previous.EndedAt = a.EndedAt
		if !terminal(a.Status) {
			previous.Status = string(v2.EventNativeSubagentStatusUnknown)
		}
		s.activityRuns[a.ID] = append(runs, activityRun{first: eventPosition(e)})
	}
	a.RunID = e.Message.NativeSubagent.RunID
	a.Status = string(v2.EventNativeSubagentStatusUnknown)
	a.StartedAt = apidto.Time{}
	a.EndedAt = apidto.Time{}
}

// settleRun records the outcome of a run that a later one already replaced.
func (s *sectionIndex) settleRun(m *v2.EventMessage) {
	n := m.NativeSubagent
	if !terminal(string(n.Status)) {
		return
	}
	runs := s.activityRuns[n.ID]
	for i := range runs[:len(runs)-1] {
		if r := &runs[i]; r.RunID == n.RunID && !terminal(r.Status) {
			r.Status = string(n.Status)
			r.EndedAt = apidto.FromTime(historyTime(m.Ts))
		}
	}
}

// activityBounds separates payload growth from related ownership observations.
// Both bounds are independent of unrelated root activity and snapshot timing.
func (s *sectionIndex) activityBounds(a *v2.HistoryActivity) (body, ownership uint64) {
	body = a.First.RecordID
	if records := s.actorRecords[a.ID]; len(records) > 0 {
		body = max(body, records[len(records)-1])
	}
	for route, at := range s.routing {
		if route.id != a.ID {
			continue
		}
		ownership = max(ownership, at)
		for other, observed := range s.routing {
			if other.tool == route.tool {
				ownership = max(ownership, observed)
			}
		}
		for _, observed := range s.pendingScopes[route.tool] {
			ownership = max(ownership, observed)
		}
		for scope, records := range s.delegationRecords {
			if scope.tool == route.tool && (route.namespace == "" || scope.namespace == "" || route.namespace == scope.namespace) && len(records) > 0 {
				body = max(body, records[len(records)-1])
			}
		}
	}
	return max(body, ownership), ownership
}

func (s *sectionIndex) observeTool(m *v2.EventMessage) {
	if use := m.ToolUse; use != nil {
		s.tools[scopedTool(&m.Source, use.ToolUseID)] = toolStart{use.Name, m.Ts}
	}
	if result := m.ToolResult; result != nil {
		key := scopedTool(&m.Source, result.ToolUseID)
		start, ok := s.tools[key]
		if !ok {
			return
		}
		delete(s.tools, key)
		duration := int64(math.Round(result.Duration * 1000))
		if duration <= 0 {
			if start.ts <= 0 || m.Ts <= start.ts {
				return
			}
			duration = m.Ts - start.ts
		}
		total := s.totals[start.name]
		total.Name = start.name
		total.Calls++
		total.DurationMS += duration
		s.totals[start.name] = total
	}
}

func (s *sectionIndex) observeActivity(e *v2.HistoryEvent) {
	m := &e.Message
	body := m.NativeSubagent == nil && m.BackgroundCommand == nil && m.BackgroundRetired == nil && (m.Kind != v2.EventKindRateLimit || m.RateLimit != nil && m.RateLimit.RateLimitType == "thread_goal")
	if body && (m.Source.AgentID != "" || m.Source.DelegationToolUseID != "") {
		namespace := m.Source.RootThreadID
		if namespace == "" {
			namespace = m.Source.ThreadID
		}
		origin := transcriptOrigin{agent: m.Source.AgentID}
		if origin.agent == "" {
			origin.tool = m.Source.DelegationToolUseID
			origin.namespace = namespace
		}
		if _, seen := s.transcriptOrigins[origin]; !seen {
			s.transcriptOrigins[origin] = transcriptObservation{position: eventPosition(e), at: historyTime(m.Ts)}
			s.routingDirty = true
			s.revision++
		}
	}
	if m.Source.DelegationToolUseID != "" {
		if m.Source.AgentID == "" {
			namespace := m.Source.RootThreadID
			if namespace == "" {
				namespace = m.Source.ThreadID
			}
			scopes := s.pendingScopes[m.Source.DelegationToolUseID]
			if scopes == nil {
				scopes = map[string]uint64{}
				s.pendingScopes[m.Source.DelegationToolUseID] = scopes
			}
			if _, seen := scopes[namespace]; !seen {
				scopes[namespace] = e.RecordID
				s.routingRevision++
				s.routingDirty = true
				s.revision++
			}
		}
	}
	if r := m.BackgroundRetired; r != nil {
		s.retire(r.ID, historyTime(m.Ts))
		return
	}
	id := ""
	switch {
	case m.NativeSubagent != nil:
		id = m.NativeSubagent.ID
	case m.BackgroundCommand != nil:
		s.observeBackgroundCommand(m)
		return
	case body:
		id = m.Source.AgentID
	}
	if id == "" {
		return
	}
	a, ok := s.activities[id]
	if !ok {
		s.activityOrigins[id] = eventPosition(e)
		s.activityHomesDirty = true
		s.activityRuns[id] = []activityRun{{first: eventPosition(e)}}
		a = v2.HistoryActivity{ID: id, Status: "unknown", First: eventPosition(e), AnchorAt: apidto.FromTime(historyTime(m.Ts)), Source: m.Source}
		if body {
			a.Source = v2.EventMessageSource{}
		}
	}
	if m.NativeSubagent == nil {
		if _, seen := s.transcripts[id]; !seen {
			if !a.StartedAt.IsZero() {
				a.AnchorAt = a.StartedAt
			} else {
				a.AnchorAt = apidto.FromTime(historyTime(m.Ts))
			}
			s.transcripts[id] = struct{}{}
		}
	}
	previous := a.Status
	if n := m.NativeSubagent; n != nil {
		if n.RunID != "" {
			if n.RunID < a.RunID {
				s.settleRun(m)
				return
			}
			if n.RunID != a.RunID {
				s.startRun(&a, e)
			}
		}
		if a.Source.IsZero() {
			a.Source = m.Source
		}
		if n.ToolUseID != "" {
			namespace := m.Source.RootThreadID
			if namespace == "" {
				namespace = m.Source.ThreadID
			}
			route := activityRoute{id: n.ID, tool: n.ToolUseID, namespace: namespace}
			if _, known := s.routing[route]; !known {
				s.routing[route] = e.RecordID
				s.routingRevision++
				s.routingDirty = true
			}
			// First is a conservative read bound. Keep it independent of when
			// clients request snapshots, even if ownership later becomes ambiguous.
			for origin, observation := range s.transcriptOrigins {
				if origin.agent == "" && origin.tool == n.ToolUseID && (namespace == "" || origin.namespace == "" || origin.namespace == namespace) && positionBefore(observation.position, a.First) {
					a.First = observation.position
				}
			}
		}
		if a.ToolUseID == "" {
			a.ToolUseID = n.ToolUseID
		}
		if a.Scope == "" {
			a.Scope = n.Scope
		}
		if a.GroupID == "" {
			a.GroupID = n.GroupID
		}
		if a.Label == "" {
			a.Label = n.Label
		}
		if a.Kind == "" {
			a.Kind = n.Kind
		}
		a.Model = cmp.Or(n.Model, a.Model)
		a.Effort = cmp.Or(n.Effort, a.Effort)
		a.Background = a.Background || n.Background
		if !terminal(a.Status) && n.Status != v2.EventNativeSubagentStatusUnknown {
			a.Status = string(n.Status)
		}
	}
	at := historyTime(m.Ts)
	if !at.IsZero() {
		if a.StartedAt.IsZero() && m.NativeSubagent != nil && m.NativeSubagent.Status == v2.EventNativeSubagentStatusRunning {
			a.StartedAt = apidto.FromTime(at)
			// Run timing restarts, but a card with a transcript stays anchored
			// to its first spawn across routing rebuilds.
			if _, seen := s.runningPositions[id]; !seen {
				s.runningPositions[id] = transcriptObservation{position: eventPosition(e), at: at}
			}
		}
		if a.EndedAt.IsZero() && m.NativeSubagent != nil && terminal(string(m.NativeSubagent.Status)) {
			a.EndedAt = apidto.FromTime(at)
		}
		if _, hasTranscript := s.transcripts[id]; previous != a.Status && !hasTranscript {
			a.AnchorAt = apidto.FromTime(at)
		}
	}
	if m.NativeSubagent != nil {
		if _, seen := s.lifecycleAnchors[id]; !seen || previous != a.Status && !at.IsZero() {
			s.lifecycleAnchors[id] = at
		}
	}
	s.activities[id] = a
}

// hostExited folds the end of the root harness process, as taskrun does: its
// exit, clean or not, or the settlement trailer. The process hosts its native
// subagents and detached commands, so no further lifecycle report can arrive
// for a running one; its outcome becomes unknown rather than invented. A clean
// exit projects no event, so Source folds the record itself. A pending turn
// stops running: no result can end it.
func (s *sectionIndex) hostExited(at time.Time) {
	if s.startPos.RecordID != 0 && !s.halted {
		s.halted = true
		s.revision++
	}
	for id := range s.activities {
		s.retireActivity(id, at)
	}
	for i := range s.backgroundCommands {
		s.retireCommand(i)
	}
	s.noteAskIdle(at.UnixMilli())
	s.noteIdle(at.UnixMilli())
}

// retire folds a card that the harness stopped listing without an outcome: a
// running card with the identity becomes unknown, as on host exit. Unlike a
// lifecycle update with an unknown status, which leaves the status unchanged,
// a retirement ends the running state.
func (s *sectionIndex) retire(id string, at time.Time) {
	s.retireActivity(id, at)
	if i, ok := s.backgroundIndex[id]; ok {
		s.retireCommand(i)
	}
}

func (s *sectionIndex) retireActivity(id string, at time.Time) {
	a, ok := s.activities[id]
	if !ok || a.Status != string(v2.EventNativeSubagentStatusRunning) {
		return
	}
	a.Status = string(v2.EventNativeSubagentStatusUnknown)
	if !at.IsZero() {
		if _, hasTranscript := s.transcripts[id]; !hasTranscript {
			a.AnchorAt = apidto.FromTime(at)
		}
		s.lifecycleAnchors[id] = at
	}
	s.activities[id] = a
	s.revision++
}

func (s *sectionIndex) retireCommand(i int) {
	if c := &s.backgroundCommands[i]; c.Status == "running" {
		c.Status = "unknown"
		s.revision++
	}
}

// observeBackgroundCommand folds one detached-command lifecycle observation.
// Commands keep first-observation order; the first terminal status stands.
func (s *sectionIndex) observeBackgroundCommand(m *v2.EventMessage) {
	b := m.BackgroundCommand
	i, ok := s.backgroundIndex[b.ID]
	if !ok {
		i = len(s.backgroundCommands)
		s.backgroundIndex[b.ID] = i
		s.backgroundCommands = append(s.backgroundCommands, v2.HistoryBackgroundCommand{ID: b.ID, Source: m.Source, Status: "unknown"})
	}
	c := &s.backgroundCommands[i]
	if c.ToolUseID == "" {
		c.ToolUseID = b.ToolUseID
	}
	if c.Label == "" {
		c.Label = b.Label
	}
	if !terminal(c.Status) && b.Status != "unknown" {
		c.Status = b.Status
	}
	c.ExitCode = b.ExitCode
	c.OutputRef = b.OutputRef
	c.Watch = c.Watch || b.Watch
	c.WakesAgent = c.WakesAgent || b.WakesAgent
	if at := historyTime(m.Ts); !at.IsZero() {
		if c.StartedAt.IsZero() && b.Status == "running" {
			c.StartedAt = apidto.FromTime(at)
		}
		if c.EndedAt.IsZero() && terminal(b.Status) {
			c.EndedAt = apidto.FromTime(at)
		}
	}
}

func (s *sectionIndex) reanchorActivities() {
	routes := make([]activityRoute, 0, len(s.routing))
	for route := range s.routing {
		routes = append(routes, route)
	}
	pending := map[string]int{}
	for tool, scopes := range s.pendingScopes {
		pending[tool] = len(scopes)
	}
	first := map[string]transcriptObservation{}
	for origin, observation := range s.transcriptOrigins {
		source := v2.EventMessageSource{AgentID: origin.agent, DelegationToolUseID: origin.tool, ThreadID: origin.namespace}
		id := activityOwner(&source, routes, pending)
		if id == "" {
			continue
		}
		if previous, seen := first[id]; !seen || positionBefore(observation.position, previous.position) {
			first[id] = observation
		}
	}
	clear(s.transcripts)
	for id := range s.activities {
		a := s.activities[id]
		origin := s.activityOrigins[id]
		if observation, seen := first[id]; seen {
			if positionBefore(observation.position, origin) {
				origin = observation.position
			}
			s.transcripts[id] = struct{}{}
			a.AnchorAt = apidto.FromTime(observation.at)
			if running, seen := s.runningPositions[id]; seen && positionBefore(running.position, observation.position) {
				a.AnchorAt = apidto.FromTime(running.at)
			}
		} else if anchor, seen := s.lifecycleAnchors[id]; seen {
			a.AnchorAt = apidto.FromTime(anchor)
		}
		a.SectionID = s.sectionAt(origin)
		s.activities[id] = a
	}
}

func (s *sectionIndex) sectionAt(position v2.HistoryPosition) string {
	if body := s.current.Body; body != nil && !positionBefore(position, body.First) && !positionBefore(body.Last, position) {
		return s.current.ID
	}
	for i := range s.closed {
		section := &s.closed[i]
		if body := section.Body; body != nil && !positionBefore(position, body.First) && !positionBefore(body.Last, position) {
			return section.ID
		}
	}
	return ""
}

func (s *sectionIndex) addFact(m *v2.EventMessage) {
	f := summaryFact{kind: m.Kind, source: m.Source, ts: m.Ts, end: m.Ts}
	if m.Text != nil {
		f.text = strings.TrimSpace(m.Text.Text) != ""
	}
	if m.TextDelta != nil {
		f.text = strings.TrimSpace(m.TextDelta.Text) != ""
	}
	if m.ToolUse != nil {
		f.tool = m.ToolUse.ToolUseID
	}
	if m.ToolResult != nil {
		f.tool = m.ToolResult.ToolUseID
	}
	if m.ToolOutputDelta != nil {
		f.tool = m.ToolOutputDelta.ToolUseID
	}
	if m.Result != nil {
		f.duration = m.Result.Duration
	}
	if m.System != nil {
		f.system = m.System.Subtype
	}
	f.globalQuota = m.RateLimit != nil && m.RateLimit.RateLimitType != "thread_goal"
	if m.RateLimit != nil {
		f.quotaStatus = m.RateLimit.Status
		f.quotaType = m.RateLimit.RateLimitType
		f.quotaUtilization = m.RateLimit.Utilization
	}
	if len(s.facts) > 0 && (f.kind == v2.EventKindTextDelta || f.kind == v2.EventKindThinkingDelta || f.kind == v2.EventKindToolOutputDelta) {
		last := &s.facts[len(s.facts)-1]
		if last.kind == f.kind && last.source == f.source && last.tool == f.tool {
			last.text = last.text || f.text
			last.end = max(last.end, f.end)
			return
		}
	}
	s.facts = append(s.facts, f)
}

func (s *sectionIndex) factGroups(facts []summaryFact) []summaryGroup {
	counter := summaryCounter{identified: map[string]int{}, legacy: map[string]legacySummaryTool{}, warnings: map[string]int{}, lastLegacy: -1}
	routes := make([]activityRoute, 0, len(s.routing))
	for route := range s.routing {
		routes = append(routes, route)
	}
	pending := map[string]int{}
	for tool, scopes := range s.pendingScopes {
		pending[tool] = len(scopes)
	}
	for i := range facts {
		f := &facts[i]
		if !f.globalQuota {
			if f.source.AgentID != "" {
				continue
			}
			if activityOwner(&f.source, routes, pending) != "" {
				continue
			}
		}
		m := v2.EventMessage{Kind: f.kind, Ts: f.ts, Source: f.source}
		text := ""
		if f.text {
			text = "text"
		}
		switch f.kind {
		case v2.EventKindText:
			m.Text = &v2.EventText{Text: text}
		case v2.EventKindTextDelta:
			m.TextDelta = &v2.EventTextDelta{Text: text}
		case v2.EventKindThinking:
			m.Thinking = &v2.EventThinking{}
		case v2.EventKindThinkingDelta:
			m.ThinkingDelta = &v2.EventThinkingDelta{}
		case v2.EventKindToolUse:
			m.ToolUse = &v2.EventToolUse{ToolUseID: f.tool}
		case v2.EventKindToolResult:
			m.ToolResult = &v2.EventToolResult{ToolUseID: f.tool}
		case v2.EventKindToolOutputDelta:
			m.ToolOutputDelta = &v2.EventToolOutputDelta{ToolUseID: f.tool}
		case v2.EventKindResult:
			if !historyChild(&f.source) {
				m.Result = &v2.EventResult{Duration: f.duration}
			}
		case v2.EventKindSystem:
			m.System = &v2.EventSystem{Subtype: f.system}
		case v2.EventKindRateLimit:
			m.RateLimit = &v2.EventRateLimit{Status: f.quotaStatus, RateLimitType: f.quotaType, Utilization: f.quotaUtilization}
		default:
		}
		counter.group(&m)
		if f.end > f.ts && len(counter.groups) > 0 {
			counter.groups[len(counter.groups)-1].end = max(counter.groups[len(counter.groups)-1].end, f.end)
		}
	}
	return counter.normalized()
}

// addSectionAsks sums each section's turns' waits for answers, the pending
// turn's included, within the section's duration.
func (s *sectionIndex) addSectionAsks(sections []v2.HistorySection) {
	asks := map[string]int64{}
	for i := range s.turns {
		asks[s.turns[i].SectionID] += s.turns[i].AskMS
	}
	asks[s.current.ID] += s.askMS
	for i := range sections {
		sections[i].AskMS = min(asks[sections[i].ID], sections[i].DurationMS)
	}
}

// noteIdle derives the task's idle state after the event at ts, in the order
// taskrun settles a turn. It is empty until the first turn starts.
func (s *sectionIndex) noteIdle(ts int64) {
	if s.idles.set(s.idleState(), ts) {
		s.revision++
	}
}

func (s *sectionIndex) idleState() v2.TaskState {
	f := &s.idles
	running := s.startPos.RecordID != 0 && !s.halted
	switch {
	case f.exited:
		return v2.TaskStateStopped
	case len(f.asks) > 0:
		return v2.TaskStateAsking
	case running || len(s.turns) == 0:
		return ""
	case f.exitPlan && f.plan:
		return v2.TaskStateHasPlan
	case f.continues || s.keepsRunning():
		return ""
	default:
		return v2.TaskStateWaiting
	}
}

// keepsRunning reports whether detached work keeps the task running after its
// turn ended: a detached subagent, or a command whose end wakes the agent.
func (s *sectionIndex) keepsRunning() bool {
	for id := range s.activities {
		if a := s.activities[id]; a.Background && a.Status == string(v2.EventNativeSubagentStatusRunning) {
			return true
		}
	}
	for i := range s.backgroundCommands {
		if c := &s.backgroundCommands[i]; c.Status == "running" && !c.Watch && c.WakesAgent {
			return true
		}
	}
	return false
}

type summaryCounter struct {
	groups         []summaryGroup
	identified     map[string]int
	legacy         map[string]legacySummaryTool
	warnings       map[string]int
	lastLegacy     int
	usageSinceTool bool
}

func (s *summaryCounter) group(m *v2.EventMessage) {
	// Retain only group identity, presence and timing: no transcript strings or
	// tool payloads enter the summary index, even for the current context.
	kind, key, text, delta, tools := "other", "", false, false, 0
	switch {
	case m.ToolUse != nil || m.ToolResult != nil || m.ToolOutputDelta != nil:
		id := ""
		if m.ToolUse != nil {
			id = m.ToolUse.ToolUseID
			tools = 1
		}
		if m.ToolResult != nil {
			id = m.ToolResult.ToolUseID
		}
		if m.ToolOutputDelta != nil {
			id = m.ToolOutputDelta.ToolUseID
		}
		kind = "action"
		toolKey := fmt.Sprintf("tool:%q", scopedTool(&m.Source, id))
		_, scoped := s.identified[toolKey]
		switch {
		case !m.Source.IsZero() || scoped:
			key = toolKey
		case m.ToolUse == nil:
			if legacy, ok := s.legacy[id]; ok && (m.ToolOutputDelta != nil || !legacy.completed) {
				s.groups[legacy.index].end = max(s.groups[legacy.index].end, m.Ts)
				if m.ToolResult != nil {
					legacy.completed = true
					s.legacy[id] = legacy
				}
				return
			}
			key = toolKey
		default:
			// Several source-free calls from one assistant message keep the
			// original action position, even with intervening commentary.
			// A usage observation marks the next assistant message.
			if !s.usageSinceTool && s.lastLegacy >= 0 {
				g := &s.groups[s.lastLegacy]
				g.tools++
				g.end = max(g.end, m.Ts)
				s.legacy[id] = legacySummaryTool{index: s.lastLegacy}
				return
			}
			s.usageSinceTool = false
		}
	case m.Text != nil || m.TextDelta != nil || m.Thinking != nil || m.ThinkingDelta != nil:
		kind = "action"
		if m.Text != nil {
			kind = "text"
			text = strings.TrimSpace(m.Text.Text) != ""
		}
		if m.TextDelta != nil {
			kind = "text"
			delta = true
			text = strings.TrimSpace(m.TextDelta.Text) != ""
		}
		if src := m.Source; src.ThreadID != "" && src.TurnID != "" && src.ItemID != "" {
			key = fmt.Sprintf("%q/%q/%q/%s", src.ThreadID, src.TurnID, src.ItemID, kind)
		}
	default:
		switch m.Kind {
		case v2.EventKindTodo, v2.EventKindSkillLoad, v2.EventKindLog, v2.EventKindSyncActivity, v2.EventKindCommitSnapshot, v2.EventKindNativeSubagent, v2.EventKindBackgroundCommand, v2.EventKindBackgroundRetired, v2.EventKindSubagentStart, v2.EventKindSubagentEnd:
			return
		case v2.EventKindUsage:
			s.usageSinceTool = true
			if len(s.groups) > 0 {
				last := &s.groups[len(s.groups)-1]
				if last.key == "" && (last.kind == "text" || last.kind == "action") {
					last.end = max(last.end, m.Ts)
					return
				}
			}
		case v2.EventKindRateLimit:
			if m.RateLimit == nil {
				return
			}
			rl := m.RateLimit
			if rl.Status == v2.EventRateLimitStatusAllowedWarning {
				percent := int(math.Round(rl.Utilization * 100))
				if previous, ok := s.warnings[rl.RateLimitType]; ok && previous == percent {
					return
				}
				s.warnings[rl.RateLimitType] = percent
			} else {
				delete(s.warnings, rl.RateLimitType)
				if rl.Status != v2.EventRateLimitStatusRejected {
					return
				}
			}
		default:
		}
	}
	if key == "" && len(s.groups) > 0 {
		last := &s.groups[len(s.groups)-1]
		if last.key == "" && last.tools == 0 && (m.ThinkingDelta != nil && last.kind == "action" || m.Thinking != nil && last.thinkingDelta && (last.kind == "action" || last.kind == "text" && !last.finalText)) {
			last.thinking = true
			last.thinkingDelta = last.thinkingDelta || m.ThinkingDelta != nil
			last.end = max(last.end, m.Ts)
			return
		}
	}
	if key != "" {
		if i, ok := s.identified[key]; ok {
			g := &s.groups[i]
			if kind == "text" {
				g.everText = g.everText || text
				if delta {
					g.text = g.text || text
				} else {
					g.text = text
				}
			}
			g.tools = max(g.tools, tools)
			g.end = max(g.end, m.Ts)
			return
		}
	}
	if key == "" && kind == "text" && len(s.groups) > 0 {
		last := &s.groups[len(s.groups)-1]
		if last.key == "" && (last.kind == "text" && (delta || last.delta) || last.kind == "action" && last.tools == 0) {
			last.kind = "text"
			if delta {
				last.text = last.text || text
			} else {
				last.text = text
			}
			last.delta = last.delta || delta
			last.everText = last.everText || text
			last.finalText = last.finalText || m.Text != nil
			last.end = max(last.end, m.Ts)
			return
		}
	}
	g := summaryGroup{kind: kind, key: key, text: text, delta: delta, tools: tools, start: m.Ts, end: m.Ts}
	g.everText = text
	g.thinking = m.Thinking != nil || m.ThinkingDelta != nil
	g.thinkingDelta = m.ThinkingDelta != nil
	g.finalText = m.Text != nil
	if m.Result != nil {
		g.result = true
		g.duration = int64(math.Round(m.Result.Duration * 1000))
	}
	if key != "" {
		s.identified[key] = len(s.groups)
	} else if m.ToolUse != nil {
		s.legacy[m.ToolUse.ToolUseID] = legacySummaryTool{index: len(s.groups)}
		s.lastLegacy = len(s.groups)
	}
	s.groups = append(s.groups, g)
}

func (s *summaryCounter) normalized() []summaryGroup {
	// Thinking embedded in blank text remains one message when it is alone.
	// Several thinking blocks in a run collapse together and discard blank text.
	groups := s.groups
	for i := range groups {
		g := &groups[i]
		if i > 0 && g.key == "" && g.kind == "text" && g.thinking {
			previous := &groups[i-1]
			if previous.key == "" && previous.kind == "action" && previous.tools > 0 {
				previous.thinking = true
				g.thinking = false
			}
		}
	}
	var run []int
	flush := func() {
		if len(run) > 1 {
			for _, i := range run {
				if groups[i].kind == "text" && !groups[i].everText {
					groups[i].kind = "action"
				}
			}
		}
		run = run[:0]
	}
	for i := range groups {
		g := &groups[i]
		if g.key != "" || g.kind != "text" && g.kind != "action" {
			flush()
			continue
		}
		if g.thinking {
			run = append(run, i)
		}
		if g.kind == "text" && g.text {
			flush()
		}
	}
	flush()
	return groups
}

type summaryGroup struct {
	kind          string
	key           string
	text          bool
	everText      bool
	delta         bool
	tools         int
	start         int64
	end           int64
	result        bool
	duration      int64
	thinking      bool
	thinkingDelta bool
	finalText     bool
}

type legacySummaryTool struct {
	index     int
	completed bool
}

// summaryFact contains presence and identity only. Pending delegation ownership
// can change after a context closes; these compact facts permit correcting its
// header without retaining or replaying transcript payloads.
type summaryFact struct {
	kind             v2.EventKind
	source           v2.EventMessageSource
	ts               int64
	end              int64
	tool             string
	system           v2.EventSystemSubtype
	text             bool
	duration         float64
	globalQuota      bool
	quotaStatus      v2.EventRateLimitStatus
	quotaType        string
	quotaUtilization float64
}

type toolKey struct {
	thread     string
	delegation string
	turn       string
	agent      string
	id         string
}

type toolStart struct {
	name string
	ts   int64
}

type activityRoute struct {
	id        string
	tool      string
	namespace string
}

// transcriptOrigin retains only correlation identity, never text or tool data.
type transcriptOrigin struct {
	agent     string
	tool      string
	namespace string
}

type transcriptObservation struct {
	position v2.HistoryPosition
	at       time.Time
}

// activityRun is one run of a native subagent, observed from first on. Its
// embedded facts are final once a later run replaces it; until then the owning
// activity holds them. SectionID is derived when published.
type activityRun struct {
	v2.HistoryActivityRun

	first v2.HistoryPosition
}

func positionBefore(a, b v2.HistoryPosition) bool {
	return a.RecordID < b.RecordID || a.RecordID == b.RecordID && a.Index < b.Index
}

type delegationScope struct {
	tool      string
	namespace string
}

func appendRecord(records []uint64, id uint64) []uint64 {
	if len(records) == 0 || records[len(records)-1] != id {
		return append(records, id)
	}
	return records
}

func appendRecordPrefix(dst, records []uint64, through uint64) []uint64 {
	end, found := slices.BinarySearch(records, through)
	if found {
		end++
	}
	return append(dst, records[:end]...)
}

func eventPosition(e *v2.HistoryEvent) v2.HistoryPosition {
	return v2.HistoryPosition{RecordID: e.RecordID, Index: e.Index}
}

func historyChild(src *v2.EventMessageSource) bool {
	return src.AgentID != "" || src.DelegationToolUseID != "" || src.RootThreadID != "" && src.ThreadID != "" && src.ThreadID != src.RootThreadID
}

// acceptedOutput mirrors task.AcceptedInputOutput for projected root events:
// output that proves the harness accepted the pending prompt.
func acceptedOutput(k v2.EventKind) bool {
	switch k {
	case v2.EventKindText, v2.EventKindTextDelta, v2.EventKindThinking, v2.EventKindThinkingDelta,
		v2.EventKindToolUse, v2.EventKindToolResult, v2.EventKindToolOutputDelta, v2.EventKindSkillLoad,
		v2.EventKindAsk, v2.EventKindTodo, v2.EventKindResult, v2.EventKindNativeSubagent,
		v2.EventKindBackgroundCommand, v2.EventKindWidget, v2.EventKindWidgetDelta:
		return true
	default:
		return false
	}
}

// turnActivity mirrors the root activity that starts a turn in TurnMetrics. A
// projected skill load is a confirmed read; inferred reads project nothing.
func turnActivity(k v2.EventKind) bool {
	switch k {
	case v2.EventKindText, v2.EventKindTextDelta, v2.EventKindThinking, v2.EventKindThinkingDelta,
		v2.EventKindToolUse, v2.EventKindToolResult, v2.EventKindToolOutputDelta, v2.EventKindSkillLoad,
		v2.EventKindAsk, v2.EventKindTodo, v2.EventKindWidget, v2.EventKindWidgetDelta:
		return true
	default:
		return false
	}
}

func rootEvent(m *v2.EventMessage) bool {
	return !historyChild(&m.Source) || m.Kind == v2.EventKindRateLimit && m.RateLimit != nil && m.RateLimit.RateLimitType != "thread_goal"
}

func scopedTool(src *v2.EventMessageSource, id string) toolKey {
	agentID := src.AgentID
	if src.ThreadID != "" || src.DelegationToolUseID != "" {
		agentID = ""
	}
	return toolKey{src.ThreadID, src.DelegationToolUseID, src.TurnID, agentID, id}
}

func resolvedSkills(loads []v2.EventSkillLoad) []v2.EventSkillLoad {
	out := []v2.EventSkillLoad{}
	for _, load := range loads {
		if load.Path == "" {
			var paths []v2.EventSkillLoad
			for _, other := range loads {
				if other.Skill == load.Skill && other.Path != "" {
					paths = append(paths, other)
				}
			}
			if len(paths) == 1 {
				load = paths[0]
			}
		}
		if !slices.Contains(out, load) {
			out = append(out, load)
		}
	}
	return out
}

func historyTime(ts int64) time.Time {
	if ts <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(ts).UTC()
}

func terminal(status string) bool {
	return status == "completed" || status == "failed" || status == "interrupted"
}

func countSection(section *v2.HistorySection, groups []summaryGroup) {
	section.TurnCount = 0
	section.ToolCount = 0
	section.TextCount = 0
	section.DurationMS = 0
	start, end := int64(0), int64(0)
	pending := false
	for _, g := range groups {
		if g.kind == "text" && !g.everText && !g.thinking && g.key == "" {
			continue
		}
		pending = true
		section.ToolCount += g.tools
		if g.kind == "text" {
			section.TextCount++
		}
		if g.start > 0 && (start == 0 || g.start < start) {
			start = g.start
		}
		end = max(end, g.end)
		if g.result {
			section.TurnCount++
			if g.duration > 0 {
				section.DurationMS += g.duration
			} else if start > 0 {
				section.DurationMS += max(int64(0), end-start)
			}
			start = 0
			end = 0
			pending = false
		}
	}
	if pending {
		section.TurnCount++
		if start > 0 {
			section.DurationMS += max(int64(0), end-start)
		}
	}
}

func validSlice(body v2.HistorySlice, through uint64) error {
	if body.First.RecordID == 0 || body.Last.RecordID > through || body.Last.RecordID < body.First.RecordID || body.Last.RecordID == body.First.RecordID && body.Last.Index < body.First.Index {
		return errors.New("invalid normalized history slice")
	}
	return nil
}

// appendRecordRange selects an indexed finite interval before copying record IDs.
func appendRecordRange(dst, records []uint64, first, through uint64) []uint64 {
	start, _ := slices.BinarySearch(records, first)
	end, found := slices.BinarySearch(records, through)
	if found {
		end++
	}
	return append(dst, records[start:end]...)
}
