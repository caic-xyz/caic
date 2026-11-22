// External voice gateway token minting and Go Mode voice gateway metadata.

package server

import (
	"encoding/json/v2"
	"errors"
	"net/http"
	"time"

	"github.com/caic-xyz/caic/backend/internal/auth"
	v1 "github.com/caic-xyz/caic/backend/internal/server/api/v1"
	"github.com/gomodedev/gomode"
	"github.com/gomodedev/gomode/oauth"
	"github.com/gomodedev/gomode/voicegateway"
	voicev2 "github.com/gomodedev/gomode/voicegateway/api/v2"
	"github.com/gomodedev/gomode/voicegateway/voicertc"
	"github.com/maruel/apisdkgen/apidto"
)

// voiceTokenIssuer mints a narrow OAuth access token for the external gateway.
type voiceTokenIssuer interface {
	IssueNarrowToken(user oauth.User, audience, scope string, ttl time.Duration) (string, error)
}

// voiceTokenHandler serves the external gateway token endpoint. The route is
// registered only in external gateway mode, so the handler assumes it.
func voiceTokenHandler(gateway *VoiceGatewayConfig, issuer voiceTokenIssuer) http.HandlerFunc {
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
		subject := oauth.User{ID: user.ID, Username: user.ID, Authority: accountAuthority(user.AccountEpoch)}
		token, err := issueVoiceToken(gateway, issuer, subject)
		if err != nil {
			httpLogger(r.Context()).ErrorContext(r.Context(), "issue voice gateway token", "err", err)
			http.Error(w, "voice token unavailable", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.MarshalWrite(w, voicev2.ServiceAuthorization{
			Kind:       goModeServiceCaic,
			InstanceID: gateway.InstanceID,
			BaseURL:    gateway.Issuer,
			Token:      token,
		}); err != nil {
			httpLogger(r.Context()).WarnContext(r.Context(), "write voice gateway token", "err", err)
		}
	}
}

// issueVoiceToken mints the external gateway token for subject: a narrow OAuth
// 2.0 access token when configured, otherwise the transitional scoped Ed25519
// token.
func issueVoiceToken(gateway *VoiceGatewayConfig, issuer voiceTokenIssuer, subject oauth.User) (string, error) {
	if gateway.TokenMode == VoiceTokenModeOAuth {
		if issuer == nil {
			return "", errors.New("OAuth authorization server is not configured")
		}
		return issuer.IssueNarrowToken(subject, gomode.ScopedTokenAudience, voicegateway.DefaultVoiceScope, 5*time.Minute)
	}
	claims := &gomode.ScopedTokenClaims{
		ServiceKind:       goModeServiceCaic,
		ServiceInstanceID: gateway.InstanceID,
		BackendOrigin:     gateway.Issuer,
		Subject:           subject.ID,
		Capabilities:      []string{voicegateway.DefaultVoiceScope},
		Audience:          gomode.ScopedTokenAudience,
		Expiry:            apidto.FromTime(time.Now().Add(5 * time.Minute)),
	}
	return gomode.IssueServiceScopedToken(claims, gateway.SigningKey)
}

// voiceGatewayMetadata reports the gateway mode the Go Mode manifest advertises.
// Embedded mode downgrades to disabled when caic has no in-process bridge.
func voiceGatewayMetadata(gateway *VoiceGatewayConfig, bridge *voicertc.Bridge) v1.VoiceGatewayMetadata {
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
			return v1.VoiceGatewayMetadata{Mode: v1.VoiceGatewayModeDisabled}
		}
		return v1.VoiceGatewayMetadata{
			Mode:         v1.VoiceGatewayModeEmbedded,
			AuthRequired: false,
			Capabilities: []string{"voice.gatewayGeminiLive", "voice.rtcDiagnostics"},
		}
	case VoiceGatewayModeExternal:
		return v1.VoiceGatewayMetadata{
			Mode:         v1.VoiceGatewayModeExternal,
			URL:          gateway.URL,
			AuthRequired: true,
			Capabilities: []string{"voice.gatewayGeminiLive", "voice.rtcDiagnostics"},
		}
	default:
		return v1.VoiceGatewayMetadata{Mode: v1.VoiceGatewayModeDisabled}
	}
}
