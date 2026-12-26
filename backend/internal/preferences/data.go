// Preferences file decoding and explicit projections between disk and runtime values.

package preferences

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"slices"
	"time"

	v2 "github.com/caic-xyz/caic/backend/internal/preferences/data/v2"
	"github.com/caic-xyz/md"
	"github.com/maruel/apisdkgen/apidto"
)

// decodeUsersFile reads the preferences file and reports whether any user's
// preferences held an older version.
func decodeUsersFile(raw []byte) (*usersFile, bool, error) {
	var f struct {
		Users map[string]jsontext.Value `json:"users"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, false, err
	}
	var users map[string]Preferences
	if f.Users != nil {
		users = make(map[string]Preferences, len(f.Users))
	}
	anyOld := false
	for id, rawUser := range f.Users {
		p, old, err := decodePreferences(rawUser)
		if err != nil {
			return nil, false, fmt.Errorf("user %q: %w", id, err)
		}
		anyOld = anyOld || old
		users[id] = preferencesFromData(p)
	}
	return &usersFile{Users: users}, anyOld, nil
}

// decodePreferences reads one user's preferences, migrates version 1, and
// reports whether raw held it.
//
// Version 1 (v1.Duration) stored purgeDelay as integer nanoseconds; version 2
// stores seconds. Every other member is unchanged.
//
// TODO: delete v1 once the first release tag that writes v2 is more than 90 days old.
func decodePreferences(raw jsontext.Value) (*v2.Preferences, bool, error) {
	var head struct {
		Version int `json:"version"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return nil, false, err
	}
	old := head.Version == 1
	var opts []json.Options
	if old {
		opts = append(opts, json.WithUnmarshalers(json.UnmarshalFromFunc(func(dec *jsontext.Decoder, d *apidto.Duration) error {
			var ns int64
			if err := json.UnmarshalDecode(dec, &ns); err != nil {
				return err
			}
			*d = apidto.FromDuration(time.Duration(ns))
			return nil
		})))
	}
	p := &v2.Preferences{}
	if err := json.Unmarshal(raw, p, opts...); err != nil {
		return nil, false, err
	}
	if old {
		p.Version = currentVersion
	}
	return p, old, nil
}

func preferencesFromData(p *v2.Preferences) Preferences {
	var repos []RepoPrefs
	if p.Repositories != nil {
		repos = make([]RepoPrefs, len(p.Repositories))
	}
	for i := range p.Repositories {
		r := &p.Repositories[i]
		repos[i] = RepoPrefs{Path: r.Path, BaseBranch: r.BaseBranch, Harness: r.Harness, Model: r.Model, LastUsed: r.LastUsed}
	}
	var caches []CacheMapping
	if p.Settings.CacheMappings != nil {
		caches = make([]CacheMapping, len(p.Settings.CacheMappings))
	}
	for i := range p.Settings.CacheMappings {
		r := &p.Settings.CacheMappings[i]
		caches[i] = CacheMapping{HostPath: r.HostPath, ContainerPath: r.ContainerPath, Enabled: r.Enabled}
	}
	var mounts []MountMapping
	if p.Settings.CustomMounts != nil {
		mounts = make([]MountMapping, len(p.Settings.CustomMounts))
	}
	for i := range p.Settings.CustomMounts {
		r := &p.Settings.CustomMounts[i]
		mounts[i] = MountMapping{HostPath: r.HostPath, ContainerPath: r.ContainerPath, Enabled: r.Enabled, ReadOnly: r.ReadOnly}
	}
	var runtimes map[string]RuntimeSettings
	if p.Settings.RuntimeSettings != nil {
		runtimes = make(map[string]RuntimeSettings, len(p.Settings.RuntimeSettings))
	}
	for name, r := range p.Settings.RuntimeSettings {
		runtimes[name] = RuntimeSettings{ContainerPlatform: md.Platform(r.ContainerPlatform), MaxCPUs: r.MaxCPUs}
	}
	// An absent or null purgeDelay applies the default. Explicit zero is
	// retained and validated by the behavioral owner.
	delay := defaultSettings().PurgeDelay
	if p.Settings.PurgeDelay != nil {
		delay = p.Settings.PurgeDelay.AsDuration()
	}
	tagGlobs := p.Settings.GitTagGlobs
	if tagGlobs == nil {
		tagGlobs = defaultSettings().GitTagGlobs
		if p.Settings.MirrorGitTags != nil && !*p.Settings.MirrorGitTags {
			tagGlobs = []string{}
		}
	}
	return Preferences{
		Repositories: repos, Version: p.Version, Harness: p.Harness,
		Models: p.Models, Efforts: EffortPreferences(p.Efforts),
		Settings: Settings{
			AutoFixOnCIFailure: p.Settings.AutoFixOnCIFailure,
			AutoFixOnPROpen:    p.Settings.AutoFixOnPROpen,
			BaseImage:          p.Settings.BaseImage,
			Harnesses: HarnessSettings{
				Claude:   ClaudeSettings{AutoCompactTokenLimit: p.Settings.Harnesses.Claude.AutoCompactTokenLimit},
				Codex:    CodexSettings{AutoCompactTokenLimit: p.Settings.Harnesses.Codex.AutoCompactTokenLimit},
				Pi:       PiSettings{ReserveTokens: p.Settings.Harnesses.Pi.ReserveTokens, KeepRecentTokens: p.Settings.Harnesses.Pi.KeepRecentTokens},
				OpenCode: OpenCodeSettings{BufferTokens: p.Settings.Harnesses.OpenCode.BufferTokens, KeepRecentTokens: p.Settings.Harnesses.OpenCode.KeepRecentTokens},
			},
			WellKnownCaches: p.Settings.WellKnownCaches,
			RuntimeName:     p.Settings.RuntimeName,
			CacheMappings:   caches, CustomMounts: mounts,
			RuntimeSettings: runtimes, PurgeDelay: delay, GitTagGlobs: tagGlobs,
		},
	}
}

func preferencesToData(p *Preferences) v2.Preferences {
	var repos []v2.RepoPrefs
	if p.Repositories != nil {
		repos = make([]v2.RepoPrefs, len(p.Repositories))
	}
	for i := range p.Repositories {
		r := &p.Repositories[i]
		repos[i] = v2.RepoPrefs{Path: r.Path, BaseBranch: r.BaseBranch, Harness: r.Harness, Model: r.Model, LastUsed: r.LastUsed}
	}
	var caches []v2.CacheMapping
	if p.Settings.CacheMappings != nil {
		caches = make([]v2.CacheMapping, len(p.Settings.CacheMappings))
	}
	for i := range p.Settings.CacheMappings {
		r := &p.Settings.CacheMappings[i]
		caches[i] = v2.CacheMapping{HostPath: r.HostPath, ContainerPath: r.ContainerPath, Enabled: r.Enabled}
	}
	var mounts []v2.MountMapping
	if p.Settings.CustomMounts != nil {
		mounts = make([]v2.MountMapping, len(p.Settings.CustomMounts))
	}
	for i := range p.Settings.CustomMounts {
		r := &p.Settings.CustomMounts[i]
		mounts[i] = v2.MountMapping{HostPath: r.HostPath, ContainerPath: r.ContainerPath, Enabled: r.Enabled, ReadOnly: r.ReadOnly}
	}
	var runtimes map[string]v2.RuntimeSettings
	if p.Settings.RuntimeSettings != nil {
		runtimes = make(map[string]v2.RuntimeSettings, len(p.Settings.RuntimeSettings))
	}
	for name, r := range p.Settings.RuntimeSettings {
		runtimes[name] = v2.RuntimeSettings{ContainerPlatform: v2.Platform(r.ContainerPlatform), MaxCPUs: r.MaxCPUs}
	}
	delay := apidto.FromDuration(p.Settings.PurgeDelay)
	tagGlobs := p.Settings.GitTagGlobs
	if slices.Equal(tagGlobs, defaultSettings().GitTagGlobs) {
		tagGlobs = nil
	} else if len(tagGlobs) == 0 {
		tagGlobs = []string{}
	}
	return v2.Preferences{
		Repositories: repos, Version: p.Version, Harness: p.Harness,
		Models: p.Models, Efforts: v2.EffortPreferences(p.Efforts),
		Settings: v2.Settings{
			AutoFixOnCIFailure: p.Settings.AutoFixOnCIFailure,
			AutoFixOnPROpen:    p.Settings.AutoFixOnPROpen,
			BaseImage:          p.Settings.BaseImage,
			Harnesses: v2.HarnessSettings{
				Claude:   v2.ClaudeSettings{AutoCompactTokenLimit: p.Settings.Harnesses.Claude.AutoCompactTokenLimit},
				Codex:    v2.CodexSettings{AutoCompactTokenLimit: p.Settings.Harnesses.Codex.AutoCompactTokenLimit},
				Pi:       v2.PiSettings{ReserveTokens: p.Settings.Harnesses.Pi.ReserveTokens, KeepRecentTokens: p.Settings.Harnesses.Pi.KeepRecentTokens},
				OpenCode: v2.OpenCodeSettings{BufferTokens: p.Settings.Harnesses.OpenCode.BufferTokens, KeepRecentTokens: p.Settings.Harnesses.OpenCode.KeepRecentTokens},
			},
			WellKnownCaches: p.Settings.WellKnownCaches,
			RuntimeName:     p.Settings.RuntimeName,
			CacheMappings:   caches, CustomMounts: mounts,
			RuntimeSettings: runtimes, PurgeDelay: &delay, GitTagGlobs: tagGlobs,
		},
	}
}

func usersFileToData(users map[string]Preferences) v2.UsersFile {
	var stored map[string]v2.Preferences
	if users != nil {
		stored = make(map[string]v2.Preferences, len(users))
	}
	for id := range users {
		p := users[id]
		stored[id] = preferencesToData(&p)
	}
	return v2.UsersFile{Users: stored}
}
