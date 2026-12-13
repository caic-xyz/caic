// HTTP handlers for server configuration, preferences, repos, harnesses, caches, metrics, and voice token.

package server

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/caic-xyz/md"
	"github.com/caic-xyz/md/git"
	"github.com/maruel/apisdkgen/apidto"

	"github.com/caic-xyz/caic/backend/frontend"
	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/auth"
	"github.com/caic-xyz/caic/backend/internal/ci"
	"github.com/caic-xyz/caic/backend/internal/forge"
	"github.com/caic-xyz/caic/backend/internal/forge/forgemgr"
	"github.com/caic-xyz/caic/backend/internal/preferences"
	"github.com/caic-xyz/caic/backend/internal/repo"
	caicruntime "github.com/caic-xyz/caic/backend/internal/runtime"
	"github.com/caic-xyz/caic/backend/internal/server/api"
	v1 "github.com/caic-xyz/caic/backend/internal/server/api/v1"
	"github.com/caic-xyz/caic/backend/internal/server/apiconv"
	"github.com/caic-xyz/caic/backend/internal/tailscale"
	"github.com/caic-xyz/caic/backend/internal/task/taskmgr"
	"github.com/caic-xyz/caic/metrics"
	"github.com/gomodedev/gomode/autoupdate"
	"github.com/gomodedev/gomode/oauth/oauthclient"
)

type serverHandlers struct {
	version         string
	updater         *autoupdate.Updater
	updateInstalled func()

	log               *slog.Logger
	serverCtx         context.Context
	workers           *backgroundWorkers
	runtimes          *caicruntime.Router
	tailscale         *tailscale.Credential
	forgeMgr          *forgemgr.Manager
	prefs             *preferences.Store
	checkouts         *repo.Registry
	checkoutRoot      string
	repoStatus        *ci.RepoStatusStore
	taskMgr           *taskmgr.Manager
	caches            *CacheStore
	metrics           *metrics.Store
	systemStats       *systemStats
	harnessModels     *HarnessModels
	imageRefresh      *ImageRefresh
	authStore         *auth.Store
	githubOAuth       *oauthclient.ProviderConfig
	gitlabOAuth       *oauthclient.ProviderConfig
	googleOAuth       *oauthclient.ProviderConfig
	mcpOAuthAvailable bool
	voiceGateway      v1.VoiceGatewayMetadata
}

func (h *serverHandlers) getConfig(ctx context.Context, _ *api.EmptyReq) (*v1.Config, error) {
	displayName, err := os.Hostname()
	if err != nil {
		h.log.WarnContext(ctx, "failed to get hostname", "err", err)
	}
	displayName, _, _ = strings.Cut(displayName, ".")
	cfg := &v1.Config{
		ImageConstraints:     v1.ImageUploadConstraints(),
		Version:              h.version,
		DisplayName:          displayName,
		USBAvailable:         runtime.GOOS == "linux",
		DisplayAvailable:     true,
		SudoAvailable:        true,
		GitHubTokenAvailable: h.forgeMgr.GitHubToken() != "" || h.githubOAuth != nil,
		VoiceGateway:         h.voiceGateway,
		GitHubAppEnabled:     h.forgeMgr.GitHubApp() != nil,
		MCPOAuthAvailable:    h.mcpOAuthAvailable,
	}
	if until, err := h.tailscale.Until(ctx); err == nil {
		cfg.TailscaleAvailable = true
		cfg.TailscaleAvailableUntil = apidto.FromTime(until)
	}
	cfg.AuthProviders = h.authProviders()
	cfg.Runtimes = make([]v1.RuntimeInfo, len(h.runtimes.Runtimes))
	for i, rt := range h.runtimes.Runtimes {
		cfg.Runtimes[i] = v1.RuntimeInfo{Name: string(rt.Name())}
	}
	return cfg, nil
}

// authProviders returns the list of configured OAuth provider names.
func (h *serverHandlers) authProviders() []string {
	var ps []string
	if h.githubOAuth != nil {
		ps = append(ps, "github")
	}
	if h.gitlabOAuth != nil {
		ps = append(ps, "gitlab")
	}
	if h.googleOAuth != nil {
		ps = append(ps, "google")
	}
	return ps
}

// getVersion returns the current server version and checks GitHub for the latest release.
func (h *serverHandlers) getVersion(ctx context.Context, _ *api.EmptyReq) (*v1.VersionResp, error) {
	current := h.version
	available := h.updater != nil && h.forgeMgr.GitHubToken() != ""
	resp := &v1.VersionResp{
		Current:      current,
		AutoUpdateOn: available && autoupdate.IsStable(autoupdate.Version()),
	}
	if available {
		latest, err := h.updater.Latest(ctx)
		if err != nil {
			resp.CheckError = err.Error()
		} else {
			resp.Latest = latest
			resp.UpdateAvail = autoupdate.IsNewer(latest, current)
		}
	}
	return resp, nil
}

// triggerUpdate starts a background update check-and-install. Returns immediately.
func (h *serverHandlers) triggerUpdate(ctx context.Context, _ *api.EmptyReq) (*v1.UpdateResp, error) {
	available := h.updater != nil && h.forgeMgr.GitHubToken() != ""
	if !available {
		return nil, &api.Error{Status: http.StatusInternalServerError, Code: api.CodeUpdateUnavailable, Message: "GitHub token not configured; cannot check for updates"}
	}
	current := h.version
	latest, err := h.updater.Latest(ctx)
	if err != nil {
		return nil, &api.Error{Status: http.StatusInternalServerError, Code: api.CodeUpdateCheckFailed, Message: "failed to check the latest version", Cause: err}
	}
	if !autoupdate.IsStable(autoupdate.Version()) || !autoupdate.IsNewer(latest, autoupdate.Version()) {
		return &v1.UpdateResp{Status: "already_up_to_date"}, nil
	}
	h.workers.Go(func() {
		h.log.InfoContext(h.serverCtx, "update triggered by user", "current", current, "latest", latest)
		installed, err := h.updater.Update(h.serverCtx)
		if err != nil {
			h.log.WarnContext(h.serverCtx, "background update failed", "err", err)
		}
		if installed != "" {
			h.updateInstalled()
		}
	})
	return &v1.UpdateResp{Status: "started"}, nil
}

func (h *serverHandlers) getPreferences(ctx context.Context, _ *api.EmptyReq) (*v1.PreferencesResp, error) {
	prefs := h.prefs.Get(userIDFromCtx(ctx))
	recent := prefs.RecentRepos(time.Now())
	repoPrefs := make([]v1.RepoPrefsResp, len(recent))
	for i, r := range recent {
		repoPrefs[i] = v1.RepoPrefsResp{
			Path:           r.Path,
			BaseBranch:     r.BaseBranch,
			Harness:        r.Harness,
			RequestedModel: r.Model,
		}
	}
	cacheMappings := make([]v1.CacheMappingResp, len(prefs.Settings.CacheMappings))
	for i, m := range prefs.Settings.CacheMappings {
		target, err := md.ResolveMountTarget(m.HostPath, m.ContainerPath)
		effectivePath := ""
		if err != nil {
			h.log.ErrorContext(ctx, "stored cache mapping is invalid", "index", i, "err", err)
		} else {
			effectivePath = md.ResolveContainerPath(target)
		}
		cacheMappings[i] = v1.CacheMappingResp{
			HostPath:              m.HostPath,
			ContainerPath:         m.ContainerPath,
			ResolvedContainerPath: effectivePath,
			Enabled:               m.Enabled,
		}
	}
	customMounts := make([]v1.MountMappingResp, len(prefs.Settings.CustomMounts))
	for i, m := range prefs.Settings.CustomMounts {
		target, err := md.ResolveMountTarget(m.HostPath, m.ContainerPath)
		effectivePath := ""
		if err != nil {
			h.log.ErrorContext(ctx, "stored custom mount is invalid", "index", i, "err", err)
		} else {
			effectivePath = md.ResolveContainerPath(target)
		}
		customMounts[i] = v1.MountMappingResp{
			HostPath:              m.HostPath,
			ContainerPath:         m.ContainerPath,
			ResolvedContainerPath: effectivePath,
			Enabled:               m.Enabled,
			ReadOnly:              m.ReadOnly,
		}
	}
	runtimeSettings := make(map[string]v1.RuntimeSettings, len(prefs.Settings.RuntimeSettings))
	for name, settings := range prefs.Settings.RuntimeSettings {
		runtimeSettings[name] = v1.RuntimeSettings{
			ContainerPlatform: v1.Platform(settings.ContainerPlatform),
			MaxCPUs:           settings.MaxCPUs,
		}
	}
	return &v1.PreferencesResp{
		Repositories: repoPrefs,
		Harness:      prefs.Harness,
		Models:       prefs.Models,
		Efforts:      map[string]map[string]string(prefs.Efforts),
		Settings: v1.UserSettings{
			AutoFixOnCIFailure: prefs.Settings.AutoFixOnCIFailure,
			AutoFixOnPROpen:    prefs.Settings.AutoFixOnPROpen,
			BaseImage:          prefs.Settings.BaseImage,
			Harnesses: v1.HarnessSettings{
				Claude:   v1.ClaudeSettings{AutoCompactTokenLimit: prefs.Settings.Harnesses.Claude.AutoCompactTokenLimit},
				Codex:    v1.CodexSettings{AutoCompactTokenLimit: prefs.Settings.Harnesses.Codex.AutoCompactTokenLimit},
				Pi:       v1.PiSettings{ReserveTokens: prefs.Settings.Harnesses.Pi.ReserveTokens, KeepRecentTokens: prefs.Settings.Harnesses.Pi.KeepRecentTokens},
				OpenCode: v1.OpenCodeSettings{BufferTokens: prefs.Settings.Harnesses.OpenCode.BufferTokens, KeepRecentTokens: prefs.Settings.Harnesses.OpenCode.KeepRecentTokens},
			},
			RuntimeSettings: runtimeSettings,
			PurgeDelay:      apidto.FromDuration(prefs.Settings.PurgeDelay),
			MirrorGitTags:   new(len(prefs.Settings.GitTagGlobs) > 0),
			RuntimeName:     prefs.Settings.RuntimeName,
			WellKnownCaches: prefs.Settings.WellKnownCaches,
			CacheMappings:   cacheMappings,
			CustomMounts:    customMounts,
		},
	}, nil
}

func (h *serverHandlers) updatePreferences(ctx context.Context, req *v1.UpdatePreferencesReq) (*v1.PreferencesResp, error) {
	wellKnown, err := h.caches.WellKnown(ctx)
	if err != nil {
		return nil, err
	}
	if err := validatePreferenceSettings(&req.Settings, wellKnown); err != nil {
		return nil, err
	}
	if req.Settings.RuntimeName != "" {
		if _, ok := h.runtimes.ByName[caicruntime.Name(req.Settings.RuntimeName)]; !ok {
			return nil, &api.Error{Status: http.StatusBadRequest, Code: api.CodeUnknownRuntime, Message: fmt.Sprintf("unknown runtime %q", req.Settings.RuntimeName)}
		}
	}
	if err := h.prefs.Update(userIDFromCtx(ctx), func(p *preferences.Preferences) {
		p.Settings.AutoFixOnCIFailure = req.Settings.AutoFixOnCIFailure
		p.Settings.AutoFixOnPROpen = req.Settings.AutoFixOnPROpen
		p.Settings.BaseImage = req.Settings.BaseImage
		p.Settings.Harnesses = harnessSettingsFromAPI(req.Settings.Harnesses)
		p.Settings.RuntimeSettings = runtimeSettingsFromAPI(req.Settings.RuntimeSettings)
		p.Settings.PurgeDelay = req.Settings.PurgeDelay.AsDuration()
		if req.Settings.MirrorGitTags != nil {
			if !*req.Settings.MirrorGitTags {
				p.Settings.GitTagGlobs = []string{}
			} else if len(p.Settings.GitTagGlobs) == 0 {
				p.Settings.GitTagGlobs = []string{preferences.DefaultGitTagGlob}
			}
		}
		p.Settings.RuntimeName = req.Settings.RuntimeName
		p.Settings.WellKnownCaches = req.Settings.WellKnownCaches
		if req.Settings.CacheMappings != nil {
			p.Settings.CacheMappings = make([]preferences.CacheMapping, len(req.Settings.CacheMappings))
			for i, m := range req.Settings.CacheMappings {
				p.Settings.CacheMappings[i] = preferences.CacheMapping{
					HostPath:      m.HostPath,
					ContainerPath: m.ContainerPath,
					Enabled:       m.Enabled,
				}
			}
		}
		if req.Settings.CustomMounts != nil {
			p.Settings.CustomMounts = make([]preferences.MountMapping, len(req.Settings.CustomMounts))
			for i, m := range req.Settings.CustomMounts {
				p.Settings.CustomMounts[i] = preferences.MountMapping{
					HostPath:      m.HostPath,
					ContainerPath: m.ContainerPath,
					Enabled:       m.Enabled,
					ReadOnly:      m.ReadOnly,
				}
			}
		}
	}); err != nil {
		return nil, &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: "failed to save preferences", Cause: err}
	}
	// Return the updated preferences.
	return h.getPreferences(ctx, nil)
}

// preferenceTokenBudget identifies an optional token budget in the API settings.
type preferenceTokenBudget struct {
	path  string
	value *int
}

// validatePreferenceSettings verifies settings that require runtime-owned data.
func validatePreferenceSettings(settings *v1.UserSettings, wellKnown map[string][]md.CacheMount) error {
	for _, budget := range []preferenceTokenBudget{
		{"harnesses.pi.reserveTokens", settings.Harnesses.Pi.ReserveTokens},
		{"harnesses.pi.keepRecentTokens", settings.Harnesses.Pi.KeepRecentTokens},
		{"harnesses.opencode.bufferTokens", settings.Harnesses.OpenCode.BufferTokens},
		{"harnesses.opencode.keepRecentTokens", settings.Harnesses.OpenCode.KeepRecentTokens},
	} {
		if n := budget.value; n != nil && (*n < 0 || *n > 2147483647) {
			return &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: budget.path + " must be between 0 and 2147483647 tokens"}
		}
	}
	if n := settings.Harnesses.Claude.AutoCompactTokenLimit; n < 0 || n > 2147483647 {
		return &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "harnesses.claude.autoCompactTokenLimit must be between 0 and 2147483647 tokens"}
	}
	if n := settings.Harnesses.Codex.AutoCompactTokenLimit; n < 0 || n > 2147483647 {
		return &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "harnesses.codex.autoCompactTokenLimit must be between 0 and 2147483647 tokens"}
	}
	for name := range settings.WellKnownCaches {
		if _, ok := wellKnown[name]; !ok {
			return &api.Error{Status: http.StatusBadRequest, Code: api.CodeUnknownCache, Message: "unknown cache: " + name}
		}
	}
	for i, m := range settings.CacheMappings {
		if _, err := md.ResolveMountTarget(m.HostPath, m.ContainerPath); err != nil {
			return &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: fmt.Sprintf("cacheMappings[%d]: %s", i, err)}
		}
	}
	for i, m := range settings.CustomMounts {
		if _, err := md.ResolveMountTarget(m.HostPath, m.ContainerPath); err != nil {
			return &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: fmt.Sprintf("customMounts[%d]: %s", i, err)}
		}
	}
	return nil
}

func harnessSettingsFromAPI(settings v1.HarnessSettings) preferences.HarnessSettings {
	return preferences.HarnessSettings{
		Claude:   preferences.ClaudeSettings{AutoCompactTokenLimit: settings.Claude.AutoCompactTokenLimit},
		Codex:    preferences.CodexSettings{AutoCompactTokenLimit: settings.Codex.AutoCompactTokenLimit},
		Pi:       preferences.PiSettings{ReserveTokens: settings.Pi.ReserveTokens, KeepRecentTokens: settings.Pi.KeepRecentTokens},
		OpenCode: preferences.OpenCodeSettings{BufferTokens: settings.OpenCode.BufferTokens, KeepRecentTokens: settings.OpenCode.KeepRecentTokens},
	}
}

func runtimeSettingsFromAPI(settings map[string]v1.RuntimeSettings) map[string]preferences.RuntimeSettings {
	if settings == nil {
		return nil
	}
	result := make(map[string]preferences.RuntimeSettings, len(settings))
	for name, config := range settings {
		result[name] = preferences.RuntimeSettings{ContainerPlatform: md.Platform(config.ContainerPlatform), MaxCPUs: config.MaxCPUs}
	}
	return result
}

func cacheMountsFromSettings(settings *preferences.Settings, wellKnown map[string][]md.CacheMount) ([]caicruntime.CacheMount, error) {
	var caches []caicruntime.CacheMount
	names := slices.Sorted(maps.Keys(wellKnown))
	for _, name := range names {
		if !settings.WellKnownCaches[name] {
			continue
		}
		for _, c := range wellKnown[name] {
			caches = append(caches, caicruntime.CacheMount{
				Name:          c.Name,
				Description:   c.Description,
				HostPath:      c.HostPath,
				ContainerPath: c.ContainerPath,
				ReadOnly:      c.ReadOnly,
				Shallow:       c.Shallow,
			})
		}
	}
	for i, m := range settings.CacheMappings {
		if !m.Enabled {
			continue
		}
		target, err := md.ResolveMountTarget(m.HostPath, m.ContainerPath)
		if err != nil {
			return nil, fmt.Errorf("custom cache %d: %w", i, err)
		}
		caches = append(caches, caicruntime.CacheMount{
			Name:          fmt.Sprintf("custom-cache-%d", i),
			HostPath:      m.HostPath,
			ContainerPath: md.ResolveContainerPath(target),
		})
	}
	return caches, nil
}

func mountsFromSettings(settings *preferences.Settings) ([]caicruntime.Mount, error) {
	mounts := make([]caicruntime.Mount, 0, len(settings.CustomMounts))
	for i, m := range settings.CustomMounts {
		if !m.Enabled {
			continue
		}
		target, err := md.ResolveMountTarget(m.HostPath, m.ContainerPath)
		if err != nil {
			return nil, fmt.Errorf("custom mount %d: %w", i, err)
		}
		mounts = append(mounts, caicruntime.Mount{
			HostPath:      m.HostPath,
			ContainerPath: md.ResolveContainerPath(target),
			ReadOnly:      m.ReadOnly,
		})
	}
	return mounts, nil
}

func (h *serverHandlers) listHarnesses(_ context.Context, _ *api.EmptyReq) (*[]v1.HarnessInfo, error) {
	backends := h.taskMgr.Backends
	out := make([]v1.HarnessInfo, 0, len(backends))
	for h, b := range backends {
		name, err := apiconv.Harness(h)
		if err != nil {
			return nil, fmt.Errorf("convert available harness %q: %w", h, err)
		}
		quotaGroup, err := apiconv.QuotaProvider(b.QuotaProvider())
		if err != nil {
			return nil, fmt.Errorf("convert %s quota provider: %w", h, err)
		}
		inventory := b.ModelInventory()
		_, supportsModelRefresh := b.(agent.ModelFetcher)
		models := make([]v1.Model, 0, len(inventory.Models))
		for _, model := range inventory.Models {
			models = append(models, v1.Model{
				ID:            model.ID,
				EffortOptions: nonNilSlice(model.EffortOptions),
			})
		}
		out = append(out, v1.HarnessInfo{
			Name:                 name,
			Models:               models,
			SupportsImages:       b.SupportsImages(),
			SupportsCompact:      b.SupportsCompact(),
			SupportsModelRefresh: supportsModelRefresh,
			QuotaGroup:           quotaGroup,
			LogoURL:              harnessLogoURL(name),
		})
	}
	slices.SortFunc(out, func(a, b v1.HarnessInfo) int {
		return strings.Compare(string(a.Name), string(b.Name))
	})
	return &out, nil
}

// harnessLogoURL returns the embedded logo URL for a harness, or "" when none exists.
func harnessLogoURL(name v1.Harness) string {
	logo := string(name)
	if name == v1.HarnessClaude {
		// The Claude Code logo is shared with the claudecode quota provider.
		logo = string(v1.QuotaProviderClaudeCode)
	}
	if name == v1.HarnessDsh {
		logo = string(v1.QuotaProviderDeepSeek)
	}
	if file := frontend.LogoFile(logo); file != "" {
		return "/logos/" + file
	}
	return ""
}

// refreshHarness bypasses one model cache, then returns that harness inventory.
func (h *serverHandlers) refreshHarness(ctx context.Context, req *v1.RefreshHarnessReq) (*v1.HarnessInfo, error) {
	agentHarness, err := apiconv.AgentHarness(req.Harness)
	if err != nil {
		return nil, &api.Error{Status: http.StatusBadRequest, Code: api.CodeUnknownHarness, Message: err.Error()}
	}
	if h.harnessModels == nil {
		return nil, &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: "model refresh is unavailable"}
	}
	if err := h.harnessModels.Refresh(ctx, agentHarness); err != nil {
		return nil, &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: fmt.Sprintf("failed to refresh the %s models", agentHarness), Cause: err}
	}
	harnesses, err := h.listHarnesses(ctx, &api.EmptyReq{})
	if err != nil {
		return nil, err
	}
	for _, info := range *harnesses {
		if info.Name == req.Harness {
			return &info, nil
		}
	}
	return nil, &api.Error{Status: http.StatusNotFound, Code: api.CodeNotFound, Message: "harness not available"}
}

func (h *serverHandlers) startImageRefresh(ctx context.Context, req *v1.ImageRefreshReq) (*v1.ImageRefreshStatus, error) {
	if h.imageRefresh == nil {
		return nil, &api.Error{Status: http.StatusServiceUnavailable, Code: api.CodeInternalError, Message: "image refresh is unavailable"}
	}
	// The build must outlive this request and stop with the server.
	status, err := h.imageRefresh.Start(h.serverCtx, userIDFromCtx(ctx), req.Runtime) //nolint:contextcheck // background job uses server lifetime
	if err != nil {
		if errors.Is(err, errImageRefreshBusy) {
			return nil, &api.Error{Status: http.StatusConflict, Code: api.CodeBadRequest, Message: err.Error()}
		}
		return nil, &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: err.Error()}
	}
	return &status, nil
}

func (h *serverHandlers) getImageRefresh(ctx context.Context, req *v1.ImageRefreshReq) (*v1.ImageRefreshStatus, error) {
	if h.imageRefresh == nil {
		return &v1.ImageRefreshStatus{State: v1.ImageRefreshIdle}, nil
	}
	status, err := h.imageRefresh.Status(userIDFromCtx(ctx), req.Runtime)
	if err != nil {
		return nil, &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: err.Error()}
	}
	if status.State == "" {
		status.State = v1.ImageRefreshIdle
	}
	return &status, nil
}

func nonNilSlice[T any](values []T) []T {
	if values == nil {
		return []T{}
	}
	return values
}

func (h *serverHandlers) listCaches(ctx context.Context, _ *api.EmptyReq) (*v1.WellKnownCachesResp, error) {
	caches, err := h.caches.WellKnown(ctx)
	if err != nil {
		return nil, err
	}
	harnessMounts := make([]string, 0, len(md.HarnessMounts))
	for _, hp := range md.HarnessMounts {
		for _, p := range hp.HomePaths {
			harnessMounts = append(harnessMounts, "~/"+p)
		}
	}
	slices.Sort(harnessMounts)
	harnessMounts = slices.Compact(harnessMounts)

	wellKnown := make([]v1.WellKnownCache, 0, len(caches))
	for name, mounts := range caches {
		containerPaths := make([]string, len(mounts))
		for i, m := range mounts {
			containerPaths[i] = m.ContainerPath
		}
		wellKnown = append(wellKnown, v1.WellKnownCache{
			Name:        name,
			Description: mounts[0].Description,
			Mounts:      containerPaths,
		})
	}
	slices.SortFunc(wellKnown, func(a, b v1.WellKnownCache) int {
		return strings.Compare(a.Name, b.Name)
	})

	return &v1.WellKnownCachesResp{
		HarnessMounts: harnessMounts,
		WellKnown:     wellKnown,
	}, nil
}

func (h *serverHandlers) getCacheSizes(_ context.Context, _ *api.EmptyReq) (*v1.CacheSizesResp, error) {
	return &v1.CacheSizesResp{WellKnown: h.caches.Sizes()}, nil
}

func (h *serverHandlers) getSystemStats(_ context.Context, _ *api.EmptyReq) (*v1.SystemStatsResp, error) {
	snapshot := h.systemStats.snapshot()
	return &snapshot, nil
}

func (h *serverHandlers) getMetrics(_ context.Context, _ *api.EmptyReq) (*v1.MetricsResp, error) {
	series := h.metrics.Snapshot()
	out := make([]v1.MetricSeries, 0, len(series))
	for i := range series {
		s := &series[i]
		out = append(out, v1.MetricSeries{
			Name:    s.Name,
			Outcome: string(s.Outcome),
			Kind:    string(s.Kind),
			Unit:    string(s.Unit),
			Attrs:   s.Attrs,
			Count:   s.Count,
			Samples: s.Samples,
			Sum:     s.Sum,
			Min:     s.Min,
			P50:     s.P50,
			P95:     s.P95,
			Max:     s.Max,
			Last:    s.Last,
		})
	}
	return &v1.MetricsResp{
		Since: apidto.FromTime(h.metrics.Since),
		Resource: v1.MetricResource{
			ServiceName:    h.metrics.Resource.ServiceName,
			ServiceVersion: h.metrics.Resource.ServiceVersion,
			Host:           h.metrics.Resource.Host,
		},
		Series: out,
	}, nil
}

func (h *serverHandlers) listRepos(_ context.Context, _ *api.EmptyReq) (*[]v1.Repo, error) {
	return repoListFromSnapshot(h.log, h.checkouts.Checkouts(), h.repoStatus), nil
}

func (h *serverHandlers) handleListRepoBranches(w http.ResponseWriter, r *http.Request) {
	repoPath := r.URL.Query().Get("repo")
	if repoPath == "" {
		writeError(r.Context(), w, &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "repo is required"})
		return
	}
	info, ok := h.checkouts.Checkout(repoPath)
	if !ok {
		writeError(r.Context(), w, &api.Error{Status: http.StatusNotFound, Code: api.CodeNotFound, Message: "repository not found"})
		return
	}
	absPath := info.Dir
	ctx := r.Context()
	checkout := &git.Checkout{Root: absPath, Logger: h.log.With("repo", repoPath)}
	// Fetch local branches.
	localPairs, err := checkout.ListBranches(ctx, "")
	if err != nil {
		h.log.WarnContext(ctx, "list local branches failed", "repo", repoPath, "err", err)
	}
	seen := make(map[string]struct{}, len(localPairs))
	branches := make([]v1.BranchInfo, 0, len(localPairs))
	adoptable, err := info.AdoptableBranches(ctx, h.log)
	if err != nil {
		h.log.WarnContext(ctx, "inspect adoptable branches failed", "repo", repoPath, "err", err)
	}
	for _, p := range localPairs {
		seen[p[0]] = struct{}{}
		action := v1.BranchActionBranchOff
		if slices.Contains(adoptable, p[0]) && !h.taskMgr.BranchAssociated(repoPath, p[0]) {
			action = v1.BranchActionAdopt
		}
		branches = append(branches, v1.BranchInfo{Name: p[0], Action: action})
	}
	// Fetch remote branches from all remotes.
	remoteList, err := checkout.RunGit(ctx, "remote")
	if err != nil {
		h.log.WarnContext(ctx, "list remotes failed", "repo", repoPath, "err", err)
	}
	for remote := range strings.SplitSeq(remoteList, "\n") {
		if remote == "" {
			continue
		}
		remotePairs, err := checkout.ListBranches(ctx, remote)
		if err != nil {
			h.log.WarnContext(ctx, "list remote branches failed", "repo", repoPath, "remote", remote, "err", err)
			continue
		}
		for _, p := range remotePairs {
			if _, ok := seen[p[0]]; !ok {
				seen[p[0]] = struct{}{}
				branches = append(branches, v1.BranchInfo{Name: p[0], Remote: remote, Action: v1.BranchActionBranchOff})
			}
		}
	}
	writeJSONResponse(r.Context(), w, &v1.RepoBranchesResp{Branches: branches}, nil)
}

func (h *serverHandlers) cloneRepo(ctx context.Context, req *v1.CloneRepoReq) (*v1.Repo, error) {
	target, err := cloneTarget(h.checkoutRoot, req.URL, req.Path, h.checkouts)
	if err != nil {
		return nil, err
	}
	info, err := repo.Clone(ctx, h.log.With("repo", target.relPath), req.URL, target.dir, req.Depth)
	if err != nil {
		return nil, &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: "failed to clone the repository", Cause: err}
	}
	info.RelPath = target.relPath
	if err := h.checkouts.RegisterCheckout(info); err != nil {
		if removeErr := os.RemoveAll(target.dir); removeErr != nil {
			return nil, &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: "failed to clean up the clone: " + target.relPath, Cause: errors.Join(err, removeErr)}
		}
		return nil, &api.Error{Status: http.StatusConflict, Code: api.CodeRepositoryPathConflict, Message: "repository path conflict: " + target.relPath, Cause: err}
	}
	h.log.InfoContext(ctx, "cloned repo", "url", req.URL, "path", target.relPath)
	var remote string
	var kind forge.Kind
	if info.Repository != nil {
		remote = info.Repository.Remote
		kind = info.Repository.ForgeKind
	}
	forgeKind, err := apiconv.RepoForge(kind)
	if err != nil {
		return nil, &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: "failed to identify the repository forge", Cause: err}
	}
	return &v1.Repo{
		Path:       info.RelPath,
		Branch:     info.BaseBranch,
		BaseBranch: v1.BranchInfo{Name: info.BaseBranch, Remote: info.BaseBranchRemote},
		RemoteURL:  git.RemoteToHTTPS(remote),
		Forge:      forgeKind,
	}, nil
}

type cloneTargetPath struct {
	relPath string
	dir     string
}

func cloneTarget(root, url, path string, checkouts *repo.Registry) (cloneTargetPath, error) {
	if root == "" {
		return cloneTargetPath{}, &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: "checkout root is not configured"}
	}
	if path == "" {
		path = strings.TrimSuffix(filepath.Base(url), ".git")
		if path == "" || path == "." || path == string(filepath.Separator) {
			return cloneTargetPath{}, &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "cannot derive repo name from URL; specify path explicitly"}
		}
	}
	dir := filepath.Join(root, path)
	relPath, err := filepath.Rel(root, dir)
	if err != nil || relPath == ".." || strings.HasPrefix(relPath, ".."+string(filepath.Separator)) {
		return cloneTargetPath{}, &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "path escapes root directory"}
	}
	if _, err := os.Stat(dir); err == nil {
		return cloneTargetPath{}, &api.Error{Status: http.StatusConflict, Code: api.CodeRepositoryPathConflict, Message: "directory already exists: " + relPath}
	} else if !os.IsNotExist(err) {
		return cloneTargetPath{}, &api.Error{Status: http.StatusInternalServerError, Code: api.CodeInternalError, Message: "failed to check the clone directory", Cause: err}
	}
	if _, ok := checkouts.Checkout(relPath); ok {
		return cloneTargetPath{}, &api.Error{Status: http.StatusConflict, Code: api.CodeRepositoryPathConflict, Message: "repo already registered: " + relPath}
	}
	base := filepath.Base(relPath)
	for checkout := range checkouts.Checkouts() {
		if checkout.RelPath != "" && filepath.Base(checkout.RelPath) == base && checkout.RelPath != relPath {
			return cloneTargetPath{}, &api.Error{Status: http.StatusConflict, Code: api.CodeRepositoryPathConflict, Message: "repo basename conflicts with existing: " + checkout.RelPath}
		}
	}
	return cloneTargetPath{relPath: relPath, dir: dir}, nil
}

func repoListFromSnapshot(log *slog.Logger, snap iter.Seq[*repo.Checkout], repoStatus *ci.RepoStatusStore) *[]v1.Repo {
	var out []v1.Repo
	for checkout := range snap {
		out = append(out, repoDTO(log, checkout, repoStatus))
	}
	return &out
}

func repoDTO(log *slog.Logger, checkout *repo.Checkout, repoStatus *ci.RepoStatusStore) v1.Repo {
	var remote string
	var kind forge.Kind
	if checkout.Repository != nil {
		remote = checkout.Repository.Remote
		kind = checkout.Repository.ForgeKind
	}
	forgeKind, err := apiconv.RepoForge(kind)
	if err != nil {
		log.Error("convert repository forge", "repo", checkout.RelPath, "err", err)
	}
	dto := v1.Repo{
		Path:       checkout.RelPath,
		Branch:     checkout.BaseBranch,
		BaseBranch: v1.BranchInfo{Name: checkout.BaseBranch, Remote: checkout.BaseBranchRemote},
		RemoteURL:  git.RemoteToHTTPS(remote),
		Forge:      forgeKind,
	}
	if repoStatus != nil {
		if status, ok := repoStatus.StateFor(checkout.RelPath); ok {
			ciStatus, err := apiconv.CIStatus(status.Status)
			if err != nil {
				log.Error("convert repository CI status", "repo", checkout.RelPath, "err", err)
			} else {
				dto.CI = ciStatus
			}
			dto.CIChecks = make([]v1.ForgeCheck, 0, len(status.Checks))
			for i := range status.Checks {
				check, err := apiconv.ForgeCheck(&status.Checks[i])
				if err != nil {
					log.Error("convert repository CI check", "repo", checkout.RelPath, "err", err)
					continue
				}
				dto.CIChecks = append(dto.CIChecks, check)
			}
			if len(dto.CIChecks) == 0 {
				dto.CIChecks = nil
			}
		}
	}
	return dto
}

func (h *serverHandlers) getTailscaleKey(ctx context.Context, _ *api.EmptyReq) (*v1.TailscaleKeyResp, error) {
	if err := h.authorizeAdmin(ctx); err != nil {
		return nil, err
	}
	return h.tailscaleKey(ctx), nil
}

func (h *serverHandlers) setTailscaleKey(ctx context.Context, req *v1.SetTailscaleKeyReq) (*v1.TailscaleKeyResp, error) {
	if err := h.authorizeAdmin(ctx); err != nil {
		return nil, err
	}
	if err := h.tailscale.Save(ctx, strings.TrimSpace(req.APIKey)); err != nil {
		if errors.Is(err, tailscale.ErrUnusableKey) {
			return nil, &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: tailscale.ErrUnusableKey.Error(), Cause: err}
		}
		return nil, err
	}
	return h.tailscaleKey(ctx), nil
}

func (h *serverHandlers) removeTailscaleKey(ctx context.Context, _ *api.EmptyReq) (*v1.TailscaleKeyResp, error) {
	if err := h.authorizeAdmin(ctx); err != nil {
		return nil, err
	}
	if err := h.tailscale.Remove(ctx); err != nil {
		return nil, err
	}
	return h.tailscaleKey(ctx), nil
}

func (h *serverHandlers) setTailscaleTags(ctx context.Context, req *v1.SetTailscaleTagsReq) (*v1.TailscaleKeyResp, error) {
	if err := h.authorizeAdmin(ctx); err != nil {
		return nil, err
	}
	if err := h.tailscale.SaveTags(ctx, req.Tags); err != nil {
		if errors.Is(err, tailscale.ErrInvalidTags) {
			return nil, &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: tailscale.ErrInvalidTags.Error(), Cause: err}
		}
		return nil, err
	}
	return h.tailscaleKey(ctx), nil
}

func (h *serverHandlers) tailscaleKey(ctx context.Context) *v1.TailscaleKeyResp {
	st := h.tailscale.Status(ctx)
	resp := &v1.TailscaleKeyResp{
		Source:         v1.TailscaleKeySource(st.Source),
		KeyID:          st.KeyID,
		ExpiresAt:      apidto.FromTime(st.Expiry),
		AvailableUntil: apidto.FromTime(st.Until),
		ConfigKeyID:    st.ConfigKeyID,
		Tags:           st.Tags,
	}
	if st.Err != nil {
		resp.Error = st.Err.Error()
	}
	return resp
}

// authorizeAdmin admits a user who is an active administrator now, not merely
// when the session was issued. The auth-free local operator is an administrator.
func (h *serverHandlers) authorizeAdmin(ctx context.Context) error {
	p := requestPrincipalFromContext(ctx)
	if p.kind == principalUser {
		current, active := h.authStore.ActiveUser(p.user.ID)
		if active && current.AccountEpoch == p.user.AccountEpoch && current.Role.IsAdmin() {
			return nil
		}
	}
	return &api.Error{Status: http.StatusForbidden, Code: api.CodeForbidden, Message: "administrator authority required"}
}

// routes returns the handler for server configuration, preferences, and repo
// endpoints. Patterns are relative to the /api/caic/v1 version prefix, stripped
// at mount time. config and version are also registered publicly on the root
// mux (exempt from RequireUser); that exact-match registration takes precedence.
func (h *serverHandlers) routes() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /server/config", handle(h.getConfig))
	m.HandleFunc("GET /server/version", handle(h.getVersion))
	m.HandleFunc("GET /server/preferences", handle(h.getPreferences))
	m.HandleFunc("POST /server/preferences", handle(h.updatePreferences))
	m.HandleFunc("GET /server/harnesses", handle(h.listHarnesses))
	m.HandleFunc("POST /server/harnesses/{harness}/refresh", handle(h.refreshHarness))
	m.HandleFunc("GET /server/tailscale-key", handle(h.getTailscaleKey))
	m.HandleFunc("POST /server/tailscale-key", handle(h.setTailscaleKey))
	m.HandleFunc("POST /server/tailscale-key/remove", handle(h.removeTailscaleKey))
	m.HandleFunc("POST /server/tailscale-tags", handle(h.setTailscaleTags))
	m.HandleFunc("POST /server/runtimes/{runtime}/image/refresh", handle(h.startImageRefresh))
	m.HandleFunc("GET /server/runtimes/{runtime}/image/refresh", handle(h.getImageRefresh))
	m.HandleFunc("GET /server/caches", handle(h.listCaches))
	m.HandleFunc("GET /server/cache-sizes", handle(h.getCacheSizes))
	m.HandleFunc("GET /server/metrics", handle(h.getMetrics))
	m.HandleFunc("GET /server/system-stats", handle(h.getSystemStats))
	m.HandleFunc("GET /server/repos", handle(h.listRepos))
	m.HandleFunc("POST /server/repos", handle(h.cloneRepo))
	m.HandleFunc("POST /server/update", handle(h.triggerUpdate))
	m.HandleFunc("GET /server/repos/branches", h.handleListRepoBranches)
	return m
}

// discoveryRoutes returns the public server discovery endpoints, accessible
// before login for auth provider discovery and frontend bootstrap.
func (h *serverHandlers) discoveryRoutes() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /server-info/config", handle(h.getConfig))
	m.HandleFunc("GET /server-info/version", handle(h.getVersion))
	// Unmatched /server-info/ paths must not fall through to the SPA.
	m.Handle("/server-info/", http.NotFoundHandler())
	m.Handle("/server-info", http.NotFoundHandler())
	return m
}
