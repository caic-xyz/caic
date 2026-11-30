// Tests model inventories and their shared cache behavior.

package agent

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	harnesscachev1 "github.com/caic-xyz/caic/backend/internal/agent/data/harnesscache/v1"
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
	t.Run("Rewrite", func(t *testing.T) {
		t.Parallel()
		at := time.Now().UTC().Truncate(time.Second)
		inventory := harnesscachev1.ModelInventory{Models: []harnesscachev1.Model{{ID: "m", EffortOptions: []string{"low", "high"}, ContextWindow: 1000}}}
		released := harnesscachev1.File{
			"codex":  {Inventory: inventory, Updated: at, EnvHash: "h"},
			"claude": {Inventory: inventory, Updated: at},
			"pi":     {Inventory: inventory, Updated: at},
		}
		// v1 encoding of these values.
		data, err := json.MarshalIndent(released, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), "harnesses.json")
		if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
		c := OpenHarnessCache(path)
		got, _ := c.ModelInventory(harness.Codex, "h")
		c.SetModelInventory(harness.Codex, got, "h")
		released["codex"].Updated = c.data[harness.Codex].Updated
		want, err := json.MarshalIndent(released, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(path) //nolint:gosec // Test-owned path inside t.TempDir.
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(raw, append(want, '\n')) {
			t.Fatalf("rewrite = %s\nwant %s", raw, want)
		}
	})
}

// harnessCacheV0160 holds harnesses.json bytes as v0.16.0 wrote them.
const harnessCacheV0160 = `{
  "claude": null,
  "codex": {
    "inventory": {
      "models": [
        {
          "id": "gpt-5",
          "effortOptions": [
            "low",
            "high"
          ],
          "contextWindow": 200000
        },
        {
          "id": "nil-effort",
          "effortOptions": null
        },
        {
          "id": "empty-effort",
          "effortOptions": []
        }
      ]
    },
    "updated": "2020-01-01T00:00:00.123456789Z",
    "env_hash": "key-hash"
  }
}
`

func TestHarnessCacheHistorical(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "harnesses.json")
	if err := os.WriteFile(path, []byte(harnessCacheV0160), 0o600); err != nil {
		t.Fatal(err)
	}
	c := OpenHarnessCache(path)
	inv, fresh := c.ModelInventory(harness.Codex, "key-hash")
	want := ModelInventory{Models: []Model{
		{ID: "gpt-5", EffortOptions: []string{"low", "high"}, ContextWindow: 200000},
		{ID: "nil-effort"},
		{ID: "empty-effort", EffortOptions: []string{}},
	}}
	if fresh || !reflect.DeepEqual(inv, want) {
		t.Fatalf("historical inventory: %#v, fresh=%t", inv, fresh)
	}
	if wrong, fresh := c.ModelInventory(harness.Codex, "wrong"); fresh || len(wrong.Models) != 0 {
		t.Fatal("API key mismatch hit cache")
	}
	c.SetModelInventory(harness.Codex, inv, "key-hash")
	reopened := OpenHarnessCache(path)
	got, fresh := reopened.ModelInventory(harness.Codex, "key-hash")
	if !fresh || !reflect.DeepEqual(got, inv) {
		t.Fatalf("reload: %#v, fresh=%t", got, fresh)
	}
	raw, err := os.ReadFile(path) //nolint:gosec // Test-owned path inside t.TempDir.
	if err != nil {
		t.Fatal(err)
	}
	var disk map[string]*struct {
		Inventory struct {
			Models []map[string]json.RawMessage `json:"models"`
		} `json:"inventory"`
	}
	if err := json.Unmarshal(raw, &disk); err != nil {
		t.Fatal(err)
	}
	if e, ok := disk["claude"]; !ok || e != nil {
		t.Fatalf("claude entry = %#v, want null", e)
	}
	models := disk["codex"].Inventory.Models
	if len(models) != 3 {
		t.Fatalf("models = %s", raw)
	}
	for i, want := range []struct {
		id, contextWindow, effortOptions string
	}{
		{`"gpt-5"`, `200000`, `["low","high"]`},
		{`"nil-effort"`, ``, ``},
		{`"empty-effort"`, ``, `[]`},
	} {
		m := models[i]
		if got := string(compactJSON(t, m["id"])); got != want.id {
			t.Errorf("model %d id = %s, want %s", i, got, want.id)
		}
		if got := string(compactJSON(t, m["contextWindow"])); got != want.contextWindow {
			t.Errorf("model %s contextWindow = %q, want %q", want.id, got, want.contextWindow)
		}
		if got := string(compactJSON(t, m["effortOptions"])); got != want.effortOptions {
			t.Errorf("model %s effortOptions = %q, want %q", want.id, got, want.effortOptions)
		}
	}
}

// compactJSON returns v without insignificant whitespace, or nil when v is
// absent.
func compactJSON(t *testing.T, v json.RawMessage) []byte {
	if v == nil {
		return nil
	}
	var b bytes.Buffer
	if err := json.Compact(&b, v); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestHarnessCacheRecovery(t *testing.T) {
	t.Parallel()
	for name, fixture := range map[string]string{
		"partial decode": `{"codex":{"inventory":{"models":[{"id":"old","effortOptions":[]}]},"updated":"2099-01-01T00:00:00Z"},"claude":{"inventory":{"models":42}}}`,
		"null":           `null`,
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
