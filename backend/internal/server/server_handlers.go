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

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/auth"
	"github.com/caic-xyz/caic/backend/internal/ci"
	"github.com/caic-xyz/caic/backend/internal/forge"
	"github.com/caic-xyz/caic/backend/internal/forge/forgemgr"
	"github.com/caic-xyz/caic/backend/internal/forge/github"
	"github.com/caic-xyz/caic/backend/internal/preferences"
	"github.com/caic-xyz/caic/backend/internal/repo"
	caicruntime "github.com/caic-xyz/caic/backend/internal/runtime"
	"github.com/caic-xyz/caic/backend/internal/server/api"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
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
	update          *serverUpdate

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
}

func (h *serverHandlers) getConfig(ctx context.Context, _ *api.EmptyReq) (*v2.Config, error) {
	displayName, err := os.Hostname()
	if err != nil {
		h.log.WarnContext(ctx, "failed to get hostname", "err", err)
	}
	displayName, _, _ = strings.Cut(displayName, ".")
	cfg := &v2.Config{
		ImageConstraints:     v2.ImageUploadConstraints(),
		Version:              h.version,
		DisplayName:          displayName,
		USBAvailable:         runtime.GOOS == "linux",
		DisplayAvailable:     true,
		SudoAvailable:        true,
		GitHubTokenAvailable: h.forgeMgr.GitHubToken() != "" || h.githubOAuth != nil,
		GitHubAppEnabled:     h.forgeMgr.GitHubApp() != nil,
		MCPOAuthAvailable:    h.mcpOAuthAvailable,
	}
	if until, err := h.tailscale.Until(ctx); err == nil {
		cfg.TailscaleAvailable = true
		cfg.TailscaleAvailableUntil = apidto.FromTime(until)
	}
	cfg.AuthProviders = h.authProviders()
	cfg.Runtimes = make([]v2.RuntimeInfo, len(h.runtimes.Runtimes))
	for i, rt := range h.runtimes.Runtimes {
		cfg.Runtimes[i] = v2.RuntimeInfo{Name: string(rt.Name())}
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
func (h *serverHandlers) getVersion(ctx context.Context, _ *api.EmptyReq) (*v2.VersionResp, error) {
	resp := &v2.VersionResp{Current: h.version}
	if h.updater == nil {
		// Embedded and fake hosts do not update themselves.
		return resp, nil
	}
	if h.forgeMgr.GitHubToken() == "" {
		resp.CheckError = "the server needs a GitHub token"
		return resp, nil
	}
	resp.AutoUpdateOn = autoupdate.IsStable(autoupdate.Version())
	latest, err := h.updater.Latest(ctx)
	if err != nil {
		resp.CheckError = err.Error()
	} else {
		resp.Latest = latest
		resp.UpdateAvail = autoupdate.IsNewer(latest, h.version)
	}
	return resp, nil
}

// triggerUpdate checks for a newer release and starts installing it in the
// background; the task-list event stream reports the outcome. A second request joins an
// installation that is running or waits for its restart.
func (h *serverHandlers) triggerUpdate(ctx context.Context, _ *api.EmptyReq) (*v2.UpdateResp, error) {
	if err := authorizeAdmin(ctx, h.authStore); err != nil {
		return nil, err
	}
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
		return &v2.UpdateResp{Status: "already_up_to_date"}, nil
	}
	if h.update.start() {
		h.log.InfoContext(ctx, "update triggered by user", "current", current, "latest", latest)
		h.workers.Go(h.installUpdate)
	}
	return &v2.UpdateResp{Status: "started"}, nil
}

// installUpdate installs the latest release, publishes the outcome, and
// requests a restart once a new executable is in place.
func (h *serverHandlers) installUpdate() {
	version, err := h.updater.Update(h.serverCtx)
	if err != nil {
		h.log.WarnContext(h.serverCtx, "background update failed", "err", err)
	}
	st := v2.UpdateStatus{State: v2.UpdateIdle}
	if version != "" {
		// An error after the commit does not undo the installation.
		st.State = v2.UpdateInstalled
	} else if err != nil {
		st.State = v2.UpdateFailed
		st.Error = err.Error()
	}
	h.update.finish(st)
	if version != "" {
		h.updateInstalled()
	}
}

func (h *serverHandlers) getPreferences(ctx context.Context, _ *api.EmptyReq) (*v2.PreferencesResp, error) {
	prefs := h.prefs.Get(userIDFromCtx(ctx))
	recent := prefs.RecentRepos(time.Now())
	repoPrefs := make([]v2.RepoPrefsResp, len(recent))
	for i, r := range recent {
		repoPrefs[i] = v2.RepoPrefsResp{
			Path:           r.Path,
			BaseBranch:     r.BaseBranch,
			Harness:        r.Harness,
			RequestedModel: r.Model,
		}
	}
	cacheMappings := make([]v2.CacheMappingResp, len(prefs.Settings.CacheMappings))
	for i, m := range prefs.Settings.CacheMappings {
		target, err := md.ResolveMountTarget(m.HostPath, m.ContainerPath)
		effectivePath := ""
		if err != nil {
			h.log.ErrorContext(ctx, "stored cache mapping is invalid", "index", i, "err", err)
		} else {
			effectivePath = md.ResolveContainerPath(target)
		}
		cacheMappings[i] = v2.CacheMappingResp{
			HostPath:              m.HostPath,
			ContainerPath:         m.ContainerPath,
			ResolvedContainerPath: effectivePath,
			Enabled:               m.Enabled,
		}
	}
	customMounts := make([]v2.MountMappingResp, len(prefs.Settings.CustomMounts))
	for i, m := range prefs.Settings.CustomMounts {
		target, err := md.ResolveMountTarget(m.HostPath, m.ContainerPath)
		effectivePath := ""
		if err != nil {
			h.log.ErrorContext(ctx, "stored custom mount is invalid", "index", i, "err", err)
		} else {
			effectivePath = md.ResolveContainerPath(target)
		}
		customMounts[i] = v2.MountMappingResp{
			HostPath:              m.HostPath,
			ContainerPath:         m.ContainerPath,
			ResolvedContainerPath: effectivePath,
			Enabled:               m.Enabled,
			ReadOnly:              m.ReadOnly,
		}
	}
	runtimeSettings := make(map[string]v2.RuntimeSettings, len(prefs.Settings.RuntimeSettings))
	for name, settings := range prefs.Settings.RuntimeSettings {
		runtimeSettings[name] = v2.RuntimeSettings{
			ContainerPlatform: v2.Platform(settings.ContainerPlatform),
			MaxCPUs:           settings.MaxCPUs,
		}
	}
	return &v2.PreferencesResp{
		Repositories: repoPrefs,
		Harness:      prefs.Harness,
		Models:       prefs.Models,
		Efforts:      map[string]map[string]string(prefs.Efforts),
		Settings: v2.UserSettings{
			AutoFixOnCIFailure: prefs.Settings.AutoFixOnCIFailure,
			AutoFixOnPROpen:    prefs.Settings.AutoFixOnPROpen,
			BaseImage:          prefs.Settings.BaseImage,
			Harnesses: v2.HarnessSettings{
				Claude:   v2.ClaudeSettings{AutoCompactTokenLimit: prefs.Settings.Harnesses.Claude.AutoCompactTokenLimit},
				Codex:    v2.CodexSettings{AutoCompactTokenLimit: prefs.Settings.Harnesses.Codex.AutoCompactTokenLimit},
				Pi:       v2.PiSettings{ReserveTokens: prefs.Settings.Harnesses.Pi.ReserveTokens, KeepRecentTokens: prefs.Settings.Harnesses.Pi.KeepRecentTokens},
				OpenCode: v2.OpenCodeSettings{BufferTokens: prefs.Settings.Harnesses.OpenCode.BufferTokens, KeepRecentTokens: prefs.Settings.Harnesses.OpenCode.KeepRecentTokens},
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

func (h *serverHandlers) updatePreferences(ctx context.Context, req *v2.UpdatePreferencesReq) (*v2.PreferencesResp, error) {
	if err := validatePreferenceSettings(&req.Settings); err != nil {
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

// invalidMount reports the entry at index of the mount list setting whose host
// or container path md refuses.
func invalidMount(setting string, index int, err error) *api.Error {
	return &api.Error{
		Status:  http.StatusBadRequest,
		Code:    api.CodeInvalidMount,
		Message: fmt.Sprintf("%s[%d]: %s", setting, index, err),
		Details: map[string]any{"setting": setting, "index": index},
	}
}

// validatePreferenceSettings verifies settings whose valid values a domain package owns.
func validatePreferenceSettings(settings *v2.UserSettings) error {
	if err := preferences.ValidatePurgeDelay(settings.PurgeDelay.AsDuration()); err != nil {
		return &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: err.Error()}
	}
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
	wellKnown := md.WellKnownCaches()
	for name := range settings.WellKnownCaches {
		if !slices.ContainsFunc(wellKnown, func(c md.WellKnownCache) bool { return c.Name == name }) {
			return &api.Error{Status: http.StatusBadRequest, Code: api.CodeUnknownCache, Message: "unknown cache: " + name}
		}
	}
	for i, m := range settings.CacheMappings {
		if _, err := md.ResolveMountTarget(m.HostPath, m.ContainerPath); err != nil {
			return invalidMount("cacheMappings", i, err)
		}
	}
	for i, m := range settings.CustomMounts {
		if _, err := md.ResolveMountTarget(m.HostPath, m.ContainerPath); err != nil {
			return invalidMount("customMounts", i, err)
		}
	}
	return nil
}

func harnessSettingsFromAPI(settings v2.HarnessSettings) preferences.HarnessSettings {
	return preferences.HarnessSettings{
		Claude:   preferences.ClaudeSettings{AutoCompactTokenLimit: settings.Claude.AutoCompactTokenLimit},
		Codex:    preferences.CodexSettings{AutoCompactTokenLimit: settings.Codex.AutoCompactTokenLimit},
		Pi:       preferences.PiSettings{ReserveTokens: settings.Pi.ReserveTokens, KeepRecentTokens: settings.Pi.KeepRecentTokens},
		OpenCode: preferences.OpenCodeSettings{BufferTokens: settings.OpenCode.BufferTokens, KeepRecentTokens: settings.OpenCode.KeepRecentTokens},
	}
}

func runtimeSettingsFromAPI(settings map[string]v2.RuntimeSettings) map[string]preferences.RuntimeSettings {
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

func (h *serverHandlers) listHarnesses(_ context.Context, _ *api.EmptyReq) (*[]v2.HarnessInfo, error) {
	backends := h.taskMgr.Backends
	out := make([]v2.HarnessInfo, 0, len(backends))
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
		models := make([]v2.Model, 0, len(inventory.Models))
		for _, model := range inventory.Models {
			models = append(models, v2.Model{
				ID:            model.ID,
				EffortOptions: nonNilSlice(model.EffortOptions),
			})
		}
		out = append(out, v2.HarnessInfo{
			Name:                 name,
			Models:               models,
			SupportsImages:       b.SupportsImages(),
			SupportsCompact:      b.SupportsCompact(),
			SupportsModelRefresh: supportsModelRefresh,
			QuotaGroup:           quotaGroup,
		})
	}
	slices.SortFunc(out, func(a, b v2.HarnessInfo) int {
		return strings.Compare(string(a.Name), string(b.Name))
	})
	return &out, nil
}

// refreshHarness bypasses one model cache, then returns that harness inventory.
func (h *serverHandlers) refreshHarness(ctx context.Context, req *v2.RefreshHarnessReq) (*v2.HarnessInfo, error) {
	agentHarness, err := apiconv.AgentHarness(req.Harness)
	if err != nil {
		return nil, &api.Error{Status: http.StatusBadRequest, Code: api.CodeUnknownHarness, Message: err.Error()}
	}
	if h.harnessModels == nil {
		return nil, &api.Error{Status: http.StatusServiceUnavailable, Code: api.CodeFeatureUnavailable, Message: "model refresh is unavailable"}
	}
	if err := h.harnessModels.Refresh(ctx, agentHarness); err != nil {
		return nil, &api.Error{Status: http.StatusBadGateway, Code: api.CodeModelRefreshFailed, Message: fmt.Sprintf("failed to refresh the %s models", agentHarness), Cause: err}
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

func (h *serverHandlers) startImageRefresh(ctx context.Context, req *v2.ImageRefreshReq) (*v2.ImageRefreshStatus, error) {
	if h.imageRefresh == nil {
		return nil, &api.Error{Status: http.StatusServiceUnavailable, Code: api.CodeFeatureUnavailable, Message: "image refresh is unavailable"}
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

func (h *serverHandlers) getImageRefresh(ctx context.Context, req *v2.ImageRefreshReq) (*v2.ImageRefreshStatus, error) {
	if h.imageRefresh == nil {
		return &v2.ImageRefreshStatus{State: v2.ImageRefreshIdle}, nil
	}
	status, err := h.imageRefresh.Status(userIDFromCtx(ctx), req.Runtime)
	if err != nil {
		return nil, &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: err.Error()}
	}
	if status.State == "" {
		status.State = v2.ImageRefreshIdle
	}
	return &status, nil
}

func nonNilSlice[T any](values []T) []T {
	if values == nil {
		return []T{}
	}
	return values
}

func (h *serverHandlers) listCaches(_ context.Context, _ *api.EmptyReq) (*v2.WellKnownCachesResp, error) {
	harnessMounts := make([]string, 0, len(md.HarnessMounts))
	for _, hp := range md.HarnessMounts {
		for _, p := range hp.HomePaths {
			harnessMounts = append(harnessMounts, "~/"+p)
		}
	}
	slices.Sort(harnessMounts)
	harnessMounts = slices.Compact(harnessMounts)

	caches := md.WellKnownCaches()
	wellKnown := make([]v2.WellKnownCache, len(caches))
	for i := range caches {
		c := &caches[i]
		wellKnown[i] = v2.WellKnownCache{Name: c.Name, Description: c.Description, Mounts: c.ContainerPaths()}
	}

	return &v2.WellKnownCachesResp{
		HarnessMounts: harnessMounts,
		WellKnown:     wellKnown,
	}, nil
}

func (h *serverHandlers) getCacheSizes(_ context.Context, _ *api.EmptyReq) (*v2.CacheSizesResp, error) {
	return &v2.CacheSizesResp{WellKnown: h.caches.Sizes()}, nil
}

func (h *serverHandlers) getSystemStats(_ context.Context, _ *api.EmptyReq) (*v2.SystemStatsResp, error) {
	snapshot := h.systemStats.snapshot()
	return &snapshot, nil
}

func (h *serverHandlers) getMetrics(_ context.Context, _ *api.EmptyReq) (*v2.MetricsResp, error) {
	series := h.metrics.Snapshot()
	out := make([]v2.MetricSeries, 0, len(series))
	for i := range series {
		s := &series[i]
		out = append(out, v2.MetricSeries{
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
	return &v2.MetricsResp{
		Since: apidto.FromTime(h.metrics.Since),
		Resource: v2.MetricResource{
			ServiceName:    h.metrics.Resource.ServiceName,
			ServiceVersion: h.metrics.Resource.ServiceVersion,
			Host:           h.metrics.Resource.Host,
		},
		Series: out,
	}, nil
}

func (h *serverHandlers) listRepos(_ context.Context, _ *api.EmptyReq) (*[]v2.Repo, error) {
	return repoListFromSnapshot(h.log, h.checkouts.Checkouts(), h.repoStatus), nil
}

func (h *serverHandlers) handleListRepoBranches(w http.ResponseWriter, r *http.Request) {
	if !negotiateContent(w, r, nil, apidto.MediaTypeJSON) {
		return
	}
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
	branches := make([]v2.BranchInfo, 0, len(localPairs))
	adoptable, err := info.AdoptableBranches(ctx, h.log)
	if err != nil {
		h.log.WarnContext(ctx, "inspect adoptable branches failed", "repo", repoPath, "err", err)
	}
	for _, p := range localPairs {
		seen[p[0]] = struct{}{}
		action := v2.BranchActionBranchOff
		if slices.Contains(adoptable, p[0]) && !h.taskMgr.BranchAssociated(repoPath, p[0]) {
			action = v2.BranchActionAdopt
		}
		branches = append(branches, v2.BranchInfo{Name: p[0], Action: action})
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
				branches = append(branches, v2.BranchInfo{Name: p[0], Remote: remote, Action: v2.BranchActionBranchOff})
			}
		}
	}
	writeJSONResponse(r.Context(), w, &v2.RepoBranchesResp{Branches: branches}, nil)
}

func (h *serverHandlers) cloneRepo(ctx context.Context, req *v2.CloneRepoReq) (*v2.Repo, error) {
	target, err := cloneTarget(h.checkoutRoot, req.URL, req.Path, h.checkouts)
	if err != nil {
		return nil, err
	}
	info, err := h.checkouts.Clone(ctx, h.log.With("repo", target.relPath), req.URL, target.dir, req.Depth)
	if err != nil {
		e := &api.Error{Status: http.StatusBadGateway, Code: api.CodeRemoteFailed, Message: "failed to clone the repository", Cause: err}
		if failed, ok := errors.AsType[*repo.RemoteError](err); ok {
			switch failed.Failure {
			case repo.RemoteAccessDenied:
				e.Code = api.CodeRemoteAccessDenied
			case repo.RemoteEmpty:
				e.Status, e.Code = http.StatusUnprocessableEntity, api.CodeRepositoryEmpty
			case repo.RemoteHostKey:
				e.Code = api.CodeRemoteHostKeyUnknown
			case repo.RemoteUnreachable:
				e.Code = api.CodeRemoteUnreachable
			}
		}
		return nil, e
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
	return &v2.Repo{
		Path:       info.RelPath,
		Branch:     info.BaseBranch,
		BaseBranch: v2.BranchInfo{Name: info.BaseBranch, Remote: info.BaseBranchRemote},
		RemoteURL:  git.RemoteToHTTPS(remote),
		Forge:      forgeKind,
	}, nil
}

// gitHubLoginRejected reports a token that GitHub no longer accepts. It is not
// a 401, which tells the client that the caic session ended.
func gitHubLoginRejected(err error) *api.Error {
	return &api.Error{Status: http.StatusForbidden, Code: api.CodeForgeLoginRejected, Message: "GitHub rejected the token of this sign-in", Cause: err}
}

// listGitHubOrgs lists the organizations that createGitHubRepo accepts as the
// owner for the request's user.
func (h *serverHandlers) listGitHubOrgs(ctx context.Context, _ *api.EmptyReq) (*v2.GitHubOrgsResp, error) {
	client, ok := h.forgeMgr.GitHubUserClient(ctx)
	if !ok {
		return nil, &api.Error{Status: http.StatusConflict, Code: api.CodeForgeNotConfigured, Message: "sign in with GitHub to list organizations"}
	}
	orgs, err := client.ListRepoOrgs(ctx)
	switch {
	case errors.Is(err, github.ErrTokenRejected):
		return nil, gitHubLoginRejected(err)
	case errors.Is(err, github.ErrScopeMissing):
		return nil, &api.Error{Status: http.StatusForbidden, Code: api.CodeForgeScopeMissing, Message: "this sign-in was granted without read:org", Cause: err}
	case err != nil:
		return nil, &api.Error{Status: http.StatusBadGateway, Code: api.CodeRemoteFailed, Message: "failed to list the GitHub organizations", Cause: err}
	}
	slices.SortFunc(orgs, func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) })
	return &v2.GitHubOrgsResp{Orgs: orgs}, nil
}

// createGitHubRepo creates a repository in the GitHub account of the request's
// user, or in an organization. Cloning is a separate call, so a failed clone can
// be retried after the repository exists.
func (h *serverHandlers) createGitHubRepo(ctx context.Context, req *v2.CreateGitHubRepoReq) (*v2.CreateGitHubRepoResp, error) {
	client, ok := h.forgeMgr.GitHubUserClient(ctx)
	if !ok {
		return nil, &api.Error{Status: http.StatusConflict, Code: api.CodeForgeNotConfigured, Message: "sign in with GitHub to create a repository"}
	}
	// Refuse a name that cannot be cloned before GitHub holds the repository.
	if _, err := cloneTarget(h.checkoutRoot, req.Name, "", h.checkouts); err != nil {
		return nil, err
	}
	created, err := client.CreateRepo(ctx, req.Owner, req.Name, req.Description, req.Visibility == v2.RepoVisibilityPrivate)
	if err != nil {
		if rejected, ok := errors.AsType[*forge.RejectedError](err); ok {
			return nil, &api.Error{Status: http.StatusUnprocessableEntity, Code: api.CodeRepositoryRejected, Message: "GitHub rejected the repository", Details: map[string]any{"reason": rejected.Reason}, Cause: err}
		}
		if errors.Is(err, github.ErrTokenRejected) {
			return nil, gitHubLoginRejected(err)
		}
		return nil, &api.Error{Status: http.StatusBadGateway, Code: api.CodeRemoteFailed, Message: "failed to create the GitHub repository", Cause: err}
	}
	url := created.HTTPSURL
	if h.checkouts.UsesSSH(forge.KindGitHub) {
		url = created.SSHURL
	}
	h.log.InfoContext(ctx, "created GitHub repo", "url", url, "visibility", req.Visibility)
	return &v2.CreateGitHubRepoResp{URL: url}, nil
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

func repoListFromSnapshot(log *slog.Logger, snap iter.Seq[*repo.Checkout], repoStatus *ci.RepoStatusStore) *[]v2.Repo {
	var out []v2.Repo
	for checkout := range snap {
		out = append(out, repoDTO(log, checkout, repoStatus))
	}
	return &out
}

func repoDTO(log *slog.Logger, checkout *repo.Checkout, repoStatus *ci.RepoStatusStore) v2.Repo {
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
	dto := v2.Repo{
		Path:       checkout.RelPath,
		Branch:     checkout.BaseBranch,
		BaseBranch: v2.BranchInfo{Name: checkout.BaseBranch, Remote: checkout.BaseBranchRemote},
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
			dto.CIChecks = make([]v2.ForgeCheck, 0, len(status.Checks))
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

func (h *serverHandlers) getTailscaleKey(ctx context.Context, _ *api.EmptyReq) (*v2.TailscaleKeyResp, error) {
	if err := authorizeAdmin(ctx, h.authStore); err != nil {
		return nil, err
	}
	return h.tailscaleKey(ctx), nil
}

func (h *serverHandlers) setTailscaleKey(ctx context.Context, req *v2.SetTailscaleKeyReq) (*v2.TailscaleKeyResp, error) {
	if err := authorizeAdmin(ctx, h.authStore); err != nil {
		return nil, err
	}
	if err := h.tailscale.Save(ctx, strings.TrimSpace(req.APIKey)); err != nil {
		if errors.Is(err, tailscale.ErrUnusableKey) {
			return nil, &api.Error{Status: http.StatusBadRequest, Code: api.CodeTailscaleKeyRejected, Message: tailscale.ErrUnusableKey.Error(), Cause: err}
		}
		return nil, err
	}
	return h.tailscaleKey(ctx), nil
}

func (h *serverHandlers) removeTailscaleKey(ctx context.Context, _ *api.EmptyReq) (*v2.TailscaleKeyResp, error) {
	if err := authorizeAdmin(ctx, h.authStore); err != nil {
		return nil, err
	}
	if err := h.tailscale.Remove(ctx); err != nil {
		return nil, err
	}
	return h.tailscaleKey(ctx), nil
}

func (h *serverHandlers) setTailscaleTags(ctx context.Context, req *v2.SetTailscaleTagsReq) (*v2.TailscaleKeyResp, error) {
	if err := authorizeAdmin(ctx, h.authStore); err != nil {
		return nil, err
	}
	if err := h.tailscale.SaveTags(ctx, req.Tags); err != nil {
		if errors.Is(err, tailscale.ErrInvalidTags) {
			return nil, &api.Error{Status: http.StatusBadRequest, Code: api.CodeInvalidTailscaleTags, Message: err.Error(), Cause: err}
		}
		return nil, err
	}
	return h.tailscaleKey(ctx), nil
}

func (h *serverHandlers) tailscaleKey(ctx context.Context) *v2.TailscaleKeyResp {
	st := h.tailscale.Status(ctx)
	resp := &v2.TailscaleKeyResp{
		Source:         v2.TailscaleKeySource(st.Source),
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
func authorizeAdmin(ctx context.Context, store *auth.Store) error {
	p := requestPrincipalFromContext(ctx)
	if p.kind == principalUser {
		current, active := store.ActiveUser(p.user.ID)
		if active && current.AccountEpoch == p.user.AccountEpoch && current.Role.IsAdmin() {
			return nil
		}
	}
	return &api.Error{Status: http.StatusForbidden, Code: api.CodeForbidden, Message: "administrator authority required"}
}

// adminRoute checks authority before the typed handler can inspect media headers.
func (h *serverHandlers) adminRoute(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := authorizeAdmin(r.Context(), h.authStore); err != nil {
			writeError(r.Context(), w, err)
			return
		}
		next(w, r)
	}
}

// routes returns the handler for server configuration, preferences, and repo
// endpoints. Patterns are relative to the API version prefix, stripped at mount
// time. discoveryRoutes serves config publicly, exempt from RequireUser.
func (h *serverHandlers) routes() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /server/config", handle(h.getConfig))
	m.HandleFunc("GET /server/version", handle(h.getVersion))
	m.HandleFunc("GET /server/preferences", handle(h.getPreferences))
	m.HandleFunc("POST /server/preferences", handle(h.updatePreferences))
	m.HandleFunc("GET /server/harnesses", handle(h.listHarnesses))
	m.HandleFunc("POST /server/harnesses/{harness}/refresh", handle(h.refreshHarness))
	m.HandleFunc("GET /server/tailscale-key", h.adminRoute(handle(h.getTailscaleKey)))
	m.HandleFunc("POST /server/tailscale-key", h.adminRoute(handle(h.setTailscaleKey)))
	m.HandleFunc("POST /server/tailscale-key/remove", h.adminRoute(handle(h.removeTailscaleKey)))
	m.HandleFunc("POST /server/tailscale-tags", h.adminRoute(handle(h.setTailscaleTags)))
	m.HandleFunc("POST /server/runtimes/{runtime}/image/refresh", handle(h.startImageRefresh))
	m.HandleFunc("GET /server/runtimes/{runtime}/image/refresh", handle(h.getImageRefresh))
	m.HandleFunc("GET /server/caches", handle(h.listCaches))
	m.HandleFunc("GET /server/cache-sizes", handle(h.getCacheSizes))
	m.HandleFunc("GET /server/metrics", handle(h.getMetrics))
	m.HandleFunc("GET /server/system-stats", handle(h.getSystemStats))
	m.HandleFunc("GET /server/repos", handle(h.listRepos))
	m.HandleFunc("POST /server/repos", handle(h.cloneRepo))
	m.HandleFunc("POST /server/repos/github", handle(h.createGitHubRepo))
	m.HandleFunc("GET /server/repos/github/orgs", handle(h.listGitHubOrgs))
	m.HandleFunc("POST /server/update", handle(h.triggerUpdate))
	m.HandleFunc("GET /server/repos/branches", h.handleListRepoBranches)
	return m
}

// discoveryRoutes returns the public server discovery endpoint, accessible
// before login for auth provider discovery and frontend bootstrap.
func (h *serverHandlers) discoveryRoutes() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /server-info/config", handleJSON(h.getConfig, false))
	// Unmatched /server-info/ paths must not fall through to the SPA.
	m.Handle("/server-info/", http.NotFoundHandler())
	m.Handle("/server-info", http.NotFoundHandler())
	return m
}
