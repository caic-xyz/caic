// Encodes semantic controls and forwards exact native records to physical journal writers.

package agent

import (
	"fmt"

	"github.com/caic-xyz/caic/backend/internal/taskslog"

	v4 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"
)

// MarshalLogMessage encodes one semantic backend control as a task-log record.
func MarshalLogMessage(m Message) ([]byte, error) {
	var record any
	switch m := m.(type) {
	case *TextMessage:
		record = (*v4.TextMessage)(m)
	case *UserInputMessage:
		record = (*v4.UserInputMessage)(m)
	case *SystemMessage:
		record = (*v4.SystemMessage)(m)
	case *LogMessage:
		record = (*v4.LogMessage)(m)
	case *SyncActivityMessage:
		record = (*v4.SyncActivityMessage)(m)
	case *StrippedEnvMessage:
		record = (*v4.StrippedEnvMessage)(m)
	case *DiffStatMessage:
		record = (*v4.DiffStatMessage)(m)
	case *ExitMessage:
		record = (*v4.ExitMessage)(m)
	case *MetaSessionMessage:
		record = (*v4.MetaSessionMessage)(m)
	case *RelayGenerationMessage:
		record = (*v4.RelayGenerationMessage)(m)
	case *ModelInfoMessage:
		record = (*v4.ModelInfoMessage)(m)
	case *MetaResultMessage:
		record = (*v4.MetaResultMessage)(m)
	case *MetaPRMessage:
		record = (*v4.MetaPRMessage)(m)
	case *MetaTitleMessage:
		record = (*v4.MetaTitleMessage)(m)
	case *TurnCommitSnapshotMessage:
		record = (*v4.TurnCommitSnapshotMessage)(m)
	case *UnmappedReposMessage:
		record = (*v4.UnmappedReposMessage)(m)
	case *PendingUserActionMessage:
		record = (*v4.PendingUserActionMessage)(m)
	default:
		return nil, fmt.Errorf("%T is not a task-log control", m)
	}
	return taskslog.EncodeControl(record)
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
