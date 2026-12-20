// Storage schema specification for a task-header cache file.

package v17

import (
	"reflect"

	"github.com/maruel/apisdkgen/apispec"
)

// Storage is the schema specification of a task-header cache file.
//
// Immutable.
var Storage = apispec.Storage{
	Format: apispec.JSON,
	Cache:  true,
	Types: []reflect.Type{
		reflect.TypeFor[Entry](),
	},
}
