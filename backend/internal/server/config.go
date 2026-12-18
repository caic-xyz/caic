// Server startup configuration and validation.

package server

import (
	"crypto/ed25519"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"strings"

	voicegatewayv2 "github.com/gomodedev/gomode/voicegateway/data/v2"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/auth"
	"github.com/caic-xyz/caic/backend/internal/runtime"
	"github.com/caic-xyz/caic/backend/internal/task/taskmgr"
	"github.com/caic-xyz/caic/backend/internal/usage"
	"github.com/gomodedev/gomode/autoupdate"
	"github.com/gomodedev/gomode/httpserver"
	"github.com/gomodedev/gomode/httpserver/geoip"
	"github.com/gomodedev/gomode/voicegateway"
)

// Config bundles values read once at startup from config.toml, environment
// variables, and CLI flags, then threaded into the server.
type Config struct {
	Version         string              // Optional display identity override for fake fixtures.
	Updater         *autoupdate.Updater // Shared by manual and scheduled updates; nil in embedded/fake hosts.
	UpdateInstalled func()              // Requests host shutdown after a committed installation.

	Dirs    DirsConfig
	Runtime RuntimeConfig
	Agent   AgentConfig
	LLM     LLMConfig
	GitHub  GitHubConfig
	GitLab  GitLabConfig
	Google  GoogleConfig
	Auth    AuthConfig
	Voice   VoiceConfig
	Debug   DebugConfig
	IPGeo   geoip.Config

	FakeCI FakeCIHook // optional fake CI simulation hook for smoke/e2e tests

	// UsageFetchers replaces auto-detected provider usage fetchers.
	// When non-nil, provider auto-detection is skipped entirely.
	// App owns these fetchers and closes those that implement [io.Closer].
	UsageFetchers []usage.ProviderFetcher
}

// Validate returns an error if the configuration is invalid.
func (c *Config) Validate() error {
	if err := c.IPGeo.Validate(); err != nil {
		return fmt.Errorf("server.%w", err)
	}
	if err := c.GitHub.Validate(); err != nil {
		return err
	}
	if err := c.GitLab.Validate(); err != nil {
		return err
	}
	if err := c.Google.Validate(); err != nil {
		return err
	}
	if err := c.Auth.Validate(); err != nil {
		return err
	}
	if err := c.Voice.Validate(); err != nil {
		return err
	}
	if c.Voice.Gateway.Mode == VoiceGatewayModeExternal && !c.Auth.externalURLIsSecure() {
		return errors.New("server.external_url must use https:// except for loopback development origins")
	}

	if !c.oauthConfigured() {
		return nil
	}
	if c.Auth.ExternalURL == "" {
		return errors.New("external_url must be set when OAuth login is configured")
	}
	if strings.EqualFold(c.Auth.ExternalURL, "auto") {
		return nil
	}
	if !c.Auth.externalURLIsSecure() {
		return errors.New("external_url must use https:// except for loopback development origins")
	}
	return nil
}

func (c *Config) oauthConfigured() bool {
	return c.GitHub.OAuthClientID != "" || c.GitLab.OAuthClientID != "" || c.Google.OAuthClientID != ""
}

// DirsConfig contains filesystem paths for persistent server state.
type DirsConfig struct {
	ConfigDir string // persistent server state, e.g. ~/.config/caic
	CacheDir  string // logs and cache files, e.g. ~/.cache/caic
}

// RuntimeConfig selects and configures task runtime provisioning.
type RuntimeConfig struct {
	TailscaleAPIKey    string               // required for Tailscale networking inside runtime instances
	ImagePruneSchedule *autoupdate.Schedule // nil disables unused md image pruning
	RepoRepackSchedule *autoupdate.Schedule // nil disables nightly large-repository repacking
	System             runtime.System       // optional runtime override for smoke/e2e tests
	Metadata           runtime.Metadata     // optional runtime metadata added to every created instance
	// SkipWarmup skips base-image warmup at startup. Used by e2e fake mode to
	// avoid pulling Docker images that aren't needed for testing.
	SkipWarmup bool
}

// AgentConfig configures coding-agent process environments.
type AgentConfig struct {
	HarnessEnv map[string][]string // per-harness KEY=VALUE env vars for runtime instances
	CoreEnv    map[string]string   // server-level KEY=VALUE env vars from [core.env]
	Backends   agent.Backends      // optional agent backend override for smoke/e2e tests
	// Relay optionally replaces the SSH relay probe for agents that the
	// backends above run outside the instance, as in e2e tests.
	Relay taskmgr.RelayReader
}

// LLMConfig configures title generation and commit-description LLM calls.
type LLMConfig struct {
	Provider string
	Model    string
	Disable  bool
}

// GitHubConfig configures GitHub API, OAuth, webhooks, and App integration.
type GitHubConfig struct {
	Token             string // PAT for GitHub API access
	OAuthClientID     string // OAuth app client ID
	OAuthClientSecret string
	OAuthAllowedUsers []string // if set, restricts login to these users; empty allows any
	WebhookSecret     []byte   // HMAC secret; enables POST /webhooks/github
	AppID             int64    // GitHub App ID; used with AppPrivateKeyPEM
	AppPrivateKeyPEM  []byte   // RSA private key PEM
	AppAllowedOwners  []string // if set, reject installs from other owners
}

// Validate returns an error if the GitHub configuration is invalid.
func (c *GitHubConfig) Validate() error {
	if (c.OAuthClientID == "") != (c.OAuthClientSecret == "") {
		return errors.New("github.oauth.client_id and github.oauth.client_secret must both be set or both be unset")
	}
	return nil
}

// GitLabConfig configures GitLab API, OAuth, and webhooks.
type GitLabConfig struct {
	Token             string // PAT; mutually exclusive with OAuthClientID
	OAuthClientID     string // OAuth app client ID; mutually exclusive with Token
	OAuthClientSecret string
	OAuthAllowedUsers []string // if set, restricts login to these users; empty allows any
	URL               string   // default "https://gitlab.com"
	WebhookSecret     []byte   // X-Gitlab-Token secret; enables POST /webhooks/gitlab
}

// Validate returns an error if the GitLab configuration is invalid.
func (c *GitLabConfig) Validate() error {
	if (c.OAuthClientID == "") != (c.OAuthClientSecret == "") {
		return errors.New("gitlab.oauth.client_id and gitlab.oauth.client_secret must both be set or both be unset")
	}
	if c.URL != "" {
		if err := validateBaseURL("gitlab.url", c.URL); err != nil {
			return err
		}
	}
	if c.Token != "" && c.OAuthClientID != "" {
		return errors.New("gitlab.token and gitlab.oauth.client_id are mutually exclusive: " +
			"remove gitlab.token when using GitLab OAuth login")
	}
	return nil
}

// GoogleConfig configures Google Sign-In, an identity-only login provider with
// no forge backing.
type GoogleConfig struct {
	OAuthClientID     string   // OAuth client ID
	OAuthClientSecret string   // OAuth client secret
	OAuthAllowedUsers []string // if set, restricts login to these emails; empty allows any
}

// Validate returns an error if the Google configuration is invalid.
func (c *GoogleConfig) Validate() error {
	if (c.OAuthClientID == "") != (c.OAuthClientSecret == "") {
		return errors.New("google.oauth.client_id and google.oauth.client_secret must both be set or both be unset")
	}
	return nil
}

// AuthConfig configures operator-owned authority and public URL state for OAuth and webhooks.
type AuthConfig struct {
	SuperAdmin string // stable provider:account-id, resolved only at startup
	// ExternalURL is the public base URL (e.g. https://caic.example.com).
	// "auto" locks the hostname from the first FQDN request.
	ExternalURL string
	// TrustedProxies contains direct reverse-proxy address prefixes whose
	// Forwarded and X-Forwarded-* origin and client-IP headers may be accepted.
	TrustedProxies []string
}

// Validate returns an error if the auth configuration is invalid.
func (c *AuthConfig) Validate() error {
	if err := auth.ValidateSuperAdmin(c.SuperAdmin); err != nil {
		return err
	}
	if _, err := c.TrustedProxyPrefixes(); err != nil {
		return err
	}
	if c.ExternalURL == "" || strings.EqualFold(c.ExternalURL, "auto") {
		return nil
	}
	if err := validateBaseURL("external_url", c.ExternalURL); err != nil {
		return err
	}
	c.normalizeExternalURL()
	return nil
}

// TrustedProxyPrefixes parses the configured trusted reverse-proxy prefixes.
func (c *AuthConfig) TrustedProxyPrefixes() ([]netip.Prefix, error) {
	return httpserver.ParseTrustedProxies(c.TrustedProxies)
}

func (c *AuthConfig) normalizeExternalURL() {
	c.ExternalURL = strings.TrimRight(c.ExternalURL, "/")
}

func (c *AuthConfig) externalURLIsSecure() bool {
	return isSecureURL(c.ExternalURL)
}

func isSecureURL(value string) bool {
	u, err := url.Parse(value)
	if err != nil {
		return false
	}
	return u.Scheme == "https" || (u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1"))
}

// VoiceConfig configures the WebRTC voice bridge.
type VoiceConfig struct {
	Gateway VoiceGatewayConfig
}

// Validate returns an error if the voice configuration is invalid.
func (c *VoiceConfig) Validate() error {
	return c.Gateway.Validate()
}

// VoiceGatewayMode describes how caic exposes voice gateway support.
type VoiceGatewayMode string

// Voice gateway support modes.
const (
	VoiceGatewayModeDisabled VoiceGatewayMode = "disabled"
	VoiceGatewayModeEmbedded VoiceGatewayMode = "embedded"
	VoiceGatewayModeExternal VoiceGatewayMode = "external"
)

// VoiceTokenMode selects the token form caic issues for an external gateway.
type VoiceTokenMode string

// External voice gateway token modes.
const (
	// VoiceTokenModeScoped issues the transitional scoped Ed25519 token.
	VoiceTokenModeScoped VoiceTokenMode = "scoped"
	// VoiceTokenModeOAuth issues a narrow OAuth 2.0 access token through caic's
	// authorization server so the gateway can verify it with discovery and JWKS.
	VoiceTokenModeOAuth VoiceTokenMode = "oauth"
)

// VoiceGatewayConfig is caic's effective reference to a voice gateway.
type VoiceGatewayConfig struct {
	Mode       VoiceGatewayMode
	URL        string
	Issuer     string
	InstanceID string
	TokenMode  VoiceTokenMode
	SigningKey ed25519.PrivateKey
	Config     voicegateway.ResolvedConfig
	WebRTC     voicegatewayv2.WebRTC
}

// Validate returns an error if the voice gateway configuration is invalid.
func (c *VoiceGatewayConfig) Validate() error {
	switch c.Mode {
	case "", VoiceGatewayModeDisabled:
		return nil
	case VoiceGatewayModeExternal:
		if c.URL == "" {
			return errors.New("voice gateway URL is required for external mode")
		}
		if err := validateBaseURL("voice gateway URL", c.URL); err != nil {
			return err
		}
		if !isSecureURL(c.URL) {
			return errors.New("voice gateway URL must use https:// except for loopback development origins")
		}
		if c.Issuer == "" || strings.EqualFold(c.Issuer, "auto") {
			return errors.New("server.external_url must be a fixed URL for an external voice gateway")
		}
		if err := validateBaseURL("server.external_url", c.Issuer); err != nil {
			return err
		}
		if c.InstanceID == "" {
			return errors.New("voice gateway instance ID is required for external mode")
		}
		switch c.TokenMode {
		case "", VoiceTokenModeScoped:
			if len(c.SigningKey) != ed25519.PrivateKeySize {
				return errors.New("voice gateway Ed25519 signing key is required for external mode with scoped tokens")
			}
		case VoiceTokenModeOAuth:
			// The OAuth authorization server owns the signing key.
		default:
			return fmt.Errorf("voice gateway token mode must be %q or %q, got %q", VoiceTokenModeScoped, VoiceTokenModeOAuth, c.TokenMode)
		}
		return nil
	case VoiceGatewayModeEmbedded:
		if err := c.WebRTC.Validate(); err != nil {
			return fmt.Errorf("voice-gateway.%w", err)
		}
		return c.Config.Validate()
	default:
		return fmt.Errorf("voice gateway mode must be %q, %q, or %q, got %q", VoiceGatewayModeDisabled, VoiceGatewayModeEmbedded, VoiceGatewayModeExternal, c.Mode)
	}
}

// DebugConfig configures optional server diagnostics.
type DebugConfig struct {
	Pprof bool // expose /debug/pprof/* endpoints
}

func validateBaseURL(name, value string) error {
	u, err := url.Parse(value)
	if err != nil || u.Host == "" {
		return fmt.Errorf("%s is not a valid URL: %q", name, value)
	}
	if u.Path != "" && u.Path != "/" {
		return fmt.Errorf("%s must not contain a path: %q", name, value)
	}
	return nil
}
