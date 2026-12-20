// Storage schema specification for harnesses.json.

package v2

import (
	"reflect"

	"github.com/maruel/apisdkgen/apispec"
)

// Storage is the schema specification of harnesses.json.
//
// Immutable.
var Storage = apispec.Storage{
	Format: apispec.JSON,
	Cache:  true,
	Types: []reflect.Type{
		reflect.TypeFor[File](),
	},
}
