// Tests historical preferences schemas, omission defaults, and exact write contracts.

package preferences

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	v1 "github.com/caic-xyz/caic/backend/internal/preferences/data/v1"
)

func TestPreferencesPersistence(t *testing.T) {
	t.Parallel()
	t.Run("settings_defaults", func(t *testing.T) {
		t.Parallel()
		t.Run("valid", func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				name, settings string
			}{
				{"missing", ""},
				{"null", `,"settings":null`},
				{"empty", `,"settings":{}`},
				{"null_delay", `,"settings":{"purgeDelay":null}`},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					p := filepath.Join(t.TempDir(), "preferences.json")
					if err := os.WriteFile(p, []byte(`{"users":{"fixture":{"version":1`+tc.settings+`}}}`), 0o600); err != nil {
						t.Fatal(err)
					}
					s, err := Open(p)
					if err != nil {
						t.Fatal(err)
					}
					if got := s.Get("fixture").Settings.PurgeDelay; got != 15*time.Second {
						t.Fatalf("purge delay = %s", got)
					}
				})
			}
		})
		t.Run("error", func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				name, settings string
			}{
				{"zero_delay", `,"settings":{"purgeDelay":0}`},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					p := filepath.Join(t.TempDir(), "preferences.json")
					if err := os.WriteFile(p, []byte(`{"users":{"fixture":{"version":1`+tc.settings+`}}}`), 0o600); err != nil {
						t.Fatal(err)
					}
					if _, err := Open(p); err == nil {
						t.Fatal("expected invalid purge delay")
					}
				})
			}
		})
	})
	t.Run("released_rewrite", func(t *testing.T) {
		t.Parallel()
		delay := v1.Duration(91 * time.Second)
		cpus := 0
		released := v1.UsersFile{Users: map[string]v1.Preferences{
			"b": {Version: 1, Repositories: []v1.RepoPrefs{{Path: "github/a", BaseBranch: "main", Harness: "claude", Model: "m", LastUsed: 123}}, Harness: "claude", Models: map[string]string{"codex": "x", "claude": "m"}, Efforts: v1.EffortPreferences{"claude": {"m": "high", "": "low"}}, Settings: v1.Settings{AutoFixOnCIFailure: true, BaseImage: "img", Harnesses: v1.HarnessSettings{Pi: v1.PiSettings{ReserveTokens: &cpus}, Claude: v1.ClaudeSettings{AutoCompactTokenLimit: 100}}, RuntimeSettings: map[string]v1.RuntimeSettings{"podman": {}, "docker": {ContainerPlatform: "linux/arm64", MaxCPUs: 4}}, PurgeDelay: &delay, WellKnownCaches: map[string]bool{"npm": false, "go": true}, CacheMappings: []v1.CacheMapping{{HostPath: "~/c", Enabled: true}}, CustomMounts: []v1.MountMapping{{HostPath: "~/s", ContainerPath: "/s", ReadOnly: true}}, RuntimeName: "docker"}},
			"a": {Version: 1, Settings: v1.Settings{PurgeDelay: &delay}},
		}}
		// v1 encoding of these values.
		data, err := json.MarshalIndent(released, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		data = append(data, '\n')
		p := filepath.Join(t.TempDir(), "preferences.json")
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
		s, err := Open(p)
		if err != nil {
			t.Fatal(err)
		}
		if got := s.Get("b").Settings; got.PurgeDelay != 91*time.Second || got.RuntimeSettings["docker"].MaxCPUs != 4 {
			t.Fatalf("settings = %+v", got)
		}
		if err := s.Update("a", func(*Preferences) {}); err != nil {
			t.Fatal(err)
		}
		rewritten, err := os.ReadFile(p) //nolint:gosec // Test-owned file in t.TempDir.
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(rewritten, data) {
			t.Fatalf("rewrite changed preferences.json:\n%s\nwant:\n%s", rewritten, data)
		}
	})
	t.Run("historical_round_trip", func(t *testing.T) {
		t.Parallel()
		const fixture = `{"users":{"fixture":{"version":1,"repositories":[{"path":"github/project","baseBranch":"develop","harness":"codex","model":"fixture-model","lastUsed":123}],"harness":"codex","models":{"codex":"fixture-model"},"efforts":{"codex":{"fixture-model":"high","":"low"}},"settings":{"autoFixOnCIFailure":true,"autoFixOnPROpen":false,"baseImage":"fixture-image","runtimeSettings":{"docker":{"containerPlatform":"linux/arm64","maxCPUs":4},"podman":{}},"purgeDelay":15000000000,"wellKnownCaches":{"go":true,"npm":false},"cacheMappings":[{"hostPath":"~/cache","containerPath":"","enabled":true}],"customMounts":[{"hostPath":"~/src","containerPath":"/src","enabled":false,"readOnly":true}],"runtimeName":"docker"}}}}`
		p := filepath.Join(t.TempDir(), "preferences.json")
		if err := os.WriteFile(p, []byte(fixture), 0o600); err != nil {
			t.Fatal(err)
		}
		s, err := Open(p)
		if err != nil {
			t.Fatal(err)
		}
		before := s.Get("fixture")
		if before.Settings.RuntimeSettings["docker"].ContainerPlatform != "linux/arm64" || before.Efforts["codex"][""] != "low" {
			t.Fatalf("historical nested preferences changed: %#v", before)
		}
		if err := s.Update("fixture", func(*Preferences) {}); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(p) //nolint:gosec // Test-owned file in t.TempDir.
		if err != nil {
			t.Fatal(err)
		}
		var got, want any
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(fixture), &want); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("preferences shape = %#v, want %#v", got, want)
		}
		again, err := Open(p)
		if err != nil {
			t.Fatal(err)
		}
		if after := again.Get("fixture"); !reflect.DeepEqual(after, before) {
			t.Fatal("preferences changed on reload")
		}
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("permissions = %v", info.Mode().Perm())
		}
	})
	t.Run("empty_collections", func(t *testing.T) {
		t.Parallel()
		f, err := decodeUsersFile([]byte(`{"users":{"fixture":{"version":1,"repositories":[],"models":{},"efforts":{"codex":null},"settings":{"cacheMappings":[],"customMounts":[],"runtimeSettings":{},"wellKnownCaches":{}}}}}`))
		if err != nil {
			t.Fatal(err)
		}
		p := f.Users["fixture"]
		if p.Repositories == nil || p.Models == nil || p.Settings.CacheMappings == nil || p.Settings.CustomMounts == nil || p.Settings.RuntimeSettings == nil || p.Settings.WellKnownCaches == nil || p.Efforts["codex"] != nil {
			t.Fatal("empty and null collection distinctions changed")
		}
	})
	t.Run("harness_sections", func(t *testing.T) {
		t.Parallel()
		p := preferencesToData(&Preferences{Settings: Settings{Harnesses: HarnessSettings{
			Codex: CodexSettings{AutoCompactTokenLimit: 90000},
			Pi:    PiSettings{ReserveTokens: new(0)},
		}}})
		raw, err := json.Marshal(p.Settings.Harnesses)
		if err != nil {
			t.Fatal(err)
		}
		if string(raw) != `{"codex":{"autoCompactTokenLimit":90000},"pi":{"reserveTokens":0,"keepRecentTokens":null}}` {
			t.Fatalf("encoded harnesses = %s", raw)
		}
	})
}
