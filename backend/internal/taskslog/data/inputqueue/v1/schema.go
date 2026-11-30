// Storage schema specification for input-queue.json.

package v1

import (
	"reflect"

	"github.com/maruel/apisdkgen/apispec"
)

// Storage is the schema specification of input-queue.json; the file is a JSON
// array of Entry values.
//
// Immutable.
var Storage = apispec.Storage{
	Format: apispec.JSON,
	Types: []reflect.Type{
		reflect.TypeFor[Entry](),
	},
}
