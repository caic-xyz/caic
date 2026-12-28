// Folds the context size of each native subagent from its latest API call.

package history

import (
	"cmp"
	"time"

	"github.com/caic-xyz/caic/backend/internal/agent"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
)

// childContext is the context that one API call of a subagent filled.
type childContext struct {
	at     time.Time
	tokens int
}

// childContexts folds raw records into the latest context of each subagent
// transcript. The zero value is ready to use.
type childContexts struct {
	latest map[transcriptOrigin]childContext
}

// observe folds one raw record. A usage record counts only when it covers a
// single call, as in [callFold]: a cumulative delta can span several and would
// overstate the context. An unmarked record that repeats a call's input
// changes nothing.
func (c *childContexts) observe(msg agent.Message, at time.Time) {
	m, ok := msg.(*agent.UsageMessage)
	if !ok || !m.PerCall && (m.ModelDerived || m.ReportedModel == "") {
		return
	}
	source := &m.Source
	tokens := m.Usage.ContextTokens()
	origin := transcriptOrigin{agent: source.AgentID}
	if origin.agent == "" {
		origin.tool = source.DelegationToolUseID
		origin.namespace = cmp.Or(source.RootThreadID, source.ThreadID)
	}
	if tokens == 0 || origin.agent == "" && origin.tool == "" {
		return
	}
	if c.latest == nil {
		c.latest = map[transcriptOrigin]childContext{}
	}
	c.latest[origin] = childContext{at: at, tokens: tokens}
}

// byActivity resolves each transcript to the subagent that owns it.
func (c *childContexts) byActivity(routes []activityRoute, pending map[string]int) map[string]childContext {
	out := make(map[string]childContext, len(c.latest))
	for origin, context := range c.latest {
		id := activityOwner(&v2.EventMessageSource{AgentID: origin.agent, DelegationToolUseID: origin.tool, RootThreadID: origin.namespace}, routes, pending)
		if old, ok := out[id]; id != "" && (!ok || context.at.After(old.at)) {
			out[id] = context
		}
	}
	return out
}
