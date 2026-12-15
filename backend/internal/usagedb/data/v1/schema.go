// Storage schema specification for the daily usage files.

package v1

import (
	"reflect"

	"github.com/maruel/apisdkgen/apispec"
)

// Storage is the schema specification of the daily usage files; each JSON
// Lines row is a [UsageRow] or a [QuotaRow].
//
// Immutable.
var Storage = apispec.Storage{
	Format: apispec.JSON,
	Types: []reflect.Type{
		reflect.TypeFor[UsageRow](),
		reflect.TypeFor[QuotaRow](),
	},
}
