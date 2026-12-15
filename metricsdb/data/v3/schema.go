// Storage schema specification for the daily metrics files.

package v3

import (
	"reflect"

	"github.com/maruel/apisdkgen/apispec"
)

// Storage is the schema specification of the daily metrics files: a
// [FileHeader] line followed by one Record per JSON Lines row.
//
// Immutable.
var Storage = apispec.Storage{
	Format: apispec.JSON,
	Types: []reflect.Type{
		reflect.TypeFor[FileHeader](),
		reflect.TypeFor[Record](),
	},
}
