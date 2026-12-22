// External voice gateway token minting and Go Mode voice gateway metadata.

package server

import (
	"net/http"

	"github.com/caic-xyz/caic/backend/internal/auth"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	"github.com/gomodedev/gomode/oauth"
	"github.com/gomodedev/gomode/voicegateway"
	"github.com/gomodedev/gomode/voicegateway/voicertc"
)

// newVoiceTokenIssuer constructs the shared [voicegateway.TokenIssuer] for caic's
// external voice gateway configuration.
func newVoiceTokenIssuer(gateway *VoiceGatewayConfig, oauthIssuer voicegateway.NarrowTokenIssuer) (*voicegateway.TokenIssuer, error) {
	if gateway.TokenMode == voicegateway.TokenModeOAuth {
		return voicegateway.NewOAuthTokenIssuer(goModeServiceCaic, gateway.InstanceID, gateway.Issuer, oauthIssuer)
	}
	return voicegateway.NewScopedTokenIssuer(goModeServiceCaic, gateway.InstanceID, gateway.Issuer, gateway.SigningKey)
}

// voiceTokenHandler serves the external gateway token endpoint. The route is
// registered only in external gateway mode, so the handler assumes it.
func voiceTokenHandler(gateway *VoiceGatewayConfig, oauthIssuer voicegateway.NarrowTokenIssuer) http.HandlerFunc {
	issuer, issuerErr := newVoiceTokenIssuer(gateway, oauthIssuer)
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Context().Err() != nil {
			http.Error(w, "account request ended", http.StatusUnauthorized)
			return
		}
		user, ok := auth.UserFromContext(r.Context())
		if !ok {
			http.Error(w, "authentication required", http.StatusUnauthorized)
			return
		}
		if issuerErr != nil {
			httpLogger(r.Context()).ErrorContext(r.Context(), "issue voice gateway token", "err", issuerErr)
			http.Error(w, "voice token unavailable", http.StatusInternalServerError)
			return
		}
		subject := oauth.User{ID: user.ID, Username: user.ID, Authority: accountAuthority(user.AccountEpoch)}
		issuer.ServeToken(httpLogger(r.Context()), w, r, subject)
	}
}

// voiceGatewayMetadata reports the gateway mode the Go Mode manifest advertises.
// Embedded mode downgrades to disabled when caic has no in-process bridge.
func voiceGatewayMetadata(gateway *VoiceGatewayConfig, bridge *voicertc.Bridge) v2.VoiceGatewayMetadata {
	mode := gateway.Mode
	if mode == "" {
		mode = VoiceGatewayModeDisabled
		if bridge != nil {
			mode = VoiceGatewayModeEmbedded
		}
	}
	switch mode {
	case VoiceGatewayModeEmbedded:
		if bridge == nil {
			return v2.VoiceGatewayMetadata{Mode: v2.VoiceGatewayModeDisabled}
		}
		return v2.VoiceGatewayMetadata{
			Mode:         v2.VoiceGatewayModeEmbedded,
			AuthRequired: false,
			Capabilities: []string{"voice.gatewayGeminiLive"},
		}
	case VoiceGatewayModeExternal:
		return v2.VoiceGatewayMetadata{
			Mode:         v2.VoiceGatewayModeExternal,
			URL:          gateway.URL,
			AuthRequired: true,
			Capabilities: []string{"voice.gatewayGeminiLive"},
		}
	default:
		return v2.VoiceGatewayMetadata{Mode: v2.VoiceGatewayModeDisabled}
	}
}
