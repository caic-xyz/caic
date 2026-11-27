// Entry point for the caic server: parses flags, loads config, and starts the HTTP server.

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"runtime/trace"
	"strings"
	"syscall"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/lmittmann/tint"
	"github.com/mattn/go-colorable"
	"github.com/mattn/go-isatty"
	"golang.org/x/sync/errgroup"

	"github.com/caic-xyz/caic/backend/internal/app"
	"github.com/caic-xyz/caic/backend/internal/auth"
	"github.com/caic-xyz/caic/backend/internal/forge/github"
	"github.com/caic-xyz/caic/backend/internal/server"
	"github.com/gomodedev/gomode/autoupdate"
	"github.com/gomodedev/gomode/voicegateway"
)

// expandTilde replaces a leading "~/" or bare "~" with the current user's home directory.
func expandTilde(path string) (string, error) {
	if path == "~" || strings.HasPrefix(path, "~/") || strings.HasPrefix(path, `~\`) {
		home, err := os.UserHomeDir()
		if err != nil {
			return path, err
		}
		rest := strings.TrimLeft(path[1:], `/\`)
		return filepath.Join(home, rest), nil
	}
	return filepath.Abs(path)
}

// localizeAddr defaults to localhost when the address specifies a port but no
// host (e.g. ":2242" → "localhost:2242"). This avoids accidentally listening
// on all interfaces.
func localizeAddr(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return addr
	}
	if host == "" {
		return net.JoinHostPort("localhost", port)
	}
	return addr
}

func mainImpl() (err error) {
	signalCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithCancelCause(signalCtx)
	group, ctx := errgroup.WithContext(ctx)
	var watcher *fsnotify.Watcher
	var updater *autoupdate.Updater
	installed := make(chan struct{}, 1)
	defer func() {
		cancel(nil)
		err = errors.Join(err, group.Wait())
		if watcher != nil {
			err = errors.Join(err, watcher.Close())
		}
		select {
		case <-installed:
			if err == nil || isNormalShutdown(err) {
				err = errors.Join(err, updater.Restart())
			}
		default:
		}
	}()

	flag.Usage = func() {
		w := flag.CommandLine.Output()
		_, _ = fmt.Fprintf(w, `Usage: caic [flags]

caic manages multiple coding agents in parallel. Each task runs in an isolated
container with the agent communicating over SSH.

Configuration is loaded from config.toml inside the config directory
(default: ~/.config/caic/). See contrib/config.toml for a documented template.

Flags:
`)
		flag.PrintDefaults()
	}

	cfgDirFlag := flag.String("config-dir", "", "config directory (default: ~/.config/caic)")
	versionFlag := flag.Bool("version", false, "print version and exit")
	printURLFlag := flag.Bool("print-url", false, "print the server URL and exit")
	traceFlag := flag.String("trace", "", "preload a recorded task log as a terminal task, parsed by its harness (fake mode only)")
	flag.Parse()
	if *versionFlag {
		fmt.Println(autoupdate.Version())
		return nil
	}
	if args := flag.Args(); len(args) > 0 {
		return fmt.Errorf("unexpected arguments: %v", args)
	}

	// Resolve config directory: -config-dir flag > XDG default.
	cfgDir := configDir()
	if *cfgDirFlag != "" {
		d, err := expandTilde(*cfgDirFlag)
		if err != nil {
			return fmt.Errorf("config-dir: %w", err)
		}
		cfgDir = d
	}

	// Suppress log noise when only printing the URL.
	if *printURLFlag {
		slog.SetLogLoggerLevel(slog.LevelError)
	}

	// Load configuration from TOML file.
	tc, err := loadTOMLConfig(cfgDir)
	if err != nil {
		return err
	}
	if tc.Core.ShellEnv && !*printURLFlag {
		if err := importShellEnvironment(ctx); err != nil {
			slog.WarnContext(ctx, "shell environment unavailable; using inherited environment", "err", err)
		}
	}
	cfg, addr, root, logLevel, err := tomlToServerConfig(ctx, &tc, cfgDir)
	if err != nil {
		return err
	}
	if *printURLFlag {
		a := localizeAddr(addr)
		var lc net.ListenConfig
		ln, err := lc.Listen(ctx, "tcp", a)
		if err != nil {
			return fmt.Errorf("port %s is not available (already in use?)", a)
		}
		_ = ln.Close()
		fmt.Printf("http://%s\n", a)
		return nil
	}

	// Validate geo_db file exists if explicitly set in config.
	if tc.Server.GeoDB != "" {
		if _, err := os.Stat(cfg.IPGeo.DB); err != nil {
			return fmt.Errorf("geo_db file not found at %q: %w", cfg.IPGeo.DB, err)
		}
	}

	if root, err = expandTilde(root); err != nil {
		return err
	}
	for _, p := range []*string{&tc.Debug.CPUProfile, &tc.Debug.Trace, &tc.Debug.MemProfile} {
		if *p == "" {
			continue
		}
		if *p, err = expandTilde(*p); err != nil {
			return fmt.Errorf("debug path: %w", err)
		}
	}

	log := initLogging(logLevel, tc.Debug.NoLogTime)

	// File-based profiling: CPU, heap, and execution trace.
	if tc.Debug.CPUProfile != "" {
		f, err := os.Create(tc.Debug.CPUProfile)
		if err != nil {
			return fmt.Errorf("create CPU profile: %w", err)
		}
		defer func() { _ = f.Close() }()
		if err := pprof.StartCPUProfile(f); err != nil {
			return fmt.Errorf("start CPU profile: %w", err)
		}
		defer pprof.StopCPUProfile()
		slog.InfoContext(ctx, "CPU profiling enabled", "file", tc.Debug.CPUProfile)
	}
	if tc.Debug.Trace != "" {
		f, err := os.Create(tc.Debug.Trace)
		if err != nil {
			return fmt.Errorf("create trace: %w", err)
		}
		defer func() { _ = f.Close() }()
		if err := trace.Start(f); err != nil {
			return fmt.Errorf("start trace: %w", err)
		}
		defer trace.Stop()
		trace.Log(ctx, "trace", "started")
		slog.InfoContext(ctx, "execution trace enabled", "file", tc.Debug.Trace)
	}
	if tc.Debug.MemProfile != "" {
		defer func() {
			runtime.GC()
			f, err := os.Create(tc.Debug.MemProfile)
			if err != nil {
				slog.ErrorContext(ctx, "create heap profile", "err", err)
				return
			}
			if err := pprof.WriteHeapProfile(f); err != nil {
				slog.ErrorContext(ctx, "write heap profile", "err", err)
			} else {
				slog.InfoContext(ctx, "heap profile written", "file", tc.Debug.MemProfile)
			}
			_ = f.Close()
		}()
	}

	slog.InfoContext(ctx, "gemini", "apikey", auth.MaskedToken(coreEnvOrDefault(cfg.Agent.CoreEnv, "GEMINI_API_KEY")))
	slog.InfoContext(ctx, "tailscale", "apikey", auth.MaskedToken(cfg.Runtime.TailscaleAPIKey))
	slog.InfoContext(ctx, "LLM", "provider", cfg.LLM.Provider, "model", cfg.LLM.Model)

	if err := cfg.Validate(); err != nil {
		return err
	}
	if isFakeMode {
		return serveFake(ctx, log, addr, cfg, *traceFlag)
	}
	addr = localizeAddr(addr)

	// Open the listener early to detect port conflicts before lengthy
	// initialisation (container discovery, repo scanning, etc.).
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", addr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", addr, err)
	}
	defer func() { _ = ln.Close() }()
	slog.InfoContext(ctx, "port acquired", "addr", ln.Addr())

	// Exit when executable or config is modified (systemd/launchd restarts the service).
	watcher, err = watchForRestart(ctx, cancel, group, cfgDir)
	if err != nil {
		return fmt.Errorf("failed to set up file watcher: %w", err)
	}
	// Construct even when scheduling is disabled to clean up committed Windows replacements.
	sched, err := autoUpdateSchedule(&tc)
	if err != nil {
		return err
	}
	binary := "caic"
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	updater, err = autoupdate.New(autoupdate.Config{
		Repository: "caic-xyz/caic", CurrentVersion: autoupdate.Version(), Binary: binary,
		ArchiveName: releaseArchiveName,
		Client:      github.NewClient(cfg.GitHub.Token, http.DefaultTransport).HTTPClient,
		Log:         log,
	})
	if err != nil {
		return err
	}
	cfg.Updater = updater
	cfg.UpdateInstalled = func() {
		installed <- struct{}{}
		cancel(nil)
	}
	if sched != nil {
		group.Go(func() error {
			version, updateErr := updater.Run(ctx, *sched)
			if version != "" {
				cfg.UpdateInstalled()
			}
			if updateErr != nil && !errors.Is(updateErr, context.Canceled) {
				return updateErr
			}
			return nil
		})
	}
	err = serveHTTP(ctx, log, ln, root, cfg)
	return errors.Join(err, context.Cause(ctx))
}

// releaseArchiveName selects the published archive for the running platform.
func releaseArchiveName(version string) string {
	arch := runtime.GOARCH
	ext := ".tar.gz"
	switch runtime.GOOS {
	case "darwin":
		arch = "all"
	case "windows":
		ext = ".zip"
	}
	return "caic_" + version + "_" + runtime.GOOS + "_" + arch + ext
}

// roundDur rounds d to 3 significant digits.
func roundDur(d time.Duration) time.Duration {
	if d <= 0 {
		return d
	}
	ns := int64(d)
	unit := int64(1)
	for ns/unit >= 1000 {
		unit *= 10
	}
	return time.Duration((ns + unit/2) / unit * unit)
}

// initLogging configures slog with tint for colored, concise output.
// Timestamps are omitted when noLogTime is true, and zero-value
// attributes are dropped.
func initLogging(level string, noLogTime bool) *slog.Logger {
	ll := &slog.LevelVar{}
	switch level {
	case "debug":
		ll.Set(slog.LevelDebug)
	case "info":
		// default
	case "warn":
		ll.Set(slog.LevelWarn)
	case "error":
		ll.Set(slog.LevelError)
	}
	homeDir, _ := os.UserHomeDir()
	log := slog.New(tint.NewTextHandler(colorable.NewColorable(os.Stderr), &tint.Options{
		Level:      ll,
		TimeFormat: "15:04:05.000",
		NoColor:    !isatty.IsTerminal(os.Stderr.Fd()),
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			if noLogTime && a.Key == slog.TimeKey && len(groups) == 0 {
				return slog.Attr{}
			}
			val := a.Value.Any()
			skip := false
			switch t := val.(type) {
			case string:
				skip = t == ""
				if !skip && homeDir != "" && strings.HasPrefix(t, homeDir) {
					a = slog.String(a.Key, "~"+t[len(homeDir):])
				}
			case bool:
				skip = !t
			case uint64:
				skip = t == 0
			case int64:
				skip = t == 0
			case float64:
				skip = t == 0
			case time.Time:
				skip = t.IsZero()
			case time.Duration:
				skip = t == 0
				if !skip {
					a = slog.Duration(a.Key, roundDur(t))
				}
			case nil:
				skip = true
			}
			if skip {
				return slog.Attr{}
			}
			return a
		},
	}))
	slog.SetDefault(log)
	return log
}

func serveHTTP(ctx context.Context, log *slog.Logger, ln net.Listener, rootDir string, cfg *server.Config) error {
	srv, err := app.New(ctx, log, rootDir, cfg)
	if err != nil {
		return err
	}
	return srv.Serve(ctx, ln)
}

func main() {
	if err := mainImpl(); err != nil && !isNormalShutdown(err) {
		fmt.Fprintf(os.Stderr, "caic: %v\n", err)
		os.Exit(1)
	}
}

// cacheDir returns the caic log/cache directory, using $XDG_CACHE_HOME/caic/
// with a fallback to ~/.cache/caic/.
func cacheDir() string {
	base := os.Getenv("XDG_CACHE_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			home = "."
		}
		base = filepath.Join(home, ".cache")
	}
	return filepath.Join(base, "caic")
}

// configDir returns the caic config directory: $XDG_CONFIG_HOME/caic/ with a fallback
// to ~/.config/caic/.
func configDir() string {
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			home = "."
		}
		base = filepath.Join(home, ".config")
	}
	return filepath.Join(base, "caic")
}

// resolveGitHubTokenFromGH attempts to obtain a GitHub token from the gh CLI
// (gh auth token). Returns "" if the CLI is not available or fails.
func resolveGitHubTokenFromGH(ctx context.Context) string {
	ghPath, err := exec.LookPath("gh")
	if err != nil {
		return ""
	}
	out, err := exec.CommandContext(ctx, ghPath, "auth", "token").Output() //nolint:gosec // ghPath resolved via LookPath
	if err != nil {
		slog.WarnContext(ctx, "GITHUB_TOKEN", "msg", "gh CLI found but gh auth token failed", "err", err, "out", string(out))
		return ""
	}
	return strings.TrimSpace(string(out))
}

// isNormalShutdown accepts cancellation only when every error in the tree is
// cancellation. A joined watcher or cleanup failure must still exit 1.
func isNormalShutdown(err error) bool {
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		for _, e := range joined.Unwrap() {
			if !isNormalShutdown(e) {
				return false
			}
		}
		return true
	}
	if wrapped, ok := err.(interface{ Unwrap() error }); ok {
		return isNormalShutdown(wrapped.Unwrap())
	}
	return errors.Is(err, context.Canceled)
}

// watchForRestart watches the executable, config.toml, and the voice gateway
// declarations for modifications and cancels to trigger graceful shutdown when either changes. Runtime watcher
// failures cancel with an error cause so the process exits 1. Combined with
// systemd's Restart=always or launchd's KeepAlive, this enables seamless
// restarts after a rebuild or config change.
func watchForRestart(ctx context.Context, cancel context.CancelCauseFunc, group *errgroup.Group, cfgDir string) (*fsnotify.Watcher, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("get executable path: %w", err)
	}
	exe, err = filepath.EvalSymlinks(exe)
	if err != nil {
		return nil, fmt.Errorf("resolve executable path: %w", err)
	}
	configPath, err := filepath.Abs(filepath.Join(cfgDir, "config.toml"))
	if err != nil {
		return nil, fmt.Errorf("resolve config path: %w", err)
	}
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, fmt.Errorf("create restart watcher: %w", err)
	}
	if err := w.Add(exe); err != nil {
		return nil, errors.Join(fmt.Errorf("watch executable: %w", err), w.Close())
	}
	// Watch the directory so config creation and rename-into-place writes work.
	configTarget := configPath
	// The voice declarations are optional, so watch their name whether or not
	// the file exists.
	voiceTarget := filepath.Join(filepath.Dir(configPath), voicegateway.ConfigFileName)
	for dir := filepath.Dir(configPath); ; dir = filepath.Dir(dir) {
		if err := w.Add(dir); err != nil {
			if !errors.Is(err, os.ErrNotExist) || dir == filepath.Dir(dir) {
				return nil, errors.Join(fmt.Errorf("watch config directory: %w", err), w.Close())
			}
			// Restart when the next missing ancestor appears. The new process
			// watches the config directory once it exists.
			configTarget = dir
			continue
		}
		break
	}
	group.Go(func() error {
		for {
			select {
			case <-ctx.Done():
				return nil
			case event, ok := <-w.Events:
				if !ok {
					if ctx.Err() == nil {
						cancel(errors.New("restart watcher closed"))
					}
					return nil
				}
				var reason string
				switch {
				case event.Name == exe:
					switch runtime.GOOS {
					case "darwin":
						// macOS replaces the binary via CREATE (rename-into-place).
						if !event.Has(fsnotify.Create) {
							continue
						}
					default:
						if !event.Has(fsnotify.Write) && !event.Has(fsnotify.Chmod) {
							continue
						}
					}
					reason = "executable modified"
				case filepath.Clean(event.Name) == configTarget, filepath.Clean(event.Name) == voiceTarget:
					if event.Op&(fsnotify.Create|fsnotify.Write|fsnotify.Remove|fsnotify.Rename) == 0 {
						continue
					}
					reason = "config path modified"
				default:
					continue
				}
				slog.InfoContext(ctx, "shutdown", "reason", reason, "ev", event)
				cancel(nil)
				return nil
			case err, ok := <-w.Errors:
				if !ok {
					if ctx.Err() == nil {
						cancel(errors.New("restart watcher stopped"))
					}
					return nil
				}
				cancel(fmt.Errorf("watch restart: %w", err))
				return nil
			}
		}
	})
	return w, nil
}
