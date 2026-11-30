// Task metadata conversion helpers.

package taskrun

import (
	"github.com/caic-xyz/caic/backend/internal/runtime"
	v4 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"
)

func metaCacheMountsFromRuntime(in []runtime.CacheMount) []v4.MetaCacheMount {
	if len(in) == 0 {
		return nil
	}
	out := make([]v4.MetaCacheMount, len(in))
	for i, m := range in {
		out[i] = v4.MetaCacheMount{
			Name:          m.Name,
			Description:   m.Description,
			HostPath:      m.HostPath,
			ContainerPath: m.ContainerPath,
			ReadOnly:      m.ReadOnly,
			Shallow:       m.Shallow,
		}
	}
	return out
}

func metaMountsFromRuntime(in []runtime.Mount) []v4.MetaMount {
	if len(in) == 0 {
		return nil
	}
	out := make([]v4.MetaMount, len(in))
	for i, m := range in {
		out[i] = v4.MetaMount{
			HostPath:      m.HostPath,
			ContainerPath: m.ContainerPath,
			ReadOnly:      m.ReadOnly,
		}
	}
	return out
}
