// Encodes semantic controls and forwards exact native records to physical journal writers.

package agent

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"

	"github.com/caic-xyz/caic/backend/internal/taskslog"

	v4 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"
)

// MarshalLogMessage encodes one semantic backend control as a v3 record.
func MarshalLogMessage(m Message) ([]byte, error) {
	if _, ok := m.(*RawMessage); ok {
		return nil, errors.New("raw messages must be appended as native records")
	}
	token, err := v3ControlToken(m)
	if err != nil {
		return nil, err
	}
	var record any
	switch m := m.(type) {
	case *TextMessage:
		r := v4.TextMessage(*m)
		r.MessageType = string(token)
		record = r
	case *UserInputMessage:
		r := v4.UserInputMessage(*m)
		r.MessageType = string(token)
		record = r
	case *SystemMessage:
		r := v4.SystemMessage(*m)
		r.MessageType = string(token)
		record = r
	case *LogMessage:
		r := v4.LogMessage(*m)
		r.MessageType = string(token)
		record = r
	case *SyncActivityMessage:
		r := v4.SyncActivityMessage(*m)
		r.MessageType = string(token)
		record = r
	case *StrippedEnvMessage:
		r := v4.StrippedEnvMessage(*m)
		r.MessageType = string(token)
		record = r
	case *DiffStatMessage:
		r := v4.DiffStatMessage(*m)
		r.MessageType = string(token)
		record = r
	case *ExitMessage:
		r := v4.ExitMessage(*m)
		r.MessageType = string(token)
		record = r
	case *MetaSessionMessage:
		r := v4.MetaSessionMessage(*m)
		r.MessageType = string(token)
		record = r
	case *RelayGenerationMessage:
		r := v4.RelayGenerationMessage(*m)
		r.MessageType = string(token)
		record = r
	case *ModelInfoMessage:
		r := v4.ModelInfoMessage(*m)
		r.MessageType = string(token)
		record = r
	case *MetaResultMessage:
		r := v4.MetaResultMessage(*m)
		r.MessageType = string(token)
		record = r
	case *MetaPRMessage:
		r := v4.MetaPRMessage(*m)
		r.MessageType = string(token)
		record = r
	case *MetaTitleMessage:
		r := v4.MetaTitleMessage(*m)
		r.MessageType = string(token)
		record = r
	case *TurnCommitSnapshotMessage:
		r := v4.TurnCommitSnapshotMessage(*m)
		r.MessageType = string(token)
		record = r
	case *UnmappedReposMessage:
		r := v4.UnmappedReposMessage(*m)
		r.MessageType = string(token)
		record = r
	case *PendingUserActionMessage:
		r := v4.PendingUserActionMessage(*m)
		r.MessageType = string(token)
		record = r
	default:
		return nil, fmt.Errorf("message type %q is not a task-log control", m.Type())
	}
	// Released controls sort top-level members and map keys.
	data, err := json.Marshal(record, json.Deterministic(true))
	if err != nil {
		return nil, err
	}
	var fields map[string]jsontext.Value
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, err
	}
	return json.Marshal(fields, json.Deterministic(true))
}

// RecordedLog encodes runtime controls over an owned physical byte writer.
type RecordedLog struct{ writer taskslog.Writer }

// NewRecordedLog transfers the writer's close ownership to the agent recorder.
func NewRecordedLog(writer taskslog.Writer) *RecordedLog { return &RecordedLog{writer: writer} }

// AppendRecord forwards exact bytes; append provenance belongs to the task owner.
func (l *RecordedLog) AppendRecord(record PhysicalRecord) error {
	return l.writer.Append(record.Encoded)
}

// AppendMessage encodes one caic-owned control before writing it.
func (l *RecordedLog) AppendMessage(m Message) error {
	data, err := MarshalLogMessage(m)
	if err != nil {
		return err
	}
	return l.writer.Append(append(data, '\n'))
}

// Close closes the owned byte writer.
func (l *RecordedLog) Close() error { return l.writer.Close() }
