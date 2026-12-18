// Storage schema specification for the fake runtime's instances.json.

package v1

import (
	"reflect"

	"github.com/maruel/apisdkgen/apispec"
)

// Storage is the schema specification of the fake runtime's instances.json.
//
// Immutable.
var Storage = apispec.Storage{
	Format: apispec.JSON,
	Types: []reflect.Type{
		reflect.TypeFor[Instances](),
	},
}
