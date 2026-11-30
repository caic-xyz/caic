// Converts persisted mount configuration into runtime values.

package history

import (
	"github.com/caic-xyz/caic/backend/internal/runtime"
	v4 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"
)

func runtimeCacheMountsFromMeta(in []v4.MetaCacheMount) []runtime.CacheMount {
	if len(in) == 0 {
		return nil
	}
	out := make([]runtime.CacheMount, len(in))
	for i, m := range in {
		out[i] = runtime.CacheMount{Name: m.Name, Description: m.Description, HostPath: m.HostPath, ContainerPath: m.ContainerPath, ReadOnly: m.ReadOnly, Shallow: m.Shallow}
	}
	return out
}

func runtimeMountsFromMeta(in []v4.MetaMount) []runtime.Mount {
	if len(in) == 0 {
		return nil
	}
	out := make([]runtime.Mount, len(in))
	for i, m := range in {
		out[i] = runtime.Mount{HostPath: m.HostPath, ContainerPath: m.ContainerPath, ReadOnly: m.ReadOnly}
	}
	return out
}
