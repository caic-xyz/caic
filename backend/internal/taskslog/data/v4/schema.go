// Storage schema specification for the task-log control records.

package v4

import (
	"reflect"

	"github.com/maruel/apisdkgen/apispec"
)

// Storage is the schema specification of the task-log control records, one
// per JSON Lines row. Agent and input records are [NativeRecord] frames and are
// not a root: their msg is verbatim harness JSON that no schema describes, and
// a hand-written codec writes them. The taskslog prefix reader tests pin their
// byte format instead.
//
// Immutable.
var Storage = apispec.Storage{
	Format: apispec.JSON,
	Types: []reflect.Type{
		reflect.TypeFor[MetaMessage](),
		reflect.TypeFor[DiffStatMessage](),
		reflect.TypeFor[ExitMessage](),
		reflect.TypeFor[StrippedEnvMessage](),
		reflect.TypeFor[MetaSessionMessage](),
		reflect.TypeFor[ModelInfoMessage](),
		reflect.TypeFor[MetaPRMessage](),
		reflect.TypeFor[MetaTitleMessage](),
		reflect.TypeFor[MetaResultMessage](),
		reflect.TypeFor[TurnCommitSnapshotMessage](),
		reflect.TypeFor[UnmappedReposMessage](),
		reflect.TypeFor[PendingUserActionMessage](),
		reflect.TypeFor[LogMessage](),
		reflect.TypeFor[SyncActivityMessage](),
		reflect.TypeFor[SystemMessage](),
		reflect.TypeFor[TextMessage](),
		reflect.TypeFor[UserInputMessage](),
		reflect.TypeFor[MCPRequestMessage](),
		reflect.TypeFor[RelayGenerationMessage](),
		reflect.TypeFor[ElidedMessage](),
	},
}
