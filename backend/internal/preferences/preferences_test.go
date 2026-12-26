// Tests for user preferences validation and persistence.

package preferences

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/caic-xyz/caic/backend/internal/logtest"
)

func TestPreferences(t *testing.T) {
	t.Parallel()

	t.Run("Validate", func(t *testing.T) {
		t.Parallel()
		t.Run("valid_empty", func(t *testing.T) {
			t.Parallel()
			p := newPreferences()
			if err := p.Validate(); err != nil {
				t.Fatal(err)
			}
		})
		t.Run("valid_full", func(t *testing.T) {
			t.Parallel()
			p := &Preferences{
				Version: currentVersion,
				Repositories: []RepoPrefs{
					{Path: "github/foo", BaseBranch: "develop"},
					{Path: "github/bar"},
				},
				Harness: "claude",
				Models:  map[string]string{"claude": "opus", "codex": "o3"},
				Efforts: EffortPreferences{"claude": {"opus": "max"}, "codex": {"o3": "high"}},
				Settings: Settings{
					BaseImage:       "custom:latest",
					Harnesses:       HarnessSettings{Claude: ClaudeSettings{AutoCompactTokenLimit: 120000}, Codex: CodexSettings{AutoCompactTokenLimit: 90000}, Pi: PiSettings{ReserveTokens: new(0), KeepRecentTokens: new(2000)}, OpenCode: OpenCodeSettings{BufferTokens: new(3000)}},
					RuntimeSettings: map[string]RuntimeSettings{"docker": {ContainerPlatform: "linux/amd64", MaxCPUs: 4}, "podman": {ContainerPlatform: "linux/arm64", MaxCPUs: 2}},
					PurgeDelay:      91 * time.Second,
					CacheMappings: []CacheMapping{
						{HostPath: "/host/cache", ContainerPath: "/container/cache", Enabled: false},
					},
					CustomMounts: []MountMapping{
						{HostPath: "/host/data", ContainerPath: "/container/data", Enabled: false, ReadOnly: true},
					},
				},
			}
			if err := p.Validate(); err != nil {
				t.Fatal(err)
			}
		})
		for _, delay := range []time.Duration{minPurgeDelay, maxPurgeDelay} {
			t.Run("valid_purge_delay_"+delay.String(), func(t *testing.T) {
				t.Parallel()
				p := newPreferences()
				p.Settings.PurgeDelay = delay
				if err := p.Validate(); err != nil {
					t.Fatal(err)
				}
			})
		}
		for _, tc := range []struct {
			name  string
			delay time.Duration
		}{
			{name: "purge_delay_below_minimum", delay: minPurgeDelay - time.Second},
			{name: "purge_delay_above_maximum", delay: maxPurgeDelay + time.Second},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				p := &Preferences{Version: currentVersion, Settings: Settings{PurgeDelay: tc.delay}}
				if err := p.Validate(); err == nil {
					t.Fatal("expected error for invalid purge delay")
				}
			})
		}
		t.Run("invalid_container_platform", func(t *testing.T) {
			t.Parallel()
			p := &Preferences{Version: currentVersion, Settings: Settings{RuntimeSettings: map[string]RuntimeSettings{"docker": {ContainerPlatform: "linux/386"}}, PurgeDelay: minPurgeDelay}}
			if err := p.Validate(); err == nil {
				t.Fatal("expected error for invalid container platform")
			}
		})
		t.Run("wrong_version", func(t *testing.T) {
			t.Parallel()
			p := &Preferences{Version: 99}
			if err := p.Validate(); err == nil {
				t.Fatal("expected error for wrong version")
			}
		})
		t.Run("empty_repo_path", func(t *testing.T) {
			t.Parallel()
			p := &Preferences{Version: currentVersion, Repositories: []RepoPrefs{{Path: ""}}}
			if err := p.Validate(); err == nil {
				t.Fatal("expected error for empty repo path")
			}
		})
		t.Run("duplicate_repo_path", func(t *testing.T) {
			t.Parallel()
			p := &Preferences{
				Version: currentVersion,
				Repositories: []RepoPrefs{
					{Path: "github/foo"},
					{Path: "github/foo"},
				},
			}
			if err := p.Validate(); err == nil {
				t.Fatal("expected error for duplicate repo path")
			}
		})
		t.Run("valid_cache_mappings", func(t *testing.T) {
			t.Parallel()
			p := &Preferences{
				Version: currentVersion,
				Settings: Settings{
					PurgeDelay: minPurgeDelay,
					CacheMappings: []CacheMapping{
						{HostPath: "/host/a", ContainerPath: "/container/a", Enabled: true},
					},
				},
			}
			if err := p.Validate(); err != nil {
				t.Fatal(err)
			}
		})
		t.Run("valid_home_relative_default_container_path", func(t *testing.T) {
			t.Parallel()
			p := &Preferences{
				Version: currentVersion,
				Settings: Settings{
					PurgeDelay:    minPurgeDelay,
					CacheMappings: []CacheMapping{{HostPath: "~/.cache/tool", Enabled: true}},
					CustomMounts:  []MountMapping{{HostPath: "~/.claude", Enabled: true}},
				},
			}
			if err := p.Validate(); err != nil {
				t.Fatal(err)
			}
		})
		t.Run("cache_mapping_empty_host", func(t *testing.T) {
			t.Parallel()
			p := &Preferences{
				Version: currentVersion,
				Settings: Settings{
					CacheMappings: []CacheMapping{
						{HostPath: "", ContainerPath: "/container/a"},
					},
				},
			}
			if err := p.Validate(); err == nil {
				t.Fatal("expected error for empty hostPath")
			}
		})
		t.Run("cache_mapping_empty_container", func(t *testing.T) {
			t.Parallel()
			p := &Preferences{
				Version: currentVersion,
				Settings: Settings{
					CacheMappings: []CacheMapping{
						{HostPath: "/host/a", ContainerPath: ""},
					},
				},
			}
			if err := p.Validate(); err == nil {
				t.Fatal("expected error for empty containerPath")
			}
		})
		t.Run("valid_custom_mounts", func(t *testing.T) {
			t.Parallel()
			p := &Preferences{
				Version: currentVersion,
				Settings: Settings{
					PurgeDelay: minPurgeDelay,
					CustomMounts: []MountMapping{
						{HostPath: "/host/a", ContainerPath: "/container/a", Enabled: true},
					},
				},
			}
			if err := p.Validate(); err != nil {
				t.Fatal(err)
			}
		})
		t.Run("custom_mount_empty_host", func(t *testing.T) {
			t.Parallel()
			p := &Preferences{
				Version: currentVersion,
				Settings: Settings{
					CustomMounts: []MountMapping{
						{HostPath: "", ContainerPath: "/container/a"},
					},
				},
			}
			if err := p.Validate(); err == nil {
				t.Fatal("expected error for empty hostPath")
			}
		})
		t.Run("custom_mount_empty_container", func(t *testing.T) {
			t.Parallel()
			p := &Preferences{
				Version: currentVersion,
				Settings: Settings{
					CustomMounts: []MountMapping{
						{HostPath: "/host/a", ContainerPath: ""},
					},
				},
			}
			if err := p.Validate(); err == nil {
				t.Fatal("expected error for empty containerPath")
			}
		})
	})

	t.Run("TouchRepo", func(t *testing.T) {
		t.Parallel()
		t.Run("new_repo_with_overrides", func(t *testing.T) {
			t.Parallel()
			before := time.Now().Unix()
			p := &Preferences{Version: currentVersion}
			p.TouchRepo("github/foo", &RepoPrefs{Harness: "claude", Model: "opus"})
			if len(p.Repositories) != 1 {
				t.Fatalf("got %d repos", len(p.Repositories))
			}
			r := p.Repositories[0]
			if r.Path != "github/foo" || r.Harness != "claude" || r.Model != "opus" {
				t.Fatalf("got %+v", r)
			}
			if r.LastUsed < before {
				t.Errorf("lastUsed = %d, want >= %d", r.LastUsed, before)
			}
			// Global defaults updated.
			if p.Harness != "claude" {
				t.Errorf("global harness = %q, want %q", p.Harness, "claude")
			}
			if p.Models["claude"] != "opus" {
				t.Errorf("global models[claude] = %q, want %q", p.Models["claude"], "opus")
			}
		})
		t.Run("move_to_front_preserves_existing", func(t *testing.T) {
			t.Parallel()
			p := &Preferences{
				Version: currentVersion,
				Repositories: []RepoPrefs{
					{Path: "github/a"},
					{Path: "github/b", BaseBranch: "develop", Harness: "codex", Model: "o3"},
					{Path: "github/c"},
				},
			}
			// Touch with only harness override; model and baseBranch preserved.
			p.TouchRepo("github/b", &RepoPrefs{Harness: "claude"})
			want := []string{"github/b", "github/a", "github/c"}
			for i, r := range p.Repositories {
				if r.Path != want[i] {
					t.Errorf("repos[%d] = %q, want %q", i, r.Path, want[i])
				}
			}
			r := p.Repositories[0]
			if r.BaseBranch != "develop" {
				t.Errorf("baseBranch = %q, want %q", r.BaseBranch, "develop")
			}
			if r.Harness != "claude" {
				t.Errorf("harness = %q, want %q", r.Harness, "claude")
			}
			// Model preserved from before (override was empty).
			if r.Model != "o3" {
				t.Errorf("model = %q, want %q", r.Model, "o3")
			}
		})
		t.Run("already_first", func(t *testing.T) {
			t.Parallel()
			p := &Preferences{
				Version: currentVersion,
				Repositories: []RepoPrefs{
					{Path: "github/a", Harness: "claude"},
					{Path: "github/b"},
				},
			}
			p.TouchRepo("github/a", &RepoPrefs{Model: "sonnet"})
			if p.Repositories[0].Path != "github/a" || p.Repositories[1].Path != "github/b" {
				t.Fatalf("got %v", p.Repositories)
			}
			if p.Repositories[0].Model != "sonnet" {
				t.Errorf("model = %q, want %q", p.Repositories[0].Model, "sonnet")
			}
			// Harness preserved.
			if p.Repositories[0].Harness != "claude" {
				t.Errorf("harness = %q, want %q", p.Repositories[0].Harness, "claude")
			}
		})
		t.Run("clear_model_after_touch", func(t *testing.T) {
			t.Parallel()
			// Simulate the server clearing model when the user selects "default".
			// TouchRepo alone can't clear model (empty = don't override), so the
			// caller must clear it explicitly after TouchRepo.
			p := &Preferences{
				Version: currentVersion,
				Models:  map[string]string{"claude": "opus"},
				Repositories: []RepoPrefs{
					{Path: "github/a", Harness: "claude", Model: "opus"},
				},
			}
			p.TouchRepo("github/a", &RepoPrefs{Harness: "claude"})
			// Caller clears model explicitly.
			p.Repositories[0].Model = ""
			p.Models["claude"] = ""
			if p.Repositories[0].Model != "" {
				t.Errorf("repo model = %q, want empty", p.Repositories[0].Model)
			}
			if p.Models["claude"] != "" {
				t.Errorf("global models[claude] = %q, want empty", p.Models["claude"])
			}
		})
		t.Run("empty_overrides_preserve_all", func(t *testing.T) {
			t.Parallel()
			p := &Preferences{
				Version: currentVersion,
				Repositories: []RepoPrefs{
					{Path: "github/a", Harness: "codex", Model: "o3", BaseBranch: "dev"},
				},
			}
			p.TouchRepo("github/a", &RepoPrefs{})
			r := p.Repositories[0]
			if r.Harness != "codex" || r.Model != "o3" || r.BaseBranch != "dev" {
				t.Fatalf("fields clobbered: %+v", r)
			}
		})
	})

	t.Run("RecentRepos", func(t *testing.T) {
		t.Parallel()
		now := time.Date(2025, 1, 15, 12, 0, 0, 0, time.UTC)
		recent := now.Add(-3 * 24 * time.Hour).Unix() // 3 days ago — within window
		old := now.Add(-10 * 24 * time.Hour).Unix()   // 10 days ago — outside window

		t.Run("all_recent_under_min", func(t *testing.T) {
			t.Parallel()
			// Fewer than minRecentRepos repos, all old: all returned.
			p := &Preferences{
				Version: currentVersion,
				Repositories: []RepoPrefs{
					{Path: "a", LastUsed: old},
					{Path: "b", LastUsed: old},
				},
			}
			got := p.RecentRepos(now)
			if len(got) != 2 {
				t.Fatalf("got %d repos, want 2", len(got))
			}
		})

		t.Run("keeps_min_10_regardless_of_age", func(t *testing.T) {
			t.Parallel()
			repos := make([]RepoPrefs, 15)
			for i := range repos {
				repos[i] = RepoPrefs{Path: string(rune('a' + i)), LastUsed: old}
			}
			p := &Preferences{Version: currentVersion, Repositories: repos}
			got := p.RecentRepos(now)
			if len(got) != 10 {
				t.Fatalf("got %d repos, want 10", len(got))
			}
			// First 10 preserved in order.
			for i, r := range got {
				if r.Path != repos[i].Path {
					t.Errorf("repos[%d] = %q, want %q", i, r.Path, repos[i].Path)
				}
			}
		})

		t.Run("recent_beyond_min_included", func(t *testing.T) {
			t.Parallel()
			repos := make([]RepoPrefs, 12)
			for i := range repos {
				repos[i] = RepoPrefs{Path: string(rune('a' + i)), LastUsed: old}
			}
			// Make repo at index 11 (beyond min 10) recently used.
			repos[11].LastUsed = recent
			p := &Preferences{Version: currentVersion, Repositories: repos}
			got := p.RecentRepos(now)
			if len(got) != 11 {
				t.Fatalf("got %d repos, want 11", len(got))
			}
			if got[10].Path != repos[11].Path {
				t.Errorf("repos[10] = %q, want %q", got[10].Path, repos[11].Path)
			}
		})

		t.Run("no_timestamp_falls_back_to_min", func(t *testing.T) {
			t.Parallel()
			// Repos with no LastUsed (zero) beyond index 10 are excluded.
			repos := make([]RepoPrefs, 15)
			for i := range repos {
				repos[i] = RepoPrefs{Path: string(rune('a' + i))}
			}
			p := &Preferences{Version: currentVersion, Repositories: repos}
			got := p.RecentRepos(now)
			if len(got) != 10 {
				t.Fatalf("got %d repos, want 10", len(got))
			}
		})
	})
}

func TestSettings(t *testing.T) {
	t.Parallel()
	t.Run("Validate", func(t *testing.T) {
		t.Parallel()
		for _, delay := range []time.Duration{minPurgeDelay, 91 * time.Second, maxPurgeDelay} {
			t.Run("valid_"+delay.String(), func(t *testing.T) {
				t.Parallel()
				s := defaultSettings()
				s.PurgeDelay = delay
				if err := s.Validate(); err != nil {
					t.Fatal(err)
				}
			})
		}
		for _, tc := range []struct {
			name  string
			delay time.Duration
		}{
			{name: "below_minimum", delay: minPurgeDelay - time.Second},
			{name: "above_maximum", delay: maxPurgeDelay + time.Second},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				s := defaultSettings()
				s.PurgeDelay = tc.delay
				if err := s.Validate(); err == nil {
					t.Fatal("expected error for invalid purge delay")
				}
			})
		}
	})
}

func TestUsersFile(t *testing.T) {
	t.Parallel()
	t.Run("Validate", func(t *testing.T) {
		t.Parallel()
		t.Run("valid_empty_map", func(t *testing.T) {
			t.Parallel()
			f := &usersFile{Users: map[string]Preferences{}}
			if err := f.Validate(); err != nil {
				t.Fatal(err)
			}
		})
		t.Run("valid_nil_map", func(t *testing.T) {
			t.Parallel()
			f := &usersFile{}
			if err := f.Validate(); err != nil {
				t.Fatal(err)
			}
		})
		t.Run("valid_users", func(t *testing.T) {
			t.Parallel()
			f := &usersFile{Users: map[string]Preferences{
				"alice": *newPreferences(),
				"bob":   *newPreferences(),
			}}
			if err := f.Validate(); err != nil {
				t.Fatal(err)
			}
		})
		t.Run("empty_user_id", func(t *testing.T) {
			t.Parallel()
			f := &usersFile{Users: map[string]Preferences{
				"": {Version: currentVersion},
			}}
			if err := f.Validate(); err == nil {
				t.Fatal("expected error for empty user ID key")
			}
		})
		t.Run("invalid_prefs_propagate", func(t *testing.T) {
			t.Parallel()
			f := &usersFile{Users: map[string]Preferences{
				"alice": {Version: 99},
			}}
			if err := f.Validate(); err == nil {
				t.Fatal("expected error for invalid prefs")
			}
		})
	})
}

func TestUsers(t *testing.T) {
	t.Parallel()
	t.Run("round_trip", func(t *testing.T) {
		t.Parallel()
		fp := filepath.Join(t.TempDir(), "preferences.json")
		s, err := Open(t.Context(), logtest.New(t), fp)
		if err != nil {
			t.Fatal(err)
		}
		want := Preferences{
			Version: currentVersion,
			Repositories: []RepoPrefs{
				{Path: "github/caic", BaseBranch: "develop"},
				{Path: "github/other"},
			},
			Harness: "claude",
			Models:  map[string]string{"claude": "opus"},
			Efforts: EffortPreferences{"claude": {"opus": "max"}},
			Settings: Settings{
				BaseImage:       "custom:latest",
				Harnesses:       HarnessSettings{Claude: ClaudeSettings{AutoCompactTokenLimit: 120000}, Codex: CodexSettings{AutoCompactTokenLimit: 90000}, Pi: PiSettings{ReserveTokens: new(0), KeepRecentTokens: new(2000)}, OpenCode: OpenCodeSettings{BufferTokens: new(3000)}},
				RuntimeSettings: map[string]RuntimeSettings{"docker": {ContainerPlatform: "linux/amd64", MaxCPUs: 4}, "podman": {ContainerPlatform: "linux/arm64", MaxCPUs: 2}},
				PurgeDelay:      91 * time.Second,
				WellKnownCaches: map[string]bool{"go-mod": true, "npm": false},
				CacheMappings: []CacheMapping{
					{HostPath: "/host/cache", ContainerPath: "/container/cache", Enabled: false},
				},
				CustomMounts: []MountMapping{
					{HostPath: "/host/data", ContainerPath: "/container/data", Enabled: false, ReadOnly: true},
				},
			},
		}
		if err := s.Update("alice", func(p *Preferences) { *p = want }); err != nil {
			t.Fatal(err)
		}
		// Reopen to verify persistence.
		s2, err := Open(t.Context(), logtest.New(t), fp)
		if err != nil {
			t.Fatal(err)
		}
		got := s2.Get("alice")
		if !reflect.DeepEqual(got.Settings.Harnesses, want.Settings.Harnesses) {
			t.Fatalf("compaction thresholds = %v", got.Settings.Harnesses)
		}
		if s2.Get("bob").Settings.Harnesses != (HarnessSettings{}) {
			t.Fatal("thresholds leaked to another account")
		}
		if len(got.Settings.GitTagGlobs) != 0 || !slices.Equal(s2.Get("bob").Settings.GitTagGlobs, []string{"*"}) {
			t.Fatal("Git tag mirroring opt-out did not persist independently of another account's default")
		}
		if got.Harness != want.Harness {
			t.Errorf("harness = %q, want %q", got.Harness, want.Harness)
		}
		if got.Settings.BaseImage != want.Settings.BaseImage {
			t.Errorf("baseImage = %q, want %q", got.Settings.BaseImage, want.Settings.BaseImage)
		}
		if got.Settings.RuntimeSettings["docker"] != want.Settings.RuntimeSettings["docker"] || got.Settings.RuntimeSettings["podman"] != want.Settings.RuntimeSettings["podman"] {
			t.Errorf("runtimeSettings = %v, want %v", got.Settings.RuntimeSettings, want.Settings.RuntimeSettings)
		}
		if got.Settings.PurgeDelay != want.Settings.PurgeDelay {
			t.Errorf("purgeDelay = %s, want %s", got.Settings.PurgeDelay, want.Settings.PurgeDelay)
		}
		if len(got.Repositories) != len(want.Repositories) {
			t.Fatalf("repos len = %d, want %d", len(got.Repositories), len(want.Repositories))
		}
		for i, r := range got.Repositories {
			if r.Path != want.Repositories[i].Path {
				t.Errorf("repos[%d].path = %q, want %q", i, r.Path, want.Repositories[i].Path)
			}
		}
		if m := got.Models["claude"]; m != "opus" {
			t.Errorf("models[claude] = %q, want %q", m, "opus")
		}
		if e := got.Efforts["claude"]["opus"]; e != "max" {
			t.Errorf("efforts[claude][opus] = %q, want %q", e, "max")
		}
		if len(got.Settings.WellKnownCaches) != 2 {
			t.Fatalf("wellKnownCaches len = %d, want 2", len(got.Settings.WellKnownCaches))
		}
		if !got.Settings.WellKnownCaches["go-mod"] {
			t.Error("wellKnownCaches[go-mod] = false, want true")
		}
		if got.Settings.WellKnownCaches["npm"] {
			t.Error("wellKnownCaches[npm] = true, want false")
		}
		if len(got.Settings.CacheMappings) != 1 {
			t.Fatalf("cacheMappings len = %d, want 1", len(got.Settings.CacheMappings))
		}
		if got.Settings.CacheMappings[0].HostPath != "/host/cache" {
			t.Errorf("cacheMappings[0].hostPath = %q, want %q", got.Settings.CacheMappings[0].HostPath, "/host/cache")
		}
		if got.Settings.CacheMappings[0].Enabled {
			t.Error("cacheMappings[0].enabled = true, want false")
		}
		if len(got.Settings.CustomMounts) != 1 {
			t.Fatalf("customMounts len = %d, want 1", len(got.Settings.CustomMounts))
		}
		if got.Settings.CustomMounts[0].HostPath != "/host/data" {
			t.Errorf("customMounts[0].hostPath = %q, want %q", got.Settings.CustomMounts[0].HostPath, "/host/data")
		}
		if got.Settings.CustomMounts[0].Enabled {
			t.Error("customMounts[0].enabled = true, want false")
		}
		if !got.Settings.CustomMounts[0].ReadOnly {
			t.Error("customMounts[0].readOnly = false, want true")
		}
	})

	t.Run("missing_file_returns_defaults", func(t *testing.T) {
		t.Parallel()
		fp := filepath.Join(t.TempDir(), "nonexistent", "preferences.json")
		s, err := Open(t.Context(), logtest.New(t), fp)
		if err != nil {
			t.Fatal(err)
		}
		got := s.Get("anyuser")
		if got.Version != currentVersion {
			t.Errorf("version = %d, want %d", got.Version, currentVersion)
		}
		if got.Settings.PurgeDelay != 15*time.Second {
			t.Errorf("purgeDelay = %s, want %s", got.Settings.PurgeDelay, 15*time.Second)
		}
	})

	t.Run("update_persists", func(t *testing.T) {
		t.Parallel()
		fp := filepath.Join(t.TempDir(), "preferences.json")
		s, err := Open(t.Context(), logtest.New(t), fp)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Update("u1", func(p *Preferences) { p.Harness = "claude" }); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(fp); err != nil {
			t.Fatal(err)
		}
		s2, err := Open(t.Context(), logtest.New(t), fp)
		if err != nil {
			t.Fatal(err)
		}
		if got := s2.Get("u1"); got.Harness != "claude" {
			t.Errorf("harness = %q, want %q", got.Harness, "claude")
		}
	})

	t.Run("users_are_isolated", func(t *testing.T) {
		t.Parallel()
		fp := filepath.Join(t.TempDir(), "preferences.json")
		s, err := Open(t.Context(), logtest.New(t), fp)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Update("alice", func(p *Preferences) { p.Harness = "claude" }); err != nil {
			t.Fatal(err)
		}
		if got := s.Get("bob"); got.Harness != "" {
			t.Errorf("bob should have empty harness, got %q", got.Harness)
		}
	})

	t.Run("update_rejects_invalid_prefs", func(t *testing.T) {
		t.Parallel()
		fp := filepath.Join(t.TempDir(), "preferences.json")
		s, err := Open(t.Context(), logtest.New(t), fp)
		if err != nil {
			t.Fatal(err)
		}
		err = s.Update("u", func(p *Preferences) {
			p.Repositories = []RepoPrefs{{Path: ""}}
		})
		if err == nil {
			t.Fatal("expected error for invalid prefs")
		}
		// Cached state must not be updated on failure.
		if got := s.Get("u"); len(got.Repositories) != 0 {
			t.Errorf("cached state was mutated despite validation failure")
		}
	})

	t.Run("get_returns_deep_copy", func(t *testing.T) {
		t.Parallel()
		fp := filepath.Join(t.TempDir(), "preferences.json")
		s, err := Open(t.Context(), logtest.New(t), fp)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Update("u", func(p *Preferences) {
			p.TouchRepo("github/foo", &RepoPrefs{Harness: "claude", Model: "opus"})
			p.Efforts = EffortPreferences{"claude": {"opus": "max"}}
			p.Settings.WellKnownCaches = map[string]bool{"go-mod": true}
			p.Settings.RuntimeSettings = map[string]RuntimeSettings{"docker": {MaxCPUs: 4}}
			p.Settings.CacheMappings = []CacheMapping{{HostPath: "/a", ContainerPath: "/b", Enabled: true}}
			p.Settings.CustomMounts = []MountMapping{{HostPath: "/c", ContainerPath: "/d", Enabled: true}}
		}); err != nil {
			t.Fatal(err)
		}

		snapshot := s.Get("u")

		snapshot.Harness = "mutated"
		if got := s.Get("u"); got.Harness == "mutated" {
			t.Error("scalar field aliased")
		}

		snapshot.Repositories[0].Harness = "mutated"
		if got := s.Get("u"); got.Repositories[0].Harness == "mutated" {
			t.Error("slice element aliased")
		}

		snapshot.Models["claude"] = "mutated"
		if got := s.Get("u"); got.Models["claude"] == "mutated" {
			t.Error("map aliased")
		}

		snapshot.Efforts["claude"]["opus"] = "mutated"
		if got := s.Get("u"); got.Efforts["claude"]["opus"] == "mutated" {
			t.Error("efforts map aliased")
		}

		snapshot.Settings.RuntimeSettings["docker"] = RuntimeSettings{MaxCPUs: 99}
		if got := s.Get("u"); got.Settings.RuntimeSettings["docker"].MaxCPUs != 4 {
			t.Fatal("runtime settings snapshot mutated stored preferences")
		}
		snapshot.Settings.WellKnownCaches["go-mod"] = false
		if got := s.Get("u"); !got.Settings.WellKnownCaches["go-mod"] {
			t.Error("wellKnownCaches map aliased")
		}

		snapshot.Settings.CacheMappings[0].HostPath = "mutated"
		if got := s.Get("u"); got.Settings.CacheMappings[0].HostPath == "mutated" {
			t.Error("cacheMappings slice aliased")
		}

		snapshot.Settings.CustomMounts[0].HostPath = "mutated"
		if got := s.Get("u"); got.Settings.CustomMounts[0].HostPath == "mutated" {
			t.Error("customMounts slice aliased")
		}
	})
}
