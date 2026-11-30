// Storage schema specification for a task-header cache file.

package v15

import (
	"reflect"

	"github.com/maruel/apisdkgen/apispec"
)

// Storage is the schema specification of a task-header cache file.
//
// Immutable.
var Storage = apispec.Storage{
	Format: apispec.JSON,
	Types: []reflect.Type{
		reflect.TypeFor[Entry](),
	},
}
