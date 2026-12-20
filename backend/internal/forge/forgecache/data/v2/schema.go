// Storage schema specification for the CI results and notification cache file.

package v2

import (
	"reflect"

	"github.com/maruel/apisdkgen/apispec"
)

// Storage is the schema specification of the CI results and notification cache file.
//
// Immutable.
var Storage = apispec.Storage{
	Format: apispec.JSON,
	Cache:  true,
	Types: []reflect.Type{
		reflect.TypeFor[File](),
	},
}
