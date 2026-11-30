// Storage schema specification for the caic _meta of ACP prompt image blocks.

package v1

import (
	"reflect"

	"github.com/maruel/apisdkgen/apispec"
)

// Storage is the schema specification of the caic _meta of ACP prompt image
// blocks recorded in task logs.
//
// Immutable.
var Storage = apispec.Storage{
	Format: apispec.JSON,
	Types: []reflect.Type{
		reflect.TypeFor[PromptImageMeta](),
	},
}
