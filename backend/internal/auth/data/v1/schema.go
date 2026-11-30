// Storage schema specification for users.json and the host sessions file.

package v1

import (
	"reflect"

	"github.com/maruel/apisdkgen/apispec"
)

// Storage is the schema specification of users.json and the host sessions file.
//
// Immutable.
var Storage = apispec.Storage{
	Format: apispec.JSON,
	Types: []reflect.Type{
		reflect.TypeFor[UsersFile](),
		reflect.TypeFor[SessionsFile](),
	},
}
