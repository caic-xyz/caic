// Selects superseded streamed Pi content deltas and tool execution updates for settled logs.

package pi

import (
	"errors"
	"fmt"

	"github.com/buger/jsonparser"
	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/maruel/genai/providers/pi"
)

// streamBlock identifies one content block of one native message. Pi updates
// carry no message identity, so message counts the message_start and
// message_end boundaries before the block in log order.
type streamBlock struct {
	message int
	index   int64
}

// streamTrim drops content deltas of blocks that a message_end repeats and
// superseded or empty tool_execution_update records. Pi streams each content
// block as start, deltas and end updates, then emits the consolidated assistant
// message in message_end, which is the projection's only source of final text
// and thinking. A block is settled when its end update arrived and its message
// then reached a non-error assistant message_end. A block without an end, a
// message without message_end (crash, restart), and an error stop, whose
// message_end projects only the error, keep their deltas.
//
// Each tool_execution_update carries the tool's full cumulative partialResult
// and has no metadata, accounting, or native-subagent side effects. For each
// tool execution (delimited by tool_execution_start, tool_execution_end, and
// agent run boundaries), only the latest non-empty update per toolCallId is
// retained; earlier updates and empty/"(running...)" placeholders are elided.
// Updates without a toolCallId are kept untouched.
//
// The first text or thinking delta after any other native record also stays:
// it is the earliest activity of its run, which proves input acceptance and
// starts the fallback turn clock of a result without a native duration.
type streamTrim struct {
	settled map[streamBlock]struct{}
	ended   []int64 // Ended block indexes of the current observed message.
	// lastToolUpdate tracks the most recent non-empty tool_execution_update
	// sequence per open toolCallId during Observe; keptToolUpdates records
	// only the surviving sequences so memory scales with tool executions
	// rather than total updates.
	lastToolUpdate  map[string]int
	keptToolUpdates map[int]struct{}
	// Each pass counts message boundaries and records independently over the
	// same native output sequence.
	observed int
	decided  int
	obsSeq   int
	decSeq   int
	// active is set once a text or thinking delta follows the last record
	// other than message_update.
	active bool
}

// Observe records settled blocks and surviving tool execution updates.
func (s *streamTrim) Observe(line []byte) error {
	seq := s.obsSeq
	s.obsSeq++
	ev, err := decodeStreamEvent(line)
	if err != nil {
		return err
	}
	switch ev.eventType {
	case pi.EventMessageStart:
		s.ended = s.ended[:0]
	case pi.EventMessageEnd:
		role, err := agent.JSONString(line, "message", "role")
		if err != nil {
			return err
		}
		stop, err := agent.JSONString(line, "message", "stopReason")
		if err != nil {
			return err
		}
		if pi.Role(role) == pi.RoleAssistant && pi.StopReason(stop) != pi.StopReasonError {
			for _, i := range s.ended {
				s.settled[streamBlock{message: s.observed, index: i}] = struct{}{}
			}
		}
		s.ended = s.ended[:0]
	case pi.EventMessageUpdate:
		switch ev.deltaType {
		case pi.DeltaTextEnd, pi.DeltaThinkEnd, pi.DeltaToolEnd:
			if ev.identified {
				s.ended = append(s.ended, ev.index)
			}
		default:
		}
	case pi.EventToolExecStart, pi.EventToolExecEnd:
		id, err := agent.JSONString(line, "toolCallId")
		if err != nil {
			return err
		}
		if id != "" {
			if prev, ok := s.lastToolUpdate[id]; ok {
				s.keepToolUpdate(prev)
				delete(s.lastToolUpdate, id)
			}
		}
	case pi.EventAgentStart, pi.EventAgentEnd, pi.EventAgentSettled:
		s.flushToolUpdates()
	case pi.EventToolExecUpdate:
		id, err := agent.JSONString(line, "toolCallId")
		if err != nil {
			return err
		}
		hasOutput, err := toolUpdateHasOutput(line)
		if err != nil {
			return err
		}
		if id == "" {
			s.keepToolUpdate(seq)
		} else if hasOutput {
			if s.lastToolUpdate == nil {
				s.lastToolUpdate = make(map[string]int)
			}
			s.lastToolUpdate[id] = seq
		}
	default:
	}
	s.observed += boundary(ev.eventType)
	return nil
}

// Superseded reports whether line is a delta of a settled block or a superseded
// tool execution update.
func (s *streamTrim) Superseded(line []byte) (bool, error) {
	seq := s.decSeq
	s.decSeq++
	ev, err := decodeStreamEvent(line)
	if err != nil {
		return false, err
	}
	block := streamBlock{message: s.decided, index: ev.index}
	s.decided += boundary(ev.eventType)
	if ev.eventType == pi.EventToolExecUpdate {
		s.active = false
		s.flushToolUpdates()
		_, keep := s.keptToolUpdates[seq]
		return !keep, nil
	}
	if ev.eventType != pi.EventMessageUpdate {
		s.active = false
		return false, nil
	}
	switch ev.deltaType {
	case pi.DeltaTextDelta, pi.DeltaThinkDelta:
		if !s.active {
			s.active = true
			return false, nil
		}
	case pi.DeltaToolDelta:
	default:
		return false, nil
	}
	if !ev.identified {
		return false, nil
	}
	_, settled := s.settled[block]
	return settled, nil
}

func (s *streamTrim) keepToolUpdate(seq int) {
	if s.keptToolUpdates == nil {
		s.keptToolUpdates = make(map[int]struct{})
	}
	s.keptToolUpdates[seq] = struct{}{}
}

func (s *streamTrim) flushToolUpdates() {
	for _, seq := range s.lastToolUpdate {
		s.keepToolUpdate(seq)
	}
	clear(s.lastToolUpdate)
}

// toolUpdateHasOutput reports whether a tool_execution_update record produces a
// ToolOutputDeltaMessage in parseToolExecUpdate (non-empty text distinct from
// runningPlaceholder), without copying multi-kilobyte partialResult payloads.
func toolUpdateHasOutput(line []byte) (bool, error) {
	partial, kind, _, err := jsonparser.Get(line, "partialResult")
	if errors.Is(err, jsonparser.KeyPathNotFoundError) || kind == jsonparser.Null {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if kind != jsonparser.Object {
		return false, fmt.Errorf("partialResult is %v, want object or null", kind)
	}
	content, kind, _, err := jsonparser.Get(partial, "content")
	if errors.Is(err, jsonparser.KeyPathNotFoundError) || kind == jsonparser.Null {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	switch kind {
	case jsonparser.String:
		text, err := jsonparser.ParseString(content)
		if err != nil {
			return false, err
		}
		return text != "" && text != runningPlaceholder, nil
	case jsonparser.Array:
		var prefix [len(runningPlaceholder) + 1]byte
		n := 0
		var elemErr error
		_, err := jsonparser.ArrayEach(content, func(elem []byte, elemKind jsonparser.ValueType, _ int, cbErr error) {
			if elemErr != nil {
				return
			}
			if cbErr != nil {
				elemErr = cbErr
				return
			}
			if elemKind != jsonparser.Object {
				elemErr = fmt.Errorf("partialResult content element is %v, want object", elemKind)
				return
			}
			text, err := agent.JSONString(elem, "text")
			if err != nil {
				elemErr = err
				return
			}
			if n < len(prefix) {
				n += copy(prefix[n:], text)
			}
		})
		if err != nil {
			return false, err
		}
		if elemErr != nil {
			return false, elemErr
		}
		return n > 0 && string(prefix[:n]) != runningPlaceholder, nil
	default:
		return false, fmt.Errorf("partialResult content is %v, want array, string, or null", kind)
	}
}

// streamEvent is the discriminators and block index of one native record.
// identified is false for records other than message_update and for updates
// without a content index.
type streamEvent struct {
	eventType  pi.EventType
	deltaType  pi.DeltaType
	index      int64
	identified bool
}

// decodeStreamEvent reads only the discriminators and the content index:
// payloads are left undecoded so that a field this rule does not read cannot
// fail settlement.
func decodeStreamEvent(line []byte) (streamEvent, error) {
	var ev streamEvent
	typ, err := agent.JSONString(line, "type")
	if err != nil {
		return ev, err
	}
	ev.eventType = pi.EventType(typ)
	if ev.eventType != pi.EventMessageUpdate {
		return ev, nil
	}
	delta, err := agent.JSONString(line, "assistantMessageEvent", "type")
	if err != nil {
		return ev, err
	}
	ev.deltaType = pi.DeltaType(delta)
	ev.index, err = jsonparser.GetInt(line, "assistantMessageEvent", "contentIndex")
	if errors.Is(err, jsonparser.KeyPathNotFoundError) {
		return ev, nil
	}
	if err != nil {
		return ev, err
	}
	ev.identified = true
	return ev, nil
}

// boundary counts a message boundary. Counting message_end too keeps a stray
// update after it out of the settled message.
func boundary(t pi.EventType) int {
	if t == pi.EventMessageStart || t == pi.EventMessageEnd {
		return 1
	}
	return 0
}
