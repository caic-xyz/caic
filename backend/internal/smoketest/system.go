// Fixed machine readings for the fake server, whose header and captures must not show the load of the real host.

package smoketest

import (
	"context"
	"strconv"
	"time"

	"github.com/maruel/apisdkgen/apidto"

	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
)

// SampleSystem implements
// [github.com/caic-xyz/caic/backend/internal/server.SystemSampler] for a
// machine with 8 CPUs under a light, constant load.
func SampleSystem(context.Context) (v2.SystemSample, error) {
	const gib = 1 << 30
	s := v2.SystemSample{
		Time:      apidto.FromTime(time.Now().UTC()),
		MemUsed:   12 * gib,
		MemTotal:  32 * gib,
		MemPerc:   37.5,
		NetRx:     3 * gib,
		NetTx:     gib,
		DiskUsed:  210 * gib,
		DiskTotal: 512 * gib,
	}
	for i, percent := range []float64{62, 48, 35, 21, 14, 9, 6, 5} {
		s.CPUs = append(s.CPUs, v2.CPUUsage{ID: "cpu" + strconv.Itoa(i), UsagePerc: percent})
	}
	return s, nil
}
