// Storage schema specification for preferences.json.

package v2

import (
	"reflect"

	"github.com/maruel/apisdkgen/apispec"
)

// Storage is the schema specification of preferences.json.
//
// Immutable.
var Storage = apispec.Storage{
	Format: apispec.JSON,
	Types: []reflect.Type{
		reflect.TypeFor[UsersFile](),
	},
}
