// Tests model inventories and their shared cache behavior.

package agent

import (
	"encoding/json/v2"
	"os"
	"path/filepath"
	"slices"
	"testing"

	harnesscachev2 "github.com/caic-xyz/caic/backend/internal/agent/data/harnesscache/v2"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
)

func TestCachedModelInventory(t *testing.T) {
	t.Parallel()

	t.Run("empty cache directory", func(t *testing.T) {
		t.Parallel()

		if got := CachedModelInventory("", harness.Codex, nil); len(got.Models) != 0 {
			t.Fatalf("CachedModelInventory() = %#v, want empty inventory", got)
		}
	})
	t.Run("loads harness inventory", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		envVars := []string{"OPENAI_API_KEY=secret"}
		cache := OpenHarnessCache(filepath.Join(dir, "harnesses.json"))
		inventory := ModelInventory{Models: []Model{{ID: "gpt-5", EffortOptions: []string{"low", "high"}}}}
		cache.SetModelInventory(harness.Codex, inventory, APIKeyHash(envVars))

		got := CachedModelInventory(dir, harness.Codex, envVars)
		if !slices.Equal(got.Models[0].EffortOptions, []string{"low", "high"}) {
			t.Fatalf("CachedModelInventory() = %#v, want cached inventory", got)
		}
	})
}

func TestHarnessCache(t *testing.T) {
	t.Parallel()

	t.Run("RoundTrip", func(t *testing.T) {
		t.Parallel()
		cache := OpenHarnessCache(filepath.Join(t.TempDir(), "harnesses.json"))
		inventory := ModelInventory{Models: []Model{{ID: "gpt-5", EffortOptions: []string{"low", "high"}}}}
		cache.SetModelInventory(harness.Codex, inventory, "key-hash")

		got, fresh := cache.ModelInventory(harness.Codex, "key-hash")
		if !fresh || !slices.Equal(got.Models[0].EffortOptions, []string{"low", "high"}) {
			t.Fatalf("ModelInventory() = %#v fresh=%t, want cached inventory", got, fresh)
		}
	})
	t.Run("Format", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "harnesses.json")
		OpenHarnessCache(path).SetModelInventory(harness.Codex, ModelInventory{Models: []Model{{ID: "m"}}}, "h")
		raw, err := os.ReadFile(path) //nolint:gosec // Test-owned path inside t.TempDir.
		if err != nil {
			t.Fatal(err)
		}
		var disk harnesscachev2.File
		if err := json.Unmarshal(raw, &disk); err != nil {
			t.Fatal(err)
		}
		if e, ok := disk.Harnesses["codex"]; disk.Version != harnesscachev2.Version || !ok || e.EnvHash != "h" || e.Updated.IsZero() {
			t.Fatalf("written cache = %s", raw)
		}
	})
}

func TestHarnessCacheRecovery(t *testing.T) {
	t.Parallel()
	for name, fixture := range map[string]string{
		"partial decode": `{"version":2,"harnesses":{"codex":{"inventory":{"models":[{"id":"old","effortOptions":[]}]},"updated":4070908800},"claude":{"inventory":{"models":42}}}}`,
		"no version":     `{"harnesses":{"codex":{"inventory":{"models":[{"id":"old"}]},"updated":4070908800}}}`,
		"null":           `null`,
		// v0.16.0 wrote version 1 with no version field.
		"version 1":     `{"codex":{"inventory":{"models":[{"id":"old"}]},"updated":"2099-01-01T00:00:00.123456789Z"}}`,
		"other version": `{"version":3,"harnesses":{"codex":{"inventory":{"models":[{"id":"old"}]},"updated":4070908800}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "harnesses.json")
			if err := os.WriteFile(path, []byte(fixture), 0o600); err != nil {
				t.Fatal(err)
			}
			c := OpenHarnessCache(path)
			if inv, fresh := c.ModelInventory(harness.Codex, ""); fresh || len(inv.Models) != 0 {
				t.Fatal("retained partial inventory")
			}
			c.SetModelInventory(harness.Codex, ModelInventory{Models: []Model{{ID: "new"}}}, "")
			got, fresh := OpenHarnessCache(path).ModelInventory(harness.Codex, "")
			if !fresh || len(got.Models) != 1 || got.Models[0].ID != "new" {
				t.Fatalf("recovery: %#v, fresh=%t", got, fresh)
			}
		})
	}
	t.Run("read error", func(t *testing.T) {
		t.Parallel()
		c := OpenHarnessCache(t.TempDir())
		if inv, fresh := c.ModelInventory(harness.Codex, ""); fresh || len(inv.Models) != 0 {
			t.Fatal("read failure produced inventory")
		}
	})
}
