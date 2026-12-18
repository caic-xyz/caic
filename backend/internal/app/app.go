// Package app assembles the caic backend application.
package app

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime/trace"
	"strings"
	"sync"
	"time"

	"github.com/gomodedev/gomode/autoupdate"
	"github.com/gomodedev/gomode/httpserver"

	taskhistory "github.com/caic-xyz/caic/backend/internal/task/history"

	"github.com/caic-xyz/md"
	"github.com/caic-xyz/md/containers"
	"github.com/caic-xyz/md/git"
	"github.com/gomodedev/gomode/oauth/oauthclient"
	"github.com/gomodedev/gomode/voicegateway/voicertc"
	"github.com/maruel/genai"
	"golang.org/x/sync/errgroup"

	"github.com/caic-xyz/caic/backend/internal/agent/backends"
	"github.com/caic-xyz/caic/backend/internal/auth"
	"github.com/caic-xyz/caic/backend/internal/bot"
	"github.com/caic-xyz/caic/backend/internal/ci"
	"github.com/caic-xyz/caic/backend/internal/forge/forgecache"
	"github.com/caic-xyz/caic/backend/internal/forge/forgemgr"
	"github.com/caic-xyz/caic/backend/internal/forge/github"
	"github.com/caic-xyz/caic/backend/internal/preferences"
	"github.com/caic-xyz/caic/backend/internal/repo"
	"github.com/caic-xyz/caic/backend/internal/runtime"
	"github.com/caic-xyz/caic/backend/internal/runtime/mdruntime"
	"github.com/caic-xyz/caic/backend/internal/server"
	"github.com/caic-xyz/caic/backend/internal/tailscale"
	"github.com/caic-xyz/caic/backend/internal/task/taskmgr"
	"github.com/caic-xyz/caic/backend/internal/taskslog"
	"github.com/caic-xyz/caic/backend/internal/usage"
	"github.com/caic-xyz/caic/backend/internal/usagedb"
	usagedbv1 "github.com/caic-xyz/caic/backend/internal/usagedb/data/v1"
	"github.com/caic-xyz/caic/metrics"
	"github.com/caic-xyz/caic/metricsdb"
)

const repoDiscoveryDepth = 3

// App owns the caic backend application lifetime.
type App struct {
	Server *server.Router

	voiceBridge     *voicertc.Bridge
	backgroundTasks []backgroundTask
	metricsLog      *metricsdb.Log
	taskMgr         *taskmgr.Manager
	resourceClosers []io.Closer
	ciService       *ci.Service
	botService      *bot.Bot
}

// New creates the caic backend server application.
func New(ctx context.Context, log *slog.Logger, rootDir string, cfg *server.Config) (_ *App, retErr error) {
	if log == nil {
		return nil, errors.New("logger is required")
	}
	appLog := log.With("cmp", "app")
	version := cfg.Version
	if version == "" {
		version = strings.TrimPrefix(autoupdate.Version(), "v")
	}
	if cfg.Dirs.ConfigDir == "" {
		return nil, errors.New("ConfigDir is required")
	}
	if cfg.Dirs.CacheDir == "" {
		return nil, errors.New("CacheDir is required")
	}
	if err := os.MkdirAll(cfg.Dirs.ConfigDir, 0o700); err != nil {
		return nil, fmt.Errorf("create config directory: %w", err)
	}
	if err := os.MkdirAll(cfg.Dirs.CacheDir, 0o700); err != nil {
		return nil, fmt.Errorf("create cache directory: %w", err)
	}
	agentBackends := backends.Default(cfg.Dirs.CacheDir, cfg.Agent.HarnessEnv)
	if cfg.Agent.Backends != nil {
		agentBackends = cfg.Agent.Backends
	}
	logStore := taskhistory.NewStore(log, taskslog.NewStore(filepath.Join(cfg.Dirs.CacheDir, "tasks")), agentBackends)
	if err := cleanupLegacyReplayArtifacts(logStore.Journal.LogDir); err != nil {
		return nil, fmt.Errorf("remove legacy replay artifacts: %w", err)
	}
	var resourceClosers []io.Closer
	keepResources := false
	defer func() {
		if !keepResources {
			for _, c := range resourceClosers {
				retErr = errors.Join(retErr, c.Close())
			}
		}
	}()
	sshControl, err := runtime.NewSSHControl(ctx, appLog)
	if err != nil {
		return nil, fmt.Errorf("prepare SSH control directory: %w", err)
	}
	resourceClosers = append(resourceClosers, sshControl)
	usageRollup, err := usagedb.New(ctx, usagedb.Config{
		Log: log.With("cmp", "usagedb"),
		Dir: filepath.Join(cfg.Dirs.CacheDir, "usagedb"),
	})
	if err != nil {
		return nil, fmt.Errorf("open usage rollup: %w", err)
	}
	absRoot, err := filepath.Abs(rootDir)
	if err != nil {
		return nil, err
	}

	ctx, startTask := trace.NewTask(ctx, "server.startup")
	defer startTask.End()

	host, err := os.Hostname()
	if err != nil {
		appLog.Warn("hostname unavailable for metrics resource", "err", err)
	}
	resource := metrics.Resource{
		ServiceName:    "caic",
		ServiceVersion: version,
		Host:           host,
	}
	metricsStore := metrics.NewStore(resource)
	metricsLog, err := metricsdb.NewLog(appLog, filepath.Join(cfg.Dirs.CacheDir, "metricsdb"), resource)
	if err != nil {
		return nil, fmt.Errorf("open metrics log: %w", err)
	}
	if err := metricsLog.Restore(ctx, metricsStore); err != nil {
		appLog.WarnContext(ctx, "restore metrics history", "err", err)
	}
	metricsRec, err := metrics.Multi(metricsStore, metricsLog)
	if err != nil {
		return nil, fmt.Errorf("compose metrics recorders: %w", err)
	}
	runtimes, mdRuntimes, err := initRuntimeSystem(ctx, appLog, cfg, metricsRec, sshControl.ControlPath())
	if err != nil {
		return nil, err
	}

	repoCh := make(chan repoDiscoveryResult, 1)
	discoveryCtx, cancelDiscovery := context.WithCancel(ctx)
	discovery, discoveryCtx := errgroup.WithContext(discoveryCtx)
	defer func() {
		cancelDiscovery()
		_ = discovery.Wait()
	}()
	discovery.Go(func() error {
		defer trace.StartRegion(discoveryCtx, "discover-repos").End()
		paths, err := git.DiscoverCheckouts(rootDir, repoDiscoveryDepth)
		repoCh <- repoDiscoveryResult{paths, err}
		return nil
	})
	settingsPath := filepath.Join(cfg.Dirs.ConfigDir, "settings.json")
	settings, err := loadSettings(appLog, settingsPath)
	if err != nil {
		return nil, fmt.Errorf("load settings: %w", err)
	}
	tailscaleCred := tailscale.NewCredential(ctx, appLog.With("cmp", "tailscale"), &tailscaleKeyStore{path: settingsPath, s: *settings}, settings.TailscaleAPIKey, cfg.Runtime.TailscaleAPIKey, settings.TailscaleTags)
	for i := range mdRuntimes {
		mdRuntimes[i].backend.Tailscale = tailscaleCred
	}
	// Read the token's expiry while startup continues; it logs the outcome.
	discovery.Go(func() error {
		_, _ = tailscaleCred.Until(discoveryCtx)
		return nil
	})
	sessionSecret, err := hex.DecodeString(settings.SessionSecret)
	if err != nil {
		return nil, fmt.Errorf("decode session secret: %w", err)
	}
	trustedProxies, err := cfg.Auth.TrustedProxyPrefixes()
	if err != nil {
		return nil, err
	}

	var hostPolicy *httpserver.HostPolicy
	var oauthIssuer string
	isAuto := strings.EqualFold(cfg.Auth.ExternalURL, "auto")
	if isAuto {
		hostPolicy, err = httpserver.NewHostPolicy(httpserver.HostPolicyOptions{AllowLocal: true})
	} else if cfg.Auth.ExternalURL != "" {
		hostPolicy, err = httpserver.NewHostPolicy(httpserver.HostPolicyOptions{ExternalURL: cfg.Auth.ExternalURL, AllowLocal: true})
		oauthIssuer = cfg.Auth.ExternalURL
	}

	if err != nil {
		return nil, fmt.Errorf("host policy: %w", err)
	}

	appLog.InfoContext(ctx, "github", "pat", auth.MaskedToken(cfg.GitHub.Token), "oauth", auth.MaskedToken(cfg.GitHub.OAuthClientID))
	appLog.InfoContext(ctx, "gitlab", "pat", auth.MaskedToken(cfg.GitLab.Token), "oauth", auth.MaskedToken(cfg.GitLab.OAuthClientID))
	appLog.InfoContext(ctx, "google", "oauth", auth.MaskedToken(cfg.Google.OAuthClientID))

	// Without OAuth, every request acts as the auth-free local operator and no
	// account file is read or written.
	authStore := auth.NewLocalStore()
	var githubOAuth *oauthclient.ProviderConfig
	var gitlabOAuth *oauthclient.ProviderConfig
	var googleOAuth *oauthclient.ProviderConfig
	oauthConfigured := cfg.GitHub.OAuthClientID != "" || cfg.GitLab.OAuthClientID != "" || cfg.Google.OAuthClientID != ""
	if oauthConfigured {
		store, err := auth.Open(filepath.Join(cfg.Dirs.ConfigDir, "users.json"), cfg.Auth.SuperAdmin)
		if err != nil {
			return nil, fmt.Errorf("open users store: %w", err)
		}
		authStore = store
		if cfg.GitHub.OAuthClientID != "" && cfg.GitHub.OAuthClientSecret != "" {
			githubOAuth = oauthclient.NewGitHubConfig(
				cfg.GitHub.OAuthClientID, cfg.GitHub.OAuthClientSecret,
				func(r *http.Request) string {
					u := hostPolicy.ExternalURL()
					if u == "" {
						return ""
					}
					return u + "/auth/github/callback"
				},
			)
		}
		if cfg.GitLab.OAuthClientID != "" && cfg.GitLab.OAuthClientSecret != "" {
			gitlabOAuth = oauthclient.NewGitLabConfig(
				cfg.GitLab.OAuthClientID, cfg.GitLab.OAuthClientSecret, cfg.GitLab.URL,
				func(r *http.Request) string {
					u := hostPolicy.ExternalURL()
					if u == "" {
						return ""
					}
					return u + "/auth/gitlab/callback"
				},
			)
		}
		if cfg.Google.OAuthClientID != "" && cfg.Google.OAuthClientSecret != "" {
			googleOAuth = oauthclient.NewGoogleConfig(
				cfg.Google.OAuthClientID, cfg.Google.OAuthClientSecret,
				func(r *http.Request) string {
					u := hostPolicy.ExternalURL()
					if u == "" {
						return ""
					}
					return u + "/auth/google/callback"
				},
			)
		}
	}

	prefsStore, err := preferences.Open(filepath.Join(cfg.Dirs.ConfigDir, "preferences.json"))
	if err != nil {
		return nil, fmt.Errorf("open preferences: %w", err)
	}

	cache, err := forgecache.Open(filepath.Join(cfg.Dirs.CacheDir, "ci_results.json"))
	if err != nil {
		appLog.WarnContext(ctx, "cannot open CI cache; falling back to in-memory", "err", err)
		cache, _ = forgecache.Open("")
	}

	var voiceBridge *voicertc.Bridge
	if cfg.Voice.Gateway.Mode == server.VoiceGatewayModeEmbedded {
		voiceCfg := cfg.Voice.Gateway.Config.Available(ctx, log.With("cmp", "voice"))
		if err := voiceCfg.Validate(); err != nil {
			return nil, fmt.Errorf("available voice pipelines: %w", err)
		}
		voiceBridge, err = voicertc.NewBridge(ctx, log, &voiceCfg, cfg.Voice.Gateway.WebRTC, filepath.Join(cfg.Dirs.CacheDir, "voice-gateway"))
		if err != nil {
			return nil, fmt.Errorf("voice bridge: %w", err)
		}
	}

	forgeManager := forgemgr.New(log, cfg.GitHub.Token, cfg.GitLab.Token, nil, authForgeTokenSource{})
	if cfg.GitHub.AppID != 0 && len(cfg.GitHub.AppPrivateKeyPEM) > 0 {
		app, err := github.NewAppClient(cfg.GitHub.AppID, cfg.GitHub.AppPrivateKeyPEM, forgeManager.GitHubAppThrottle())
		if err != nil {
			return nil, fmt.Errorf("github app: %w", err)
		}
		forgeManager.SetGitHubApp(app)
	}

	provider := initProvider(ctx, appLog, cfg)
	if provider != nil {
		resourceClosers = append(resourceClosers, provider)
	}
	for i := range mdRuntimes {
		mdRuntimes[i].backend.Provider = provider
	}

	fetchers := usageFetchers(ctx, appLog, cfg)
	for _, f := range fetchers {
		if c, ok := f.(io.Closer); ok {
			resourceClosers = append(resourceClosers, c)
		}
	}
	checkoutRegistry := repo.NewRegistry()
	taskMgr, err := taskmgr.New(taskmgr.Config{ //nolint:contextcheck // Config.ServerCtx passes this caller context to the Manager-owned MCP executor.
		OwnerPolicy: authStore,
		ServerCtx:   ctx,
		Log:         log,
		LogStore:    logStore,
		Runtimes:    runtimes,
		CPUThrottle: &taskmgr.CPUThrottlePreferences{
			TriggerMemoryFraction:  0.80,
			RecoveryMemoryFraction: 0.75,
			TriggerDuration:        5 * time.Second,
			RecoveryDuration:       15 * time.Second,
		},
		Checkouts:           checkoutRegistry,
		Backends:            agentBackends,
		HarnessEnv:          cfg.Agent.HarnessEnv,
		RuntimeMetadata:     cfg.Runtime.Metadata,
		RuntimeStartTimeout: time.Hour,
		Provider:            provider,
		Pricer:              usage.NewPricer(fetchers),
		QuotaFetchers:       fetchers,
		Rollup:              usageRollup,
	})
	if err != nil {
		return nil, fmt.Errorf("task manager: %w", err)
	}
	keepTaskMgr := false
	defer func() { //nolint:contextcheck // Manager shutdown joins producers using its app-owned lifetime after cancellation.
		if !keepTaskMgr {
			retErr = errors.Join(retErr, taskMgr.Close())
		}
	}()
	repoStatus := ci.NewRepoStatusStore()
	harnessModels := &server.HarnessModels{
		Log:         log.With("cmp", "model-refresh"),
		CacheDir:    cfg.Dirs.CacheDir,
		Router:      runtimes,
		TaskManager: taskMgr,
		HarnessEnv:  cfg.Agent.HarnessEnv,
	}
	imageClients := make(map[string]server.ImageWarmer, len(mdRuntimes))
	for _, rt := range mdRuntimes {
		imageClients[string(rt.backend.Name())] = rt.client
	}
	caches := server.NewCacheStore(log.With("cmp", "caches"))
	imageRefresh := &server.ImageRefresh{
		Log: log.With("cmp", "image-refresh"), Clients: imageClients,
		Prefs: prefsStore, Caches: caches,
	}

	// Long-lived forge automation, owned by app and routed to by the HTTP layer.
	warnings := server.NewWarningStore(taskMgr)
	botClient := &botClient{log: log.With("cmp", "bot"), checkouts: checkoutRegistry, taskMgr: taskMgr, forgeMgr: forgeManager, prefs: prefsStore}
	ciAdapter := &ciAdapter{
		checkouts:   checkoutRegistry,
		repoStatus:  repoStatus,
		taskMgr:     taskMgr,
		forgeMgr:    forgeManager,
		prefs:       prefsStore,
		warnings:    warnings,
		taskCreator: botClient,
	}
	ciService := ci.NewService(log, cache, provider, ciAdapter)
	botService := bot.New(ctx, log, botClient)
	keepAutomation := false
	defer func() {
		if !keepAutomation {
			taskMgr.Cancel()
			botService.Close()
			ciService.Close()
		}
	}()

	ipgeoChecker, err := cfg.IPGeo.Open(ctx, log.With("cmp", "ipgeo"), cfg.Dirs.CacheDir)
	if err != nil {
		return nil, fmt.Errorf("ipgeo: %w", err)
	}
	if ipgeoChecker != nil {
		resourceClosers = append(resourceClosers, ipgeoChecker)
	}
	if cfg.IPGeo.DB != "" {
		appLog.InfoContext(ctx, "ipgeo", "path", cfg.IPGeo.DB, "list", strings.Join(cfg.IPGeo.AllowOrigins, ","))
	}

	s, err := server.New(ctx, log, server.Dependencies{
		Version:                    version,
		Updater:                    cfg.Updater,
		UpdateInstalled:            cfg.UpdateInstalled,
		Checkouts:                  checkoutRegistry,
		CheckoutRoot:               absRoot,
		RepoStatus:                 repoStatus,
		Tailscale:                  tailscaleCred,
		Preferences:                prefsStore,
		AuthStore:                  authStore,
		SessionSecret:              sessionSecret,
		OAuthPrivateKeyPEM:         []byte(settings.OAuthPrivateKeyPEM),
		OAuthKeyID:                 settings.OAuthKeyID,
		OAuthIssuer:                oauthIssuer,
		OAuthRefreshTokenStorePath: filepath.Join(cfg.Dirs.ConfigDir, "oauth_refresh_tokens.json"),
		AuditLogPath:               filepath.Join(cfg.Dirs.CacheDir, "oauth_audit.jsonl"),
		HistorySpoolDir:            filepath.Join(cfg.Dirs.CacheDir, "history"),
		GitHubOAuth:                githubOAuth,
		GitLabOAuth:                gitlabOAuth,
		GoogleOAuth:                googleOAuth,
		HostPolicy:                 hostPolicy,
		UsageFetchers:              fetchers,
		UsageRollup:                usageRollup,
		VoiceBridge:                voiceBridge,
		VoiceGateway:               cfg.Voice.Gateway,
		ForgeMgr:                   forgeManager,
		CICache:                    cache,
		Runtimes:                   runtimes,
		TaskMgr:                    taskMgr,
		Provider:                   provider,
		IPGeoChecker:               ipgeoChecker,
		TrustedProxies:             trustedProxies,
		Bot:                        botService,
		CIService:                  ciService,
		TaskClient:                 botClient,
		Warnings:                   warnings,
		Caches:                     caches,
		Metrics:                    metricsStore,
		HarnessModels:              harnessModels,
		ImageRefresh:               imageRefresh,
		GitHubAllowedUsers:         cfg.GitHub.OAuthAllowedUsers,
		GitLabAllowedUsers:         cfg.GitLab.OAuthAllowedUsers,
		GoogleAllowedUsers:         cfg.Google.OAuthAllowedUsers,
		GitHubWebhookSecret:        cfg.GitHub.WebhookSecret,
		GitLabWebhookSecret:        cfg.GitLab.WebhookSecret,
		GitHubAppAllowedOwners:     cfg.GitHub.AppAllowedOwners,
		Pprof:                      cfg.Debug.Pprof,
		FakeCI:                     cfg.FakeCI,
	})
	if err != nil {
		return nil, err
	}
	keepServer := false
	defer func() {
		if !keepServer {
			s.Close()
		}
	}()
	if err := taskMgr.Start(s.TaskMCPScoper); err != nil {
		appLog.WarnContext(ctx, "runtime event watch unavailable during startup", "err", err)
	}
	instanceCh := make(chan instanceDiscoveryResult, 1)
	discovery.Go(func() error {
		defer trace.StartRegion(discoveryCtx, "list-runtime-instances").End()
		instances, err := runtimes.List(discoveryCtx)
		instanceCh <- instanceDiscoveryResult{instances, err}
		return nil
	})
	repoRes := <-repoCh
	if repoRes.err != nil {
		cancelDiscovery()
		_ = discovery.Wait()
		return nil, fmt.Errorf("discover repos: %w", repoRes.err)
	}
	instanceRes := <-instanceCh
	if instanceRes.err != nil && instanceRes.instances == nil {
		// Nothing answered, so the server cannot know which containers it owns.
		return nil, fmt.Errorf("list runtime instances: %w", instanceRes.err)
	}
	if instanceRes.err != nil {
		// Adopting the instances that did answer beats refusing to start because
		// one runtime is unavailable.
		appLog.WarnContext(ctx, "runtime inventory incomplete", "err", instanceRes.err)
	}

	// Query live containers first. Task logs are not loaded yet, so the
	// container state is the only liveness signal here.
	runtime.SortRunningFirst(instanceRes.instances)
	liveBranches := repo.LiveBranchesByRoot(instanceRes.instances)
	checkouts := make(chan *repo.Checkout, len(repoRes.paths))
	var wg sync.WaitGroup
	for _, abs := range repoRes.paths {
		wg.Go(func() {
			defer trace.StartRegion(ctx, "repo-checkout-init").End()
			repoLog := appLog.With("phase", "repo-discovery", "path", abs)
			result, err := repo.DiscoverCheckout(ctx, repoLog, abs, liveBranches[abs])
			if err != nil {
				repoLog.WarnContext(ctx, "skipping repo", "err", err)
				return
			}
			result.RelPath = checkoutRelPath(absRoot, abs)
			checkouts <- result
			repoLog.DebugContext(ctx, "discovered repo", "checkout", result.RelPath, "br", result.BaseBranch)
		})
	}
	wg.Wait()
	close(checkouts)
	for checkout := range checkouts {
		if err := checkoutRegistry.RegisterCheckout(checkout); err != nil {
			appLog.WarnContext(ctx, "skipping duplicate checkout", "checkout", checkout.RelPath, "err", err)
		}
	}

	backgroundTasks := []backgroundTask{}
	// Runtime restoration, task history, and usage-rollup backfill run in order
	// in the background. They are best-effort: none delays server readiness
	// or fails the server group.
	// A killed history pass only loses in-memory registration; a killed backfill
	// leaves its done sentinel absent and retries missing atomic day files.
	backgroundTasks = append(backgroundTasks, func(ctx context.Context) error {
		started := time.Now()
		appLog.InfoContext(ctx, "restoring runtime tasks")
		region := trace.StartRegion(ctx, "load-live-task-logs")
		liveLogs, loadErr := loadRuntimeTaskLogs(ctx, logStore, runtimes, instanceRes.instances)
		if loadErr != nil {
			appLog.ErrorContext(ctx, "load live task logs failed; affected instances will not be imported", "err", loadErr)
		}
		region.End()
		region = trace.StartRegion(ctx, "import-runtime-instances")
		imported, importErr := taskMgr.ImportInstances(ctx, instanceRes.instances, liveLogs)
		if importErr != nil {
			appLog.ErrorContext(ctx, "import runtime instances failed; affected instances will remain unmanaged", "err", importErr)
		}
		region.End()
		appLog.InfoContext(ctx, "restored runtime tasks", "n", len(imported), "dur", time.Since(started))
		if failure, ok := errors.AsType[*taskmgr.ImportError](importErr); ok && ctx.Err() == nil {
			warnings.UpdateRuntimeRestore(failure)
		}
		importWiring := &importedTaskWiring{
			log:       log.With("cmp", "import-ci"),
			authStore: authStore,
			ciService: ciService,
			forgeMgr:  forgeManager,
			taskMgr:   taskMgr,
		}
		var wiring sync.WaitGroup
		defer wiring.Wait()
		for _, entry := range imported {
			t := entry.Task()
			primary := t.Primary()
			if primary == nil {
				continue
			}
			checkout, ok := taskMgr.Checkouts.Checkout(primary.Name)
			if !ok || checkout.Repository == nil {
				continue
			}
			if t.GetPR() > 0 {
				wiring.Go(func() {
					importWiring.WireCIMonitoring(ctx, entry, checkout)
				})
			}
			if t.ForgeIssue == 0 && t.GetPR() == 0 && primary.Branch != "" {
				wiring.Go(func() {
					importWiring.LookupExternalPRForTask(ctx, entry, checkout)
				})
			}
		}

		region = trace.StartRegion(ctx, "bot-resume-comments")
		botService.ResumePendingComments()
		region.End()

		// A real failure is logged and reported to the task-list stream; an
		// interruption from a shutdown is only logged because the stream is
		// closing anyway.
		historyErr := runSettledHistory(ctx, appLog, logStore, taskMgr)
		if err := historyErr; err != nil {
			if ctx.Err() != nil {
				appLog.InfoContext(ctx, "settled history pass interrupted by shutdown", "err", err)
			} else {
				appLog.ErrorContext(ctx, "settled history pass failed", "err", err)
			}
		}
		// Partial inventory, live logs, or import also leave membership incomplete.
		taskMgr.CompleteRestoration(errors.Join(instanceRes.err, loadErr, importErr, historyErr))

		if err := usageRollup.Backfill(ctx, logStore.UsageRows(ctx)); err != nil {
			if ctx.Err() != nil {
				appLog.InfoContext(ctx, "usage rollup backfill interrupted by shutdown", "err", err)
			} else {
				appLog.ErrorContext(ctx, "usage rollup backfill failed", "err", err)
			}
		}
		// Use today's published API-equivalent rates for historical rows with
		// tokens but no cost. This pricer has no live fetchers, so estimating a
		// day cannot block the rollup writer on a provider request.
		currentPrices := usage.NewPricer(nil)
		pricingAt := time.Now().UTC()
		if err := usageRollup.BackfillMissingCosts(ctx, func(row *usagedbv1.UsageRow) (float64, bool) {
			return estimateUsageRowCost(currentPrices, row, pricingAt)
		}); err != nil && ctx.Err() == nil {
			appLog.ErrorContext(ctx, "usage rollup cost backfill failed", "err", err)
		}
		return nil
	}, imageRefresh.Run)
	if !cfg.Runtime.SkipWarmup {
		backgroundTasks = append(backgroundTasks, func(ctx context.Context) error {
			_, tk := trace.NewTask(ctx, "warmup-images")
			defer tk.End()
			trace.Log(ctx, "startup", "warmup-images: begin")
			imageRefresh.RunScheduled(ctx, warmupInterval)
			return nil
		})
	}
	if cfg.Runtime.ImagePruneSchedule != nil {
		backgroundTasks = append(backgroundTasks, func(ctx context.Context) error {
			return pruneImages(ctx, log.With("cmp", "prune"), mdRuntimes, cfg.Runtime.ImagePruneSchedule)
		})
	}
	if cfg.Runtime.RepoRepackSchedule != nil {
		backgroundTasks = append(backgroundTasks, func(ctx context.Context) error {
			return repackRepositories(ctx, log.With("cmp", "repo-repack"), checkoutRegistry, cfg.Runtime.RepoRepackSchedule)
		})
	}
	backgroundTasks = append(backgroundTasks,
		func(ctx context.Context) error {
			_, tk := trace.NewTask(ctx, "watch-harness-model-cache")
			defer tk.End()
			trace.Log(ctx, "startup", "watch-harness-model-cache: begin")
			return harnessModels.Watch(ctx)
		},
		func(ctx context.Context) error {
			_, tk := trace.NewTask(ctx, "refresh-cache-sizes")
			defer tk.End()
			trace.Log(ctx, "startup", "refresh-cache-sizes: begin")
			caches.RefreshLoop(ctx)
			return nil
		},
		func(ctx context.Context) error {
			newRepoWatcher(ctx, log.With("cmp", "repo-watcher"), absRoot, checkoutRegistry, repoStatus, runtimes).watch()
			return nil
		},
	)
	keepTaskMgr = true
	keepServer = true
	keepResources = true
	keepAutomation = true
	return &App{
		Server:          s,
		voiceBridge:     voiceBridge,
		backgroundTasks: backgroundTasks,
		metricsLog:      metricsLog,
		taskMgr:         taskMgr,
		resourceClosers: resourceClosers,
		ciService:       ciService,
		botService:      botService,
	}, nil
}

// Serve starts the HTTP server and closes app-owned resources when serving ends.
func (a *App) Serve(ctx context.Context, ln net.Listener) (err error) {
	defer func() { //nolint:contextcheck // Manager shutdown must finish after the serving context is canceled.
		a.taskMgr.Cancel()
		a.botService.Close()
		a.ciService.Close()
		err = errors.Join(err, a.taskMgr.Close(), a.metricsLog.Close())
		for _, c := range a.resourceClosers {
			err = errors.Join(err, c.Close())
		}
	}()

	group, groupCtx := errgroup.WithContext(ctx)
	for _, task := range a.backgroundTasks {
		group.Go(func() error { return task(groupCtx) })
	}
	group.Go(func() error { return a.Server.Serve(groupCtx, ln) })
	err = group.Wait()
	if a.voiceBridge != nil {
		a.voiceBridge.CloseAll(context.WithoutCancel(ctx))
	}
	return err
}

type backgroundTask func(context.Context) error

type mdRuntime struct {
	client  *md.Client
	backend *mdruntime.Backend
}

type repoDiscoveryResult struct {
	paths []string
	err   error
}

type instanceDiscoveryResult struct {
	instances []runtime.Instance
	err       error
}

func checkoutRelPath(root, dir string) string {
	rel, err := filepath.Rel(root, dir)
	if err != nil {
		return filepath.Base(dir)
	}
	if rel == "." {
		return ""
	}
	return rel
}

// cleanupLegacyReplayArtifacts removes obsolete derived files left by older
// releases. It is a one-time startup upgrade and removes only the known top-level
// temporary directory.
func cleanupLegacyReplayArtifacts(logDir string) error {
	entries, err := os.ReadDir(logDir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		path := filepath.Join(logDir, name)
		if name == ".replay-tmp" {
			if err := os.RemoveAll(path); err != nil {
				return err
			}
			continue
		}
		if entry.IsDir() || (!strings.HasSuffix(name, ".events.zst") && !strings.HasSuffix(name, ".taskmeta.json")) {
			continue
		}
		if err := os.Remove(path); err != nil {
			return err
		}
	}
	return nil
}

func initRuntimeSystem(ctx context.Context, log *slog.Logger, cfg *server.Config, rec metrics.Recorder, sshControlPath string) (*runtime.Router, []mdRuntime, error) {
	if cfg.Runtime.System != nil {
		runtimeRouter, err := runtime.NewRouter([]runtime.System{cfg.Runtime.System}, rec)
		if err != nil {
			return nil, nil, fmt.Errorf("init fake runtime router: %w", err)
		}
		return runtimeRouter, nil, nil
	}

	discovered, err := containers.Discover(ctx, log.With("cmp", "md"), containers.DiscoverOptions{})
	if err != nil {
		return nil, nil, fmt.Errorf("discover container runtimes: %w", err)
	}
	var mdRuntimes []mdRuntime
	var runtimes []runtime.System
	for _, rt := range discovered {
		name := rt.Name()
		mdClient, err := mdruntime.New(ctx, log, cfg.GitHub.Token, sshControlPath, rt)
		if err != nil {
			return nil, nil, fmt.Errorf("init %s md runtime adapter: %w", name, err)
		}
		mdClient.DigestCacheTTL = warmupInterval
		backend := mdruntime.NewBackend(log, mdClient, sshControlPath)
		backend.HarnessEnv = cfg.Agent.HarnessEnv
		if _, err := backend.List(ctx); err != nil {
			log.WarnContext(ctx, "container runtime unavailable", "runtime", name, "err", err)
			continue
		}
		mdRuntimes = append(mdRuntimes, mdRuntime{client: mdClient, backend: backend})
		runtimes = append(runtimes, backend)
	}
	if len(runtimes) == 0 {
		return nil, nil, errors.New("no discovered container runtime is available")
	}

	runtimeRouter, err := runtime.NewRouter(runtimes, rec)
	if err != nil {
		return nil, nil, fmt.Errorf("init runtime router: %w", err)
	}
	return runtimeRouter, mdRuntimes, nil
}

// runSettledHistory settles and registers task history. It runs in the
// background after the server is up. First it compresses every terminal plain
// log (regardless of age) so old logs do not accumulate uncompressed; live
// entries' logs are excluded because the per-task terminal path owns them.
// Then it registers the plain working set uncapped, and the compressed history
// trimmed before decode by the retention cutoff, the per-repo cap, and the
// header cache. It returns an error only for a pass that could not register
// its history; the caller logs it and reports it to the task-list stream.
// Individual unreadable historical logs are logged and skipped; they never
// publish a runtime restoration warning or fail the history pass.
// Compression failures are logged but non-fatal so a partially compressable
// set still loads, and a valid partial subset is always kept. It checks ctx
// between phases, so a shutdown interrupts the pass at the next phase boundary
// (a phase in flight — the scan or compression loops — still runs to
// completion).
func runSettledHistory(ctx context.Context, log *slog.Logger, logStore *taskhistory.Store, taskMgr *taskmgr.Manager) error {
	startupCtx, tk := trace.NewTask(ctx, "prepare-purged-task-logs")
	defer tk.End()
	log = log.With("phase", "settled-history")

	// Exclude logs owned by registered entries so the pass yields to the
	// per-task terminal compression path. The snapshot can be stale — a task
	// that starts and terminates inside the settle window is not in exclude —
	// but that is safe: compressPath serializes settlement per log and a
	// compressor whose plain source was already settled adopts the compressed
	// sibling, so either order converges.
	exclude := taskMgr.RegisteredLogPaths()
	start := time.Now()
	if err := logStore.SettleTerminal(exclude); err != nil {
		log.WarnContext(startupCtx, "compress terminal task logs failed", "err", err)
	} else {
		log.InfoContext(startupCtx, "compressed terminal task logs", "dur", time.Since(start))
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	start = time.Now()
	plain, err := logStore.LoadUnsettled()
	if err != nil {
		return fmt.Errorf("load unsettled task logs: %w", err)
	}
	log.InfoContext(startupCtx, "loaded unsettled task log headers", "n", len(plain), "dur", time.Since(start))
	if err := taskMgr.LoadUnsettledTasks(plain); err != nil {
		return fmt.Errorf("load unsettled tasks: %w", err)
	}
	log.InfoContext(startupCtx, "loaded unsettled task entries", "dur", time.Since(start))
	if err := ctx.Err(); err != nil {
		return err
	}
	start = time.Now()
	settled, err := logStore.LoadSettled()
	if err != nil {
		return fmt.Errorf("load settled task logs: %w", err)
	}
	if err := taskMgr.LoadPurgedTasks(settled); err != nil {
		return fmt.Errorf("load settled tasks: %w", err)
	}
	log.InfoContext(startupCtx, "loaded settled task entries", "n", len(settled), "dur", time.Since(start))
	return nil
}

func loadRuntimeTaskLogs(ctx context.Context, logStore *taskhistory.Store, inventory *runtime.Router, instances []runtime.Instance) ([]*taskhistory.LoadedTask, error) {
	ids := make([]string, 0, len(instances))
	var errs []error
	for i := range instances {
		id, err := runtimeTaskID(ctx, inventory, instances[i].ID)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if id == "" {
			continue
		}
		ids = append(ids, id)
	}
	logs, err := logStore.LoadForTaskIDs(ids)
	if err != nil {
		errs = append(errs, err)
	}
	return logs, errors.Join(errs...)
}

func runtimeTaskID(ctx context.Context, inventory *runtime.Router, id runtime.ID) (string, error) {
	value, err := inventory.Metadata(ctx, id, runtime.MetadataTaskID)
	if err != nil {
		return "", fmt.Errorf("metadata %s on %s: %w", runtime.MetadataTaskID, id, err)
	}
	if value != "" {
		return value, nil
	}
	value, err = inventory.Metadata(ctx, id, runtime.MetadataLegacyTaskID)
	if err != nil {
		return "", fmt.Errorf("metadata %s on %s: %w", runtime.MetadataLegacyTaskID, id, err)
	}
	return value, nil
}

func initProvider(ctx context.Context, log *slog.Logger, cfg *server.Config) genai.Provider {
	if cfg.LLM.Disable {
		return nil
	}
	model := genai.ModelCheap
	if cfg.LLM.Model != "" {
		model = genai.ProviderOptionModel(cfg.LLM.Model)
	}
	var p genai.Provider
	if name := cfg.LLM.Provider; name != "" {
		var err error
		if p, err = newProvider(ctx, name, model, cfg.Agent.CoreEnv); err != nil {
			log.WarnContext(ctx, "LLM provider init failed", "prov", name, "err", err)
			return nil
		}
	} else if p = autoDetectLLMProvider(ctx, log, model, cfg.Agent.CoreEnv); p == nil {
		return nil
	}
	log.InfoContext(ctx, "title provider initialized", "prov", p.Name(), "mdl", p.ModelID())
	return p
}
