// HTTP router: Router, Dependencies, API mux, middleware, webhook, background workers, Serve

// Package server provides the HTTP router serving the API and embedded frontend.
package server

import (
	"context"
	"crypto/ed25519"
	"errors"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/maruel/apisdkgen/apidto"
	"github.com/maruel/genai"
	"github.com/maruel/ksid"

	"github.com/gomodedev/gomode"
	"github.com/gomodedev/gomode/devicelogin"
	"github.com/gomodedev/gomode/httpserver"
	"github.com/gomodedev/gomode/httpserver/geoip"
	"github.com/gomodedev/gomode/httpserver/ratelimit"
	"github.com/gomodedev/gomode/mcp"
	"github.com/gomodedev/gomode/oauth/oauthclient"
	"github.com/gomodedev/gomode/oauth/oauthserver"
	"github.com/gomodedev/gomode/voicegateway"
	"github.com/gomodedev/gomode/voicegateway/voicertc"

	"github.com/caic-xyz/caic/backend/frontend"
	"github.com/caic-xyz/caic/backend/internal/auth"
	"github.com/caic-xyz/caic/backend/internal/bot"
	"github.com/caic-xyz/caic/backend/internal/ci"
	"github.com/caic-xyz/caic/backend/internal/forge/forgecache"
	"github.com/caic-xyz/caic/backend/internal/forge/forgemgr"
	"github.com/caic-xyz/caic/backend/internal/preferences"
	"github.com/caic-xyz/caic/backend/internal/repo"
	"github.com/caic-xyz/caic/backend/internal/runtime"
	"github.com/caic-xyz/caic/backend/internal/tailscale"
	"github.com/caic-xyz/caic/backend/internal/task/taskmgr"
	"github.com/caic-xyz/caic/backend/internal/usage"
	"github.com/caic-xyz/caic/backend/internal/usagedb"
	"github.com/caic-xyz/caic/metrics"
	"github.com/gomodedev/gomode/autoupdate"
)

// Router is the HTTP router for the caic web UI. It owns HTTP routing,
// middleware, and route handler concerns only. Application services and
// long-lived automation (tasks, runtime, forge, bot/CI) are owned by
// internal/app and reached through the handler concerns below.
type Router struct {
	// Immutable.
	TaskMCPScoper taskmgr.TaskMCPScoper // Scopes the normal MCP registry for task agents.

	log     *slog.Logger
	ctx     context.Context // server-lifetime context; outlives individual HTTP requests
	workers *backgroundWorkers

	// Route handler concerns.
	authHandlers     *authHandlers
	deviceLogin      *devicelogin.Server
	ciHandlers       *ciHandlers
	runtimeProcesses *runtimeProcessHandlers
	goModeHandler    http.Handler
	serverHandlers   *serverHandlers
	taskHandlers     *taskHandlers
	mcpHandlers      *mcpHandlers
	oauthServer      *oauthserver.Server
	usageHandlers    *usageHandlers
	voiceGateway     VoiceGatewayConfig // mode and external token settings
	voiceBridge      *voicertc.Bridge   // nil unless caic serves the gateway in-process
	webFetchHandlers *webFetchHandlers

	// Forge webhook delivery. Established by New (and the test constructors) and
	// never nil thereafter; owns the webhook secrets and the App owner allowlist.
	webhooks *WebhookHandlers

	// Auth / session middleware deps.
	authStore     *auth.Store            // local when auth disabled
	sessionSecret []byte                 // nil when auth disabled
	hostPolicy    *httpserver.HostPolicy // non-nil when ExternalURL is set (static or auto)

	// mcpDisabled refuses all MCP endpoint requests. Serve sets it when auth is
	// disabled on a non-loopback listener, so an exposed server never serves MCP
	// without authentication.
	mcpDisabled bool

	// IP geolocation.
	ipgeoChecker   *geoip.Checker
	trustedProxies []netip.Prefix

	// Profiling (opt-in).
	pprof bool
}

// New creates a new HTTP router from already-assembled dependencies. It wires
// the injected services into HTTP handler concerns and the webhook endpoint; it
// does not construct or own application services.
func New(ctx context.Context, log *slog.Logger, d Dependencies) (_ *Router, retErr error) { //nolint:gocritic // Dependencies is a startup value bag.
	if d.Updater != nil && d.UpdateInstalled == nil {
		return nil, errors.New("updater requires an installation callback")
	}
	if log == nil {
		return nil, errors.New("logger is required")
	}
	if d.Runtimes == nil {
		return nil, errors.New("runtime is required")
	}
	if d.TaskMgr == nil {
		return nil, errors.New("task manager is required")
	}
	if d.Checkouts == nil {
		return nil, errors.New("checkout registry is required")
	}
	if d.Preferences == nil {
		return nil, errors.New("preferences store is required")
	}
	if d.RepoStatus == nil {
		return nil, errors.New("repo status store is required")
	}
	if d.ForgeMgr == nil {
		return nil, errors.New("forge manager is required")
	}
	if d.Warnings == nil {
		return nil, errors.New("warning store is required")
	}
	if d.Caches == nil {
		return nil, errors.New("cache store is required")
	}
	if d.Metrics == nil {
		return nil, errors.New("metrics store is required")
	}
	if d.UsageRollup == nil {
		return nil, errors.New("usage rollup is required")
	}
	if d.Tailscale == nil {
		return nil, errors.New("tailscale credential is required")
	}
	if d.HistorySpoolDir == "" {
		return nil, errors.New("history spool directory is required")
	}
	if err := os.MkdirAll(d.HistorySpoolDir, 0o700); err != nil {
		return nil, err
	}
	if d.AuthStore == nil {
		return nil, errors.New("account store is required")
	}
	log = log.With("cmp", "server")
	if d.VoiceGateway.Mode == VoiceGatewayModeExternal {
		switch {
		case d.VoiceGateway.TokenMode == voicegateway.TokenModeOAuth:
			if !d.AuthStore.Local() && d.OAuthIssuer != "" {
				log.InfoContext(ctx, "external voice gateway issuer", "issuer", d.VoiceGateway.Issuer, "instance", d.VoiceGateway.InstanceID, "token_mode", voicegateway.TokenModeOAuth, "jwks_uri", d.VoiceGateway.Issuer+"/oauth/jwks")
			} else {
				log.WarnContext(ctx, "external voice gateway uses oauth tokens without an OAuth authorization server; configure OAuth login with a fixed external_url")
			}
		case len(d.VoiceGateway.SigningKey) == ed25519.PrivateKeySize:
			issuer, err := newVoiceTokenIssuer(&d.VoiceGateway, nil)
			if err != nil {
				return nil, err
			}
			publicKey, err := issuer.SigningPublicKey()
			if err != nil {
				return nil, err
			}
			log.InfoContext(ctx, "external voice gateway issuer", "issuer", d.VoiceGateway.Issuer, "instance", d.VoiceGateway.InstanceID, "token_mode", voicegateway.TokenModeScoped, "public_key", publicKey)
		}
	}
	goModeSettings := newGoModeSettings(d.Version, &d.VoiceGateway, d.VoiceBridge, !d.AuthStore.Local())
	goModeHandler, err := gomode.NewHandler(&goModeSettings)
	if err != nil {
		return nil, err
	}
	mcpSkills, err := loadMCPTaskSkills()
	if err != nil {
		return nil, err
	}
	webFetch := &webFetchHandlers{}
	workers := newBackgroundWorkers(ctx)
	defer func() {
		if retErr != nil {
			workers.Close()
		}
	}()
	ctx = workers.ctx
	svc := &taskService{
		history:    newTaskHistory(ctx, log.With("scope", "task-history"), d.TaskMgr, d.HistorySpoolDir, workers), //nolint:contextcheck // router context derives from the caller and ends at shutdown
		ctx:        ctx,
		workers:    workers,
		taskMgr:    d.TaskMgr,
		prefs:      d.Preferences,
		caches:     d.Caches,
		checkouts:  d.Checkouts,
		forgeMgr:   d.ForgeMgr,
		ciSvc:      d.CIService,
		authStore:  d.AuthStore,
		fakeCI:     d.FakeCI,
		runtimes:   d.Runtimes,
		tailscale:  d.Tailscale,
		metrics:    d.Metrics,
		focusEpoch: ksid.NewID().String(),
	}
	audit := &auditStore{log: log.With("scope", "audit"), path: d.AuditLogPath}
	// MCP allows its whole minute at once for an agent's bursts of tool calls. OAuth's endpoints
	// serve unauthenticated callers and persist clients and grants, so they get a smaller burst; the
	// limiter also paces device-flow polling, which the 5 s advertised interval puts at 12 token
	// requests a minute.
	mcpRateLimiter := ratelimit.New(120, time.Minute, 120)
	oauthRateLimiter := ratelimit.New(60, time.Minute, 20)
	systemStats := newSystemStats(ctx, workers, d.TaskMgr.ResourceActivity) //nolint:contextcheck // router context derives from the caller and ends at shutdown

	s := &Router{
		log:     log,
		ctx:     ctx,
		workers: workers,
		authHandlers: &authHandlers{
			log:                log.With("handler", "auth"),
			store:              d.AuthStore,
			sessionSecret:      d.SessionSecret,
			hostPolicy:         d.HostPolicy,
			githubOAuth:        d.GitHubOAuth,
			gitlabOAuth:        d.GitLabOAuth,
			googleOAuth:        d.GoogleOAuth,
			githubAllowedUsers: d.GitHubAllowedUsers,
			gitlabAllowedUsers: d.GitLabAllowedUsers,
			googleAllowedUsers: d.GoogleAllowedUsers,
		},
		ciHandlers: &ciHandlers{
			log:        log.With("handler", "ci"),
			taskMgr:    d.TaskMgr,
			checkouts:  d.Checkouts,
			repoStatus: d.RepoStatus,
			forgeMgr:   d.ForgeMgr,
			provider:   d.Provider,
			taskClient: d.TaskClient,
			authStore:  d.AuthStore,
		},
		goModeHandler: goModeHandler,
		runtimeProcesses: &runtimeProcessHandlers{
			log:      log.With("handler", "runtime-processes"),
			taskMgr:  d.TaskMgr,
			runtimes: d.Runtimes,
		},
		serverHandlers: &serverHandlers{
			version:         d.Version,
			updater:         d.Updater,
			updateInstalled: d.UpdateInstalled,
			log:             log.With("handler", "server"),
			serverCtx:       ctx,
			workers:         workers,
			runtimes:        d.Runtimes,
			tailscale:       d.Tailscale,
			forgeMgr:        d.ForgeMgr,
			prefs:           d.Preferences,
			checkouts:       d.Checkouts,
			checkoutRoot:    d.CheckoutRoot,
			repoStatus:      d.RepoStatus,
			taskMgr:         d.TaskMgr,
			caches:          d.Caches,
			metrics:         d.Metrics,
			systemStats:     systemStats,
			harnessModels:   d.HarnessModels,
			imageRefresh:    d.ImageRefresh,
			authStore:       d.AuthStore,
			githubOAuth:     d.GitHubOAuth,
			gitlabOAuth:     d.GitLabOAuth,
			googleOAuth:     d.GoogleOAuth,
		},
		taskHandlers: &taskHandlers{
			workers:     workers,
			systemStats: systemStats,
			log:         log.With("handler", "tasks"),
			taskMgr:     d.TaskMgr,
			checkouts:   d.Checkouts,
			repoStatus:  d.RepoStatus,
			forgeMgr:    d.ForgeMgr,
			ciSvc:       d.CIService,
			warnings:    d.Warnings,
			taskSvc:     svc,
		},
		usageHandlers:    &usageHandlers{log: log.With("handler", "usage"), taskMgr: d.TaskMgr, rollup: d.UsageRollup, fetchers: d.UsageFetchers, quotaTracker: d.TaskMgr.QuotaTracker, resolver: net.DefaultResolver},
		voiceGateway:     d.VoiceGateway,
		voiceBridge:      d.VoiceBridge,
		webFetchHandlers: webFetch,
		authStore:        d.AuthStore,
		sessionSecret:    d.SessionSecret,
		hostPolicy:       d.HostPolicy,
		pprof:            d.Pprof,
		ipgeoChecker:     d.IPGeoChecker,
		trustedProxies:   slices.Clone(d.TrustedProxies),
	}
	s.deviceLogin = devicelogin.New(s.log.With("cmp", "devicelogin"), &deviceLoginHost{auth: s.authHandlers, audit: audit})
	svc.log = s.log.With("handler", "tasks")

	// OAuth server — only when auth and an immutable issuer are configured.
	if !d.AuthStore.Local() && d.OAuthIssuer != "" {
		var err error
		s.oauthServer, err = oauthserver.NewServer(oauthserver.ServerConfig{
			Log:                     s.log.With("cmp", "oauth"),
			KeyPEM:                  d.OAuthPrivateKeyPEM,
			KeyID:                   d.OAuthKeyID,
			Issuer:                  d.OAuthIssuer,
			AccessTokenTTL:          time.Hour,
			AuthCodeTTL:             10 * time.Minute,
			RefreshTokenTTL:         30 * 24 * time.Hour,
			RefreshTokenStorePath:   d.OAuthRefreshTokenStorePath,
			ResourceURLPath:         "/api/caic/v1/mcp",
			ResourceMetadataURLPath: "/.well-known/oauth-protected-resource/api/caic/v1/mcp",
			ClientIDPrefix:          "caic_",
			SupportedScopes:         []string{mcpScopeRead, mcpScopeTasksRead, mcpScopeTasksCreate, mcpScopeTasksWrite, mcpScopeTasksAdmin, mcpScopeReposWrite, mcpScopeServerAdmin},
			DefaultScopes:           []string{mcpScopeRead, mcpScopeTasksRead},
			ScopeLabels:             mcpScopeLabels,
			Session:                 &caicSessionManager{store: d.AuthStore},
			UI:                      &caicAuthorizationUI{login: s.authHandlers},
			Audit:                   audit,
			RateLimiter:             oauthRateLimiter,
		})
		if err != nil {
			return nil, err
		}
	} else if !d.AuthStore.Local() {
		log.WarnContext(ctx, "remote MCP OAuth disabled: configure an explicit external_url to provide a stable issuer; MCP remains available to signed-in browser sessions") //nolint:contextcheck // router context derives from the caller and ends at shutdown
	}
	s.serverHandlers.mcpOAuthAvailable = s.oauthServer != nil

	s.mcpHandlers = &mcpHandlers{
		rateLimiter: mcpRateLimiter,
		hostPolicy:  d.HostPolicy,
		authStore:   d.AuthStore,
	}
	// Auth-free mode has no account administration.
	var accounts *accountService
	if !d.AuthStore.Local() {
		accounts = &accountService{store: d.AuthStore, tasks: d.TaskMgr, oauth: s.oauthServer}
	}
	registry := &mcpRegistry{
		mcpTools: &mcpTools{
			serverConfig: s.serverHandlers,
			taskSvc:      svc,
			ci:           s.ciHandlers,
			usage:        s.usageHandlers,
			audit:        audit,
			metrics:      d.Metrics,
			accounts:     accounts,
		},
		mcpResources: &mcpResources{
			serverConfig:  s.serverHandlers,
			taskSvc:       svc,
			usage:         s.usageHandlers,
			notifications: newNotificationFeed(),
			audit:         audit,
			skills:        mcpSkills,
		},
		prefs: s.serverHandlers.prefs,
	}
	if err := registry.validateTools(); err != nil {
		return nil, err
	}
	s.TaskMCPScoper = registry
	s.mcpHandlers.protocol = &mcp.Handler{
		Log:        s.log.With("cmp", "mcp"),
		Registry:   registry,
		Sessions:   mcp.NewSessionStore(mcpSessionOwner),
		ServerInfo: mcp.Implementation{Name: "caic", Title: "caic", Version: d.Version},
	}
	// The webhook concern owns the forge webhook secrets and the GitHub App
	// owner allowlist, and dispatches to the app-owned bot and CI service.
	s.webhooks = &WebhookHandlers{
		log:              log.With("handler", "webhook"),
		serverCtx:        ctx,
		workers:          workers,
		githubSecret:     d.GitHubWebhookSecret,
		gitlabSecret:     d.GitLabWebhookSecret,
		appAllowedOwners: d.GitHubAppAllowedOwners,
		bot:              d.Bot,
		ciService:        d.CIService,
		ciCache:          d.CICache,
		forgeMgr:         d.ForgeMgr,
		taskMgr:          d.TaskMgr,
		checkouts:        d.Checkouts,
		repoStatus:       d.RepoStatus,
		prefs:            d.Preferences,
	}
	return s, nil
}

// Close cancels and waits for router-owned background work. Serve calls Close
// when it returns; callers must also close a router that is never served.
func (r *Router) Close() {
	r.workers.Close()
}

// Serve starts the HTTP server on an already-open listener and blocks until
// ctx is cancelled. Opening the listener early (before calling New) lets the
// caller detect port conflicts at startup instead of after lengthy
// initialisation.
func (r *Router) Serve(ctx context.Context, ln net.Listener) error {
	defer r.Close()
	if r.authStore.Local() && !hostIsLoopback(hostOnly(ln.Addr().String())) {
		r.mcpDisabled = true
		r.log.WarnContext(ctx, "MCP endpoint disabled: no OAuth login configured and the server binds a non-loopback address; configure OAuth login or bind to localhost to enable MCP",
			"addr", ln.Addr())
	}
	handler, err := r.buildHandler()
	if err != nil {
		return err
	}

	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext: func(_ net.Listener) context.Context {
			return ctx
		},
	}
	shutdownBase := context.WithoutCancel(ctx)
	shutdownWatch, stopShutdownWatch := context.WithCancel(ctx)
	var workers sync.WaitGroup
	workers.Go(func() {
		<-shutdownWatch.Done()
		shutdownCtx, shutdownCancel := context.WithTimeout(shutdownBase, 5*time.Second)
		_ = srv.Shutdown(shutdownCtx)
		shutdownCancel()
	})
	r.log.InfoContext(ctx, "listening", "addr", ln.Addr())
	err = srv.Serve(ln)
	stopShutdownWatch()
	workers.Wait()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// buildAPIHandler assembles the protected API mux with all route concerns
// and a 404 catch-all for unmatched /api/ paths, wrapped in RequireUser.
func (r *Router) buildAPIHandler(voiceGateway http.Handler) http.Handler {
	apiMux := http.NewServeMux()
	m := func(suffix string, h http.Handler) {
		mountPrefix(apiMux, "/api/caic/v2", "/api/caic/v2"+suffix, h)
		// TODO(2026-12-23): delete v1 once this date has passed and two release tags contain v2.
		mountPrefix(apiMux, "/api/caic/v1", "/api/caic/v1"+suffix, h)
	}
	mountPrefix(apiMux, "/api/caic/v2", "/api/caic/v2/tasks", r.taskHandlers.routes())
	// TODO(2026-12-23): delete v1 once this date has passed and two release tags contain v2.
	mountPrefix(apiMux, "/api/caic/v1", "/api/caic/v1/tasks", r.taskHandlers.v1Routes())
	mountPrefix(apiMux, "/api/caic/v2", "/api/caic/v2/usage", r.usageHandlers.routes())
	// TODO(2026-12-23): delete v1 once this date has passed and two release tags contain v2.
	mountPrefix(apiMux, "/api/caic/v1", "/api/caic/v1/usage", r.usageHandlers.v1Routes())
	m("/server", r.serverHandlers.routes())
	m("/processes", r.runtimeProcesses.routes())
	m("/ci", r.ciHandlers.routes())
	m("/web", r.webFetchHandlers.routes())
	if r.voiceGateway.Mode == VoiceGatewayModeExternal {
		var issuer voicegateway.NarrowTokenIssuer
		if r.oauthServer != nil {
			issuer = r.oauthServer
		}
		voiceToken := voiceTokenHandler(&r.voiceGateway, issuer)
		apiMux.HandleFunc("GET /api/caic/v2/voice/token", voiceToken)
		// TODO(2026-12-23): delete v1 once this date has passed and two release tags contain v2.
		apiMux.HandleFunc("GET /api/caic/v1/voice/token", voiceToken)
	}
	if r.oauthServer != nil {
		m("/oauth/grants", oauthGrantRoutes(r.oauthServer))
	}
	// The embedded gateway answers only when caic owns a bridge. An external or
	// disabled gateway has no routes here. Ticket-authenticated browser
	// upgrades are registered directly on the root mux in buildHandler.
	if voiceGateway != nil {
		for rt := range voicegateway.EmbeddedRoutes() {
			if !rt.TicketAuth {
				apiMux.Handle(rt.Pattern, voiceGateway)
			}
		}
	}
	apiMux.Handle("/api/", http.NotFoundHandler())
	apiMux.Handle("/api", http.NotFoundHandler())

	return auth.RequireUser(apiMux)
}

// buildHandler assembles the full HTTP handler. Extracted from Serve so that
// route registration can be tested without a listener.
func (r *Router) buildHandler() (http.Handler, error) {
	// Sync shared references (tests may mutate after construction).
	r.mcpHandlers.hostPolicy = r.hostPolicy

	// --- Root mux ---
	//
	// Public routes (no session required) are registered directly on the root
	// mux. The protected API subtree is mounted at /api/ and gated by
	// RequireUser.
	//
	// Invariant: every route under /api/ requires a user, the auth-free local
	// operator or an authenticated account, except these root-mux
	// registrations, which take precedence over the /api/ subtree:
	//   - The /api/caic/v2/auth/ subtree; its handlers check the session.
	//   - /api/caic/v1/mcp accepts an MCP bearer token when remote OAuth is
	//     configured, or a browser session or the local operator otherwise.
	//   - The Go Mode device login exact paths under /api/devicelogin/v1/.
	//   - The ticket-authenticated embedded voice gateway routes.
	// /api/caic/v1/server/{config,version} are mirrored at /server-info/ for
	// pre-login access; the /api/ variants are session-gated.
	mux := http.NewServeMux()

	// --- Public: OAuth login flow and session endpoints ---
	//
	// /auth/{provider}/start and /auth/{provider}/callback are page
	// navigations. /api/caic/v2/auth/{me,logout,sessions} check the session
	// themselves; the subtree mount takes precedence over /api/.
	mountPrefix(mux, "", "/auth", r.authHandlers.routes())
	mountPrefix(mux, "", "/api/caic/v2/auth", r.authHandlers.apiRoutes())
	// Device login routes are exact paths, so they precede the RequireUser /api/ subtree.
	mux.HandleFunc("POST "+devicelogin.StartPath, r.deviceLogin.Start)
	mux.HandleFunc("POST "+devicelogin.PollPath, r.deviceLogin.Poll)
	mux.HandleFunc("POST "+devicelogin.LookupPath, r.deviceLogin.Lookup)
	mux.HandleFunc("POST "+devicelogin.ApprovePath, r.deviceLogin.Approve)

	// OAuth routes only when auth is configured.
	if r.oauthServer != nil {
		r.oauthServer.RegisterWellKnownRoutes(mux)
		mountPrefix(mux, "", "/oauth", r.oauthServer.Routes())
	}
	if !r.mcpDisabled {
		mcpHandler := r.mcpHandlers.endpointRoutes()
		if r.oauthServer != nil {
			mcpHandler = r.oauthServer.BearerAuth(mcpHandler)
		} else {
			mcpHandler = auth.RequireUser(mcpHandler)
		}
		mountPrefix(mux, "", "/api/caic/v1/mcp", mcpHandler)
	}

	// --- Public: server discovery (read before login) ---
	//
	// The /api/caic/v1/server/{config,version} variants are gated by the
	// protected API subtree below and require a session. /server-info/ provides
	// the same data without authentication for pre-login bootstrap.
	mountPrefix(mux, "", "/server-info", r.serverHandlers.discoveryRoutes())

	// --- Public: Go Mode bootstrap manifest ---
	//
	// RFC 8615 well-known discovery document, registered before the
	// /.well-known/ catch-all below so its exact path takes precedence.
	mux.Handle("GET /.well-known/gomode.json", r.goModeHandler)

	// --- Public: webhooks (HMAC-authenticated, not session) ---
	mountPrefix(mux, "", "/webhooks", r.webhooks.routes())

	var voiceGateway http.Handler
	if r.voiceBridge != nil {
		voiceLog := r.log.With("cmp", "voicegateway")
		admitted := voicegateway.NewAdmissionServer(voiceLog, r.voiceBridge, caicVoiceAuth{}, voicegateway.DefaultAdmissionConfig(), voicegateway.UnboundLifetime{})
		voiceGateway = voicegateway.NewEmbeddedHandler(voiceLog, admitted, caicVoiceAuth{})
		for rt := range voicegateway.EmbeddedRoutes() {
			if rt.TicketAuth {
				mux.Handle(rt.Pattern, voiceGateway)
			}
		}
	}

	// --- Protected API subtrees ---
	//
	// Every /api/ route outside the root-mux registrations listed above goes
	// through RequireUser.
	//
	// apiMux owns the route concerns, the version-prefix handling, and the 404
	// catch-all for unmatched /api/ paths.
	mux.Handle("/api/", r.buildAPIHandler(voiceGateway))

	// Profiling (opt-in via -pprof / CAIC_PPROF).
	if r.pprof {
		registerPprof(mux)
		r.log.Info("pprof enabled", "url", "/debug/pprof/")
	}

	// Unmatched static/well-known paths must not fall through to the SPA.
	// /api/ is handled inside buildAPIHandler; /webhooks/ is owned by its
	// sub-mux.
	mux.Handle("GET /.well-known/", http.NotFoundHandler())
	mux.Handle("GET /static/", http.NotFoundHandler())

	// Serve the embedded frontend. Precompressed static assets and the
	// personalized SPA document are split across two handlers: /assets/ and each
	// root-level file route to the asset handler; "/" is the SPA catch-all.
	// The catch-all is registered without a method qualifier so path-specific
	// public routes remain strictly more specific for ServeMux conflict checks;
	// spaHandler still rejects non-GET/HEAD requests.
	dist, err := fs.Sub(frontend.Files, "dist")
	if err != nil {
		return nil, err
	}
	assets := &assetHandler{dist: dist}
	mux.Handle("GET /assets/", assets)
	rootFiles, err := rootAssetNames(dist)
	if err != nil {
		return nil, err
	}
	for _, name := range rootFiles {
		mux.Handle("GET /"+name, assets)
	}
	mux.Handle("/", &spaHandler{dist: dist, authProviders: r.serverHandlers.authProviders(), login: r.authHandlers})

	// Shared edge policies wrap authentication, decompression and compression.
	var inner http.Handler = mux
	inner = compressMiddleware(inner)
	inner = decompressMiddleware(inner)
	inner = auth.Middleware(r.authStore, r.sessionSecret, r.authHandlers.refreshTokenRefresher())(inner)
	opts := httpserver.Options{
		TrustedProxies: r.trustedProxies,
		Hosts:          r.hostPolicy,
		Logger:         r.log,
		SuccessLevel:   slog.LevelDebug,
	}
	if r.ipgeoChecker != nil {
		opts.GeoIP = r.ipgeoChecker
	}
	inner, err = httpserver.NewHandler(inner, opts)
	if err != nil {
		return nil, err
	}
	// RequestIDHandler runs first so the access log, the handler logs and the
	// error bodies all carry the same request ID.
	return apidto.RequestIDHandler(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		log := r.log.With("rid", req.Header.Get("X-Request-ID"))
		ctx := context.WithValue(req.Context(), httpLoggerKey{}, log)
		inner.ServeHTTP(w, req.WithContext(ctx))
	})), nil
}

type caicVoiceAuth struct{}

func (caicVoiceAuth) Identify(ctx context.Context) (owner string, state any) {
	if u, ok := auth.UserFromContext(ctx); ok && u != nil {
		return u.ID, u
	}
	return "", nil
}

func (caicVoiceAuth) Restore(ctx context.Context, state any) context.Context {
	if u, ok := state.(*auth.User); ok && u != nil {
		return auth.NewContext(ctx, u)
	}
	return ctx
}

// mountPrefix mounts a handler at prefix on mux, stripping base from the URL
// path before dispatching. It registers both the exact path and the subtree
// (prefix + "/") so the bare collection path and its sub-routes both reach
// the same handler.
func mountPrefix(mux *http.ServeMux, base, prefix string, h http.Handler) {
	h = http.StripPrefix(base, h)
	mux.Handle(prefix, h)
	mux.Handle(prefix+"/", h)
}

// backgroundWorkers owns work that must outlive individual HTTP requests.
// Closing prevents new work, cancels existing work, and joins all workers.
type backgroundWorkers struct {
	ctx    context.Context
	cancel context.CancelFunc
	mu     sync.Mutex
	closed bool
	wg     sync.WaitGroup
}

func newBackgroundWorkers(ctx context.Context) *backgroundWorkers {
	ctx, cancel := context.WithCancel(ctx)
	return &backgroundWorkers{ctx: ctx, cancel: cancel}
}

func (w *backgroundWorkers) Go(f func()) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.closed {
		w.wg.Go(f)
	}
}

func (w *backgroundWorkers) Close() {
	w.mu.Lock()
	w.closed = true
	w.cancel()
	w.mu.Unlock()
	w.wg.Wait()
}

// hostOnly returns the host portion of a host:port address, or the input when
// it carries no port.
func hostOnly(addr string) string {
	if host, _, err := net.SplitHostPort(addr); err == nil {
		return host
	}
	return addr
}

// hostIsLoopback reports whether host refers to the local machine only. An
// empty host, "localhost", and any loopback IP are loopback; a routable IP or
// any other hostname is not.
func hostIsLoopback(host string) bool {
	if host == "" || host == "localhost" {
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

// Dependencies contains already-constructed server dependencies. The caller
// (internal/app) owns the lifetime of the long-lived automation services
// (Bot, CIService, and their adapters); the router only routes requests to them.
type Dependencies struct {
	Version         string
	Updater         *autoupdate.Updater
	UpdateInstalled func()

	Checkouts                  *repo.Registry
	CheckoutRoot               string
	RepoStatus                 *ci.RepoStatusStore
	Tailscale                  *tailscale.Credential
	Preferences                *preferences.Store
	AuthStore                  *auth.Store
	SessionSecret              []byte
	OAuthPrivateKeyPEM         []byte
	OAuthKeyID                 string
	OAuthIssuer                string
	OAuthRefreshTokenStorePath string
	AuditLogPath               string
	GitHubOAuth                *oauthclient.ProviderConfig
	GitLabOAuth                *oauthclient.ProviderConfig
	GoogleOAuth                *oauthclient.ProviderConfig
	HostPolicy                 *httpserver.HostPolicy
	UsageFetchers              []usage.ProviderFetcher
	UsageRollup                *usagedb.Store
	VoiceBridge                *voicertc.Bridge
	VoiceGateway               VoiceGatewayConfig
	ForgeMgr                   *forgemgr.Manager
	CICache                    *forgecache.Cache
	Runtimes                   *runtime.Router
	TaskMgr                    *taskmgr.Manager
	// HistorySpoolDir holds task-history projections' temporary spools, which
	// the operating system releases with the process.
	HistorySpoolDir string
	Provider        genai.Provider
	IPGeoChecker    *geoip.Checker
	TrustedProxies  []netip.Prefix

	// App-owned automation services, routed to by HTTP handlers and webhooks.
	Bot        *bot.Bot
	CIService  *ci.Service
	TaskClient taskCreator // creates tasks for manual CI repair
	Warnings   *WarningStore
	Caches     *CacheStore
	// Metrics aggregates operation duration observations.
	Metrics *metrics.Store
	// HarnessModels refreshes coding-agent model inventories.
	HarnessModels *HarnessModels
	ImageRefresh  *ImageRefresh
	FakeCI        FakeCIHook // optional fake CI simulation hook for smoke/e2e tests

	GitHubAllowedUsers     []string
	GitLabAllowedUsers     []string
	GoogleAllowedUsers     []string
	GitHubWebhookSecret    []byte
	GitLabWebhookSecret    []byte
	GitHubAppAllowedOwners []string
	Pprof                  bool
}
