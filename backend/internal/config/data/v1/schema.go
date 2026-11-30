// Storage schema specification for config.toml.

package v1

import (
	"reflect"

	"github.com/maruel/apisdkgen/apispec"
)

// Storage is the schema specification of config.toml.
//
// Immutable.
var Storage = apispec.Storage{
	Format: apispec.TOML,
	Types: []reflect.Type{
		reflect.TypeFor[Config](),
	},
}
