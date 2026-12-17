// Quota notice parsing recognizes agy's in-band subscription quota text and its reset duration.

package antigravity

import (
	"bytes"
	"regexp"
	"time"

	"github.com/maruel/genai/acp"

	"github.com/caic-xyz/caic/backend/internal/agent"
)

// quotaNoticeMarker is a cheap filter that skips decoding nearly every record.
var quotaNoticeMarker = []byte("Individual quota reached")

// quotaNoticeText matches one whole agent_message_chunk that agy 1.5.24 and
// 1.5.25 send in place of a model call that the subscription quota refused.
// Group 1 holds the time until reset as a Go duration, such as "1h25m8s".
//
// TODO: Detect wording drift. A notice this pattern misses leaves a prompt's
// result successful and a woken turn running. agy 1.5.30 still matched in a
// task log, but nothing flags a change. Make
// internal/cmd/check-agent-logs report agent_message_chunk text that contains
// quotaNoticeMarker and fails this pattern.
var quotaNoticeText = regexp.MustCompile(`^\n⚠ Individual quota reached\. .*Resets in (\S+)\.\n$`)

// quotaNotice is a quota notice that the next output record may settle.
type quotaNotice struct {
	text     string
	resetsAt time.Time // Zero when the record has no producer time.
}

// parseQuotaNotice returns the notice that line carries, measuring its reset
// from at.
func parseQuotaNotice(line []byte, at time.Time) (quotaNotice, bool) {
	if !bytes.Contains(line, quotaNoticeMarker) {
		return quotaNotice{}, false
	}
	typ, err := agent.JSONString(line, "params", "update", "sessionUpdate")
	if err != nil || acp.UpdateType(typ) != acp.UpdateAgentMessageChunk {
		return quotaNotice{}, false
	}
	text, err := agent.JSONString(line, "params", "update", "content", "text")
	if err != nil {
		return quotaNotice{}, false
	}
	d, ok := quotaReset(text)
	if !ok {
		return quotaNotice{}, false
	}
	n := quotaNotice{text: text[1 : len(text)-1]}
	if !at.IsZero() {
		n.resetsAt = at.Add(d)
	}
	return n, true
}

// rateLimit is the rejected request-window limit that the notice reports.
func (n *quotaNotice) rateLimit() *agent.RateLimitMessage {
	return &agent.RateLimitMessage{
		Status:        agent.RateLimitStatusRejected,
		ResetsAt:      n.resetsAt,
		RateLimitType: "individual",
		Utilization:   1,
		QuotaProvider: agent.QuotaProviderAntigravity,
		QuotaLabel:    agent.QuotaProviderAntigravity.String(),
		QuotaWindow:   agent.QuotaWindowRequest,
	}
}

// quotaReset returns the time until reset that text, one whole
// agent_message_chunk, reports when it is a quota notice.
func quotaReset(text string) (time.Duration, bool) {
	m := quotaNoticeText.FindStringSubmatch(text)
	if m == nil {
		return 0, false
	}
	d, err := time.ParseDuration(m[1])
	if err != nil || d < 0 {
		return 0, false
	}
	return d, true
}
