// app settings schema v1: session secret, OAuth signing key, Tailscale API key and tags

// Package v1 defines version 1 of the independent app startup settings file schema.
package v1

// Settings stores session and OAuth signing secrets and the Tailscale API
// access token and node tags an administrator saved.
type Settings struct {
	SessionSecret string `json:"sessionSecret,omitempty"`

	// TODO: Move the OAuth fields below into an oauth section.

	OAuthPrivateKeyPEM string `json:"mcpOAuthPrivateKeyPEM,omitempty"`
	OAuthKeyID         string `json:"mcpOAuthKeyID,omitempty"`
	TailscaleAPIKey    string `json:"tailscaleAPIKey,omitempty"`
	// TailscaleTags are the node tags of new tasks; empty means tag:caic.
	TailscaleTags []string `json:"tailscaleTags,omitempty"`
}
