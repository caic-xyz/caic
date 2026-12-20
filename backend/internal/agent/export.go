// Renders parsed task discussions as markdown with confirmed skills and reported native activity.

package agent

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"strings"

	v4 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"
)

// RenderDiscussion assembles a self-contained markdown document from task-owned
// parsed log data. It performs no physical log loading or harness parsing.
// Each native subagent renders once, with its final status, at its first
// report; the messages it produced render inside it rather than as the parent's.
func RenderDiscussion(meta *MetaMessage, result *MetaResultMessage, pr *MetaPRMessage, msgs []Message) string {
	var b strings.Builder
	title := meta.Title
	if title == "" {
		title = "Task Discussion"
	}
	fmt.Fprintf(&b, "# %s\n\n", title)

	// Metadata
	b.WriteString("## Metadata\n\n")
	if !promptInTranscript(meta.Prompt, msgs) {
		fmt.Fprintf(&b, "- **Prompt**: %s\n", meta.Prompt)
	}
	fmt.Fprintf(&b, "- **Harness**: %s\n", meta.Harness)
	reportedModel, reportedEffort := discussionReportedSettings(msgs)
	if reportedModel != "" {
		fmt.Fprintf(&b, "- **Model**: %s\n", reportedModel)
	}
	if reportedEffort != "" {
		fmt.Fprintf(&b, "- **Effort**: %s\n", reportedEffort)
	}
	for _, r := range meta.Repos {
		branch := r.Branch
		if r.BaseBranch != "" {
			branch = r.BaseBranch + ".." + r.Branch
		}
		fmt.Fprintf(&b, "- **Repo**: %s (`%s`)\n", r.Name, branch)
	}
	if started := meta.StartedAt.AsTime(); !started.IsZero() {
		fmt.Fprintf(&b, "- **Started**: %s\n", started.Format("2006-01-02 15:04:05"))
	}

	var flags []string
	if meta.Tailscale {
		flags = append(flags, "tailscale")
	}
	if meta.USB {
		flags = append(flags, "usb")
	}
	if meta.Display {
		flags = append(flags, "display")
	}
	if meta.Sudo {
		flags = append(flags, "sudo")
	}
	if len(flags) > 0 {
		fmt.Fprintf(&b, "- **Flags**: %s\n", strings.Join(flags, ", "))
	}

	if pr != nil && pr.ForgePR > 0 {
		fmt.Fprintf(&b, "- **PR**: %s/%s#%d\n", pr.ForgeOwner, pr.ForgeRepo, pr.ForgePR)
	}

	if result != nil {
		fmt.Fprintf(&b, "- **State**: %s\n", result.State)
		if result.CostUSD > 0 {
			fmt.Fprintf(&b, "- **Cost**: $%.4f\n", result.CostUSD)
		}
		if result.Duration > 0 {
			dur := result.Duration // seconds
			switch {
			case dur >= 3600:
				fmt.Fprintf(&b, "- **Duration**: %.1fh\n", dur/3600)
			case dur >= 60:
				fmt.Fprintf(&b, "- **Duration**: %.1fm\n", dur/60)
			default:
				fmt.Fprintf(&b, "- **Duration**: %.0fs\n", dur)
			}
		}
		if result.NumTurns > 0 {
			fmt.Fprintf(&b, "- **Turns**: %d\n", result.NumTurns)
		}
		if result.Error != "" {
			fmt.Fprintf(&b, "- **Error**: %s\n", result.Error)
		}
		if result.AgentResult != "" {
			fmt.Fprintf(&b, "- **Result**: %s\n", result.AgentResult)
		}
	}

	b.WriteString("\n---\n\n")
	newDiscussion(msgs).render(&b, "", 0)
	return b.String()
}

// promptInTranscript reports whether a root user message repeats prompt.
func promptInTranscript(prompt string, msgs []Message) bool {
	prompt = strings.TrimSpace(prompt)
	for _, msg := range msgs {
		if m, ok := msg.(*UserInputMessage); ok && !m.Provenance().IsChild() && strings.TrimSpace(m.Text) == prompt {
			return true
		}
	}
	return false
}

func discussionReportedSettings(msgs []Message) (model, effort string) {
	var metadata SessionMetadata
	for _, msg := range msgs {
		metadata.Apply(msg)
	}
	return metadata.ReportedModel, metadata.ReportedEffort
}

// discussion splits a task's messages into the root transcript and one
// transcript per native agent. Stream "" is the root.
type discussion struct {
	streams map[string][]discussionItem
	agents  map[string]*discussionAgent
	outputs map[ToolKey]string
}

func newDiscussion(msgs []Message) *discussion {
	d := &discussion{
		streams: make(map[string][]discussionItem),
		agents:  make(map[string]*discussionAgent),
		outputs: make(map[ToolKey]string),
	}
	delegations := make(map[string]string)
	for _, msg := range msgs {
		switch m := msg.(type) {
		case *NativeSubagentMessage:
			d.fold(&m.Subagent)
			if m.Subagent.ToolUseID != "" {
				delegations[m.Subagent.ToolUseID] = m.Subagent.ID
			}
		case *ToolOutputDeltaMessage:
			key := ToolKeyForSource(m.Provenance(), m.ToolUseID)
			if m.Replace {
				d.outputs[key] = m.Delta
			} else {
				d.outputs[key] += m.Delta
			}
		}
	}
	owner := func(s *v4.MessageSource, self string) string {
		id := s.AgentID
		if id == "" && s.DelegationToolUseID != "" {
			id = delegations[s.DelegationToolUseID]
		}
		if id == "" && s.IsChild() {
			id = "thread:" + s.ThreadID
		}
		if id == self {
			return ""
		}
		return id
	}
	// Reported skill reads precede their machinery. Inferred file reads remain
	// ordinary visible tools, even when their contents confirm a loaded skill.
	var skillTools SkillToolTracker
	var skills SkillReadTracker
	seenTools := make(map[ToolKey]struct{})
	for _, msg := range msgs {
		countable, confirmed := skills.Confirm(msg)
		if _, load := msg.(*SkillLoadMessage); load && !countable {
			continue
		}
		var self string
		if m, ok := msg.(*NativeSubagentMessage); ok {
			self = m.Subagent.ID
		}
		stream := owner(msg.Provenance(), self)
		if skillTools.Observe(msg) {
			d.add(stream, confirmed...)
			continue
		}
		if tu, ok := msg.(*ToolUseMessage); ok && !isInputEmpty(tu.Input) {
			key := ToolKeyForSource(tu.Provenance(), tu.ToolUseID)
			if _, seen := seenTools[key]; seen {
				continue
			}
			seenTools[key] = struct{}{}
		}
		d.add(stream, msg)
		d.add(stream, confirmed...)
	}
	return d
}

// fold merges a lifecycle update into its agent. A later update keeps the
// earlier model, effort, prompt, and result when it omits them.
func (d *discussion) fold(sub *NativeSubagent) {
	a := d.agents[sub.ID]
	if a == nil {
		d.agents[sub.ID] = &discussionAgent{sub: *sub, reported: true}
		return
	}
	prev := a.sub
	a.sub = *sub
	a.reported = true
	for _, f := range []struct{ dst, src *string }{
		{&a.sub.Label, &prev.Label},
		{&a.sub.Kind, &prev.Kind},
		{&a.sub.Model, &prev.Model},
		{&a.sub.Effort, &prev.Effort},
		{&a.sub.Prompt, &prev.Prompt},
		{&a.sub.Result, &prev.Result},
	} {
		if *f.dst == "" {
			*f.dst = *f.src
		}
	}
}

// add appends msgs to stream. A native agent's messages also anchor the agent
// in the stream that first reports it.
func (d *discussion) add(stream string, msgs ...Message) {
	for _, msg := range msgs {
		if m, ok := msg.(*NativeSubagentMessage); ok {
			d.anchor(stream, m.Subagent.ID)
			continue
		}
		d.ensure(stream)
		d.streams[stream] = append(d.streams[stream], discussionItem{msg: msg})
	}
}

// ensure anchors a non-root stream's agent, creating one for a child thread
// without a reported agent.
func (d *discussion) ensure(stream string) {
	if stream == "" {
		return
	}
	if d.agents[stream] == nil {
		label := strings.TrimPrefix(stream, "thread:")
		d.agents[stream] = &discussionAgent{sub: NativeSubagent{ID: label, Label: label}}
	}
	d.anchor("", stream)
}

func (d *discussion) anchor(stream, id string) {
	a := d.agents[id]
	if a.anchored {
		return
	}
	a.anchored = true
	d.ensure(stream)
	d.streams[stream] = append(d.streams[stream], discussionItem{agent: id})
}

func (d *discussion) render(b *strings.Builder, stream string, depth int) {
	for _, item := range d.streams[stream] {
		if item.agent != "" {
			d.renderAgent(b, item.agent, depth)
			continue
		}
		d.renderMsg(b, item.msg, depth)
	}
}

// heading returns the markdown heading prefix for a root level nested depth
// agents deep.
func heading(level, depth int) string {
	if depth > 0 {
		level = 3 + depth
	}
	return strings.Repeat("#", min(level, 6))
}

func (d *discussion) renderAgent(b *strings.Builder, id string, depth int) {
	a := d.agents[id]
	sub := a.sub
	kind := "agent"
	if sub.Scope == NativeSubagentScopeBatch {
		kind = "batch"
	} else if !a.reported {
		kind = "thread"
	}
	label := sub.Label
	if label == "" {
		label = sub.ID
	}
	status := string(sub.Status)
	if sub.Status == NativeSubagentStatusUnknown {
		status = "completion not reported"
	}
	var parts []string
	if a.reported {
		parts = append(parts, status)
	}
	for _, s := range []string{sub.Kind, sub.Model, sub.Effort} {
		if s != "" {
			parts = append(parts, s)
		}
	}
	fmt.Fprintf(b, "%s 🤖 Native %s: %s", heading(3, depth), kind, label)
	if len(parts) > 0 {
		fmt.Fprintf(b, " — %s", strings.Join(parts, " · "))
	}
	b.WriteString("\n\n")
	if a.reported && sub.Status == NativeSubagentStatusUnknown {
		fmt.Fprintf(b, "**Identity**: `%s`\n\n", sub.ID)
	}
	if sub.Prompt != "" {
		fmt.Fprintf(b, "**Prompt**: %s\n\n", sub.Prompt)
	}
	d.render(b, id, depth+1)
	switch {
	case sub.Result != "" && !d.saidResult(id, sub.Result):
		fmt.Fprintf(b, "**Result**: %s\n\n", sub.Result)
	case sub.Result == "" && a.reported && sub.Status == NativeSubagentStatusUnknown:
		b.WriteString("No result reported by the harness.\n\n")
	}
}

// saidResult reports whether the agent's own transcript already contains its
// result as text.
func (d *discussion) saidResult(id, result string) bool {
	result = strings.TrimSpace(result)
	for _, item := range d.streams[id] {
		if m, ok := item.msg.(*TextMessage); ok && strings.TrimSpace(m.Text) == result {
			return true
		}
	}
	return false
}

// renderMsg writes a single message to the markdown builder.
func (d *discussion) renderMsg(b *strings.Builder, msg Message, depth int) {
	switch m := msg.(type) {
	case *UserInputMessage:
		if m.Text == "" && len(m.Images) == 0 {
			return
		}
		fmt.Fprintf(b, "%s User\n\n", heading(2, depth))
		if m.Text != "" {
			b.WriteString(m.Text)
			b.WriteString("\n")
		}
		if len(m.Images) > 0 {
			fmt.Fprintf(b, "\n*(%d image(s) attached)*\n", len(m.Images))
		}
		b.WriteString("\n")

	case *TextMessage:
		text := strings.TrimSpace(m.Text)
		if text == "" {
			return
		}
		fmt.Fprintf(b, "%s Assistant\n\n", heading(2, depth))
		b.WriteString(text)
		b.WriteString("\n\n")

	case *ThinkingMessage:
		text := strings.TrimSpace(m.Text)
		if text == "" {
			return
		}
		const maxThinking = 500
		truncated := text
		if len(text) > maxThinking {
			truncated = text[:maxThinking] + "..."
		}
		b.WriteString("<details><summary>💭 Thinking</summary>\n\n")
		b.WriteString(truncated)
		b.WriteString("\n\n</details>\n\n")

	case *ToolUseMessage:
		// Skip tool use messages whose input is empty or just {};
		// some harnesses (e.g. OpenCode) announce tools before the
		// real input arrives in a subsequent update.
		if isInputEmpty(m.Input) {
			return
		}
		fmt.Fprintf(b, "%s 🔧 Tool: `%s`\n", heading(3, depth), m.Name)
		renderToolInput(b, m.Name, m.Input)
		b.WriteString("\n")

	case *ToolResultMessage:
		if m.Error != "" {
			fmt.Fprintf(b, "⚠️ Tool error: %s\n\n", m.Error)
		} else if out := d.outputs[ToolKeyForSource(m.Provenance(), m.ToolUseID)]; strings.TrimSpace(out) != "" {
			writeFenced(b, "text", outputExcerpt(out))
			b.WriteString("\n")
		}

	case *SkillLoadMessage:
		fmt.Fprintf(b, "**Loaded skill**: `%s`\n\n", m.Skill)

	case *SystemMessage:
		if m.Subtype == v4.SystemSubtypeCompactBoundary {
			b.WriteString("---\n*Context compaction boundary*\n\n---\n\n")
		}

	case *ResultMessage, *UsageMessage, *TextDeltaMessage, *ThinkingDeltaMessage,
		*ToolOutputDeltaMessage, *WidgetDeltaMessage, *WidgetMessage,
		*RateLimitMessage, *RawMessage, *PendingUserActionMessage, *MetaTitleMessage,
		*LogMessage, *SyncActivityMessage, *DiffStatMessage, *UnmappedReposMessage, *ExitMessage,
		*AskMessage, *TodoMessage, *NativeSubagentMessage:
		// Skip: already captured in metadata, streaming deltas, folded into
		// the agent section, or not useful for the exported discussion.
	}
}

// discussionItem is a message to render, or the anchor of a native agent.
type discussionItem struct {
	msg   Message
	agent string
}

// discussionAgent is the folded state of one native agent or, when the harness
// reports none, of the child thread that produced messages.
type discussionAgent struct {
	sub      NativeSubagent
	reported bool
	anchored bool
}

// outputExcerpt keeps the first lines of a tool's output.
func outputExcerpt(out string) string {
	const maxLines, maxRunes = 12, 800
	out = strings.TrimRight(out, "\n")
	lines := strings.Split(out, "\n")
	cut := len(lines) > maxLines
	if cut {
		lines = lines[:maxLines]
	}
	excerpt := strings.Join(lines, "\n")
	if r := []rune(excerpt); len(r) > maxRunes {
		excerpt, cut = string(r[:maxRunes]), true
	}
	if cut {
		excerpt += "\n..."
	}
	return excerpt
}

// writeFenced writes body in a code fence longer than any backtick run in it.
func writeFenced(b *strings.Builder, lang, body string) {
	run, longest := 0, 0
	for _, c := range body {
		if c == '`' {
			run++
			longest = max(longest, run)
		} else {
			run = 0
		}
	}
	fence := strings.Repeat("`", max(3, longest+1))
	fmt.Fprintf(b, "%s%s\n%s\n%s\n", fence, lang, body, fence)
}

// renderToolInput writes a human-readable summary of tool arguments.
func renderToolInput(b *strings.Builder, name string, raw jsontext.Value) {
	if len(raw) == 0 {
		return
	}
	var inp map[string]any
	if err := json.Unmarshal(raw, &inp); err != nil {
		return
	}

	switch name {
	case ToolBash, "Shell", "Terminal":
		if cmd, ok := inp["command"].(string); ok && cmd != "" {
			fmt.Fprintf(b, "\n```bash\n%s\n```\n", cmd)
		} else if cmd, ok := inp["cmd"].(string); ok && cmd != "" {
			fmt.Fprintf(b, "\n```bash\n%s\n```\n", cmd)
		}

	case ToolEdit:
		if p := toolStr(inp, "path", "file_path", "filePath"); p != "" {
			fmt.Fprintf(b, "\n**File**: `%s`\n", p)
		}
		old := toolStr(inp, "old_text", "old_string", "oldString")
		newText := toolStr(inp, "new_text", "new_string", "newString")
		if old != "" || newText != "" {
			b.WriteString("\n```diff\n")
			if old != "" {
				fmt.Fprintf(b, "- %s\n", trunc(old, 200))
			}
			if newText != "" {
				fmt.Fprintf(b, "+ %s\n", trunc(newText, 200))
			}
			b.WriteString("```\n")
		}

	case ToolWrite:
		if p := toolStr(inp, "path", "file_path", "filePath"); p != "" {
			fmt.Fprintf(b, "\n**File**: `%s`\n", p)
		}
		if c, ok := inp["content"].(string); ok && c != "" {
			fmt.Fprintf(b, "\n```\n%s\n```\n", trunc(c, 300))
		}

	case ToolRead:
		if p := toolStr(inp, "path", "file_path", "filePath"); p != "" {
			fmt.Fprintf(b, "\n**File**: `%s`\n", p)
		}

	case ToolGlob, ToolGrep, "Search":
		if p := toolStr(inp, "pattern", "query", "glob"); p != "" {
			fmt.Fprintf(b, "\n**Pattern**: `%s`\n", p)
		}

	case ToolWebFetch:
		if u, ok := inp["url"].(string); ok && u != "" {
			fmt.Fprintf(b, "\n**URL**: `%s`\n", u)
		}

	case ToolWebSearch:
		if q, ok := inp["query"].(string); ok && q != "" {
			fmt.Fprintf(b, "\n**Query**: `%s`\n", q)
		}

	default:
		summary := string(raw)
		if len(summary) > 300 {
			summary = summary[:300]
		}
		fmt.Fprintf(b, "\n```json\n%s\n```\n", summary)
	}
}

// isInputEmpty reports whether raw is nil, "null", or "{}".
func isInputEmpty(raw jsontext.Value) bool {
	if len(raw) == 0 {
		return true
	}
	switch string(raw) {
	case "{}", "null", `""`:
		return true
	}
	return false
}

// toolStr returns the first non-empty value from the map under one of the
// given keys.
func toolStr(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && s != "" {
			return s
		}
	}
	return ""
}

// trunc returns s truncated to limit runes, appending "..." if needed.
func trunc(s string, limit int) string {
	runes := []rune(s)
	if len(runes) <= limit {
		return s
	}
	return string(runes[:limit]) + "..."
}
