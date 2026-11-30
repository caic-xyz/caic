// Storage schema specification for the agy stream-json prompt records that task logs hold.

package v1

import (
	"reflect"

	"github.com/maruel/apisdkgen/apispec"
)

// Storage is the schema specification of the agy stream-json prompt records
// that task logs hold.
//
// Immutable.
var Storage = apispec.Storage{
	Format: apispec.JSON,
	Types: []reflect.Type{
		reflect.TypeFor[InputMessage](),
	},
}
