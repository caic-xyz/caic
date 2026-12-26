// Tests historical preferences schemas, omission defaults, and exact write contracts.

package preferences

import (
	"bytes"
	"encoding/json/v2"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caic-xyz/caic/backend/internal/logtest"
)

func TestPreferencesPersistence(t *testing.T) {
	t.Parallel()
	t.Run("git_tag_globs", func(t *testing.T) {
		t.Parallel()
		const fixture = `{"users":{"legacy":{"version":2,"settings":{"mirrorGitTags":false}},"custom":{"version":2,"settings":{"gitTagGlobs":["v*","release/*"]}}}}`
		p := filepath.Join(t.TempDir(), "preferences.json")
		if err := os.WriteFile(p, []byte(fixture), 0o600); err != nil {
			t.Fatal(err)
		}
		s, err := Open(t.Context(), logtest.New(t), p)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Update("custom", func(*Preferences) {}); err != nil {
			t.Fatal(err)
		}
		again, err := Open(t.Context(), logtest.New(t), p)
		if err != nil {
			t.Fatal(err)
		}
		if got := again.Get("legacy").Settings.GitTagGlobs; got == nil || len(got) != 0 {
			t.Fatalf("legacy opt-out = %#v, want an empty list", got)
		}
		if got := again.Get("custom").Settings.GitTagGlobs; !slices.Equal(got, []string{"v*", "release/*"}) {
			t.Fatalf("custom globs after reload = %q", got)
		}
		raw, err := os.ReadFile(p) //nolint:gosec // Test-owned file in t.TempDir.
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), `"mirrorGitTags"`) {
			t.Fatal("legacy boolean was written instead of the glob list")
		}
	})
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
					if err := os.WriteFile(p, []byte(`{"users":{"fixture":{"version":2`+tc.settings+`}}}`), 0o600); err != nil {
						t.Fatal(err)
					}
					s, err := Open(t.Context(), logtest.New(t), p)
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
					if err := os.WriteFile(p, []byte(`{"users":{"fixture":{"version":2`+tc.settings+`}}}`), 0o600); err != nil {
						t.Fatal(err)
					}
					if _, err := Open(t.Context(), logtest.New(t), p); err == nil {
						t.Fatal("expected invalid purge delay")
					}
				})
			}
		})
	})
	// Version 1 as v0.16.0 wrote it: purgeDelay in nanoseconds.
	const released = `{
  "users": {
    "a": {
      "version": 1,
      "settings": {
        "autoFixOnCIFailure": false,
        "autoFixOnPROpen": false,
        "purgeDelay": 91000000000
      }
    },
    "b": {
      "version": 1,
      "repositories": [
        {
          "path": "github/a",
          "baseBranch": "main",
          "harness": "claude",
          "model": "m",
          "lastUsed": 123
        }
      ],
      "harness": "claude",
      "models": {
        "claude": "m",
        "codex": "x"
      },
      "efforts": {
        "claude": {
          "": "low",
          "m": "high"
        }
      },
      "settings": {
        "autoFixOnCIFailure": true,
        "autoFixOnPROpen": false,
        "baseImage": "img",
        "harnesses": {
          "claude": {
            "autoCompactTokenLimit": 100
          },
          "pi": {
            "reserveTokens": 0,
            "keepRecentTokens": null
          }
        },
        "runtimeSettings": {
          "docker": {
            "containerPlatform": "linux/arm64",
            "maxCPUs": 4
          },
          "podman": {}
        },
        "purgeDelay": 91000000000,
        "wellKnownCaches": {
          "go": true,
          "npm": false
        },
        "cacheMappings": [
          {
            "hostPath": "~/c",
            "containerPath": "",
            "enabled": true
          }
        ],
        "customMounts": [
          {
            "hostPath": "~/s",
            "containerPath": "/s",
            "enabled": false,
            "readOnly": true
          }
        ],
        "runtimeName": "docker"
      }
    }
  }
}
`
	t.Run("released_migration", func(t *testing.T) {
		t.Parallel()
		p := filepath.Join(t.TempDir(), "preferences.json")
		if err := os.WriteFile(p, []byte(released), 0o600); err != nil {
			t.Fatal(err)
		}
		s, err := Open(t.Context(), logtest.New(t), p)
		if err != nil {
			t.Fatal(err)
		}
		b := s.Get("b")
		if b.Version != currentVersion || b.Settings.PurgeDelay != 91*time.Second || b.Settings.RuntimeSettings["docker"].MaxCPUs != 4 || *b.Settings.Harnesses.Pi.ReserveTokens != 0 {
			t.Fatalf("migrated preferences = %+v", b)
		}
		rewritten, err := os.ReadFile(p) //nolint:gosec // Test-owned file in t.TempDir.
		if err != nil {
			t.Fatal(err)
		}
		var got, want any
		if err := json.Unmarshal(rewritten, &got); err != nil {
			t.Fatal(err)
		}
		v2 := strings.ReplaceAll(strings.ReplaceAll(released, `"version": 1`, `"version": 2`), "91000000000", "91.000")
		if err := json.Unmarshal([]byte(v2), &want); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("migrated preferences.json:\n%s\nwant:\n%s", rewritten, v2)
		}
		again, err := Open(t.Context(), logtest.New(t), p)
		if err != nil {
			t.Fatal(err)
		}
		if after := again.Get("b"); !reflect.DeepEqual(after, b) {
			t.Fatalf("preferences changed on reload: %+v", after)
		}
	})
	t.Run("released_rewrite_failure", func(t *testing.T) {
		t.Parallel()
		p := filepath.Join(t.TempDir(), "preferences.json")
		if err := os.WriteFile(p, []byte(released), 0o600); err != nil {
			t.Fatal(err)
		}
		// A directory at the temporary path fails the atomic save.
		if err := os.Mkdir(p+".tmp", 0o700); err != nil {
			t.Fatal(err)
		}
		var logs bytes.Buffer
		s, err := Open(t.Context(), slog.New(slog.NewTextHandler(&logs, nil)), p)
		if err != nil {
			t.Fatal(err)
		}
		if b := s.Get("b"); b.Version != currentVersion || b.Settings.PurgeDelay != 91*time.Second {
			t.Fatalf("migrated preferences = %+v", b)
		}
		kept, err := os.ReadFile(p) //nolint:gosec // Test-owned file in t.TempDir.
		if err != nil {
			t.Fatal(err)
		}
		if string(kept) != released {
			t.Fatalf("failed rewrite changed preferences.json:\n%s", kept)
		}
		if !strings.Contains(logs.String(), `level=WARN msg="cannot rewrite preferences file in the current version; keeping the old one"`) {
			t.Fatalf("failed rewrite was not reported: %s", logs.String())
		}
	})
	t.Run("historical_round_trip", func(t *testing.T) {
		t.Parallel()
		const fixture = `{"users":{"fixture":{"version":2,"repositories":[{"path":"github/project","baseBranch":"develop","harness":"codex","model":"fixture-model","lastUsed":123}],"harness":"codex","models":{"codex":"fixture-model"},"efforts":{"codex":{"fixture-model":"high","":"low"}},"settings":{"autoFixOnCIFailure":true,"autoFixOnPROpen":false,"baseImage":"fixture-image","runtimeSettings":{"docker":{"containerPlatform":"linux/arm64","maxCPUs":4},"podman":{}},"purgeDelay":15,"wellKnownCaches":{"go":true,"npm":false},"cacheMappings":[{"hostPath":"~/cache","containerPath":"","enabled":true}],"customMounts":[{"hostPath":"~/src","containerPath":"/src","enabled":false,"readOnly":true}],"runtimeName":"docker"}}}}`
		p := filepath.Join(t.TempDir(), "preferences.json")
		if err := os.WriteFile(p, []byte(fixture), 0o600); err != nil {
			t.Fatal(err)
		}
		s, err := Open(t.Context(), logtest.New(t), p)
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
		again, err := Open(t.Context(), logtest.New(t), p)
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
		f, old, err := decodeUsersFile([]byte(`{"users":{"fixture":{"version":2,"repositories":[],"models":{},"efforts":{"codex":null},"settings":{"cacheMappings":[],"customMounts":[],"runtimeSettings":{},"wellKnownCaches":{}}}}}`))
		if err != nil {
			t.Fatal(err)
		}
		if old {
			t.Fatal("version 2 reported as older")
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
