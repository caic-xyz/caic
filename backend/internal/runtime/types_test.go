// Tests instance ordering helpers.

package runtime

import (
	"slices"
	"testing"
)

func TestSortRunningFirst(t *testing.T) {
	t.Parallel()
	instances := []Instance{
		{ID: "a", State: InstanceExited},
		{ID: "b", State: InstanceRunning},
		{ID: "c", State: InstanceExited},
		{ID: "d", State: "created"},
	}
	SortRunningFirst(instances)
	got := make([]ID, 0, len(instances))
	for i := range instances {
		got = append(got, instances[i].ID)
	}
	if want := []ID{"b", "d", "a", "c"}; !slices.Equal(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
}
