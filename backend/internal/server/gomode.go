// Go Mode service compatibility settings served by caic.

package server

import (
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	"github.com/gomodedev/gomode"
	"github.com/gomodedev/gomode/mcp"
	"github.com/gomodedev/gomode/voicegateway/voicertc"
)

const (
	goModeServiceCaic             = "caic"
	goModeTasksGroupName          = "tasks"
	goModeTasksGroupDescription   = "caic coding-agent task management: create, monitor, answer, and control tasks."
	goModeAPIVersion              = 1
	goModeBridge                  = 3
	goModeEmbeddedVoiceGatewayURL = "/"
	goModeVoiceTokenEndpoint      = "/api/caic/v2/voice/token" //nolint:gosec // HTTP route, not a credential.
)

func newGoModeSettings(version string, gateway *VoiceGatewayConfig, bridge *voicertc.Bridge, authRequired bool) gomode.Settings {
	return gomode.Settings{
		Service:        goModeServiceCaic,
		ServiceVersion: version,
		APIVersion:     goModeAPIVersion,
		WebShell: gomode.WebShellSettings{
			BridgeVersion: goModeBridge,
			ToolGroups:    newGoModeToolGroups(authRequired),
			VoiceGateway:  newGoModeVoiceGatewaySettings(gateway, bridge),
		},
	}
}

// newGoModeToolGroups returns the MCP tool groups the shell can activate. caic
// exposes a single group today; the list shape lets the shell host more groups
// (skills) without a manifest contract change.
func newGoModeToolGroups(authRequired bool) []gomode.ToolGroup {
	return []gomode.ToolGroup{
		{
			Name:            goModeTasksGroupName,
			Description:     goModeTasksGroupDescription,
			Endpoint:        "/api/caic/v1/mcp",
			ProtocolVersion: mcp.ProtocolVersion,
			AuthRequired:    authRequired,
		},
	}
}

func newGoModeVoiceGatewaySettings(gateway *VoiceGatewayConfig, bridge *voicertc.Bridge) gomode.VoiceGatewaySettings {
	settings := gomode.VoiceGatewaySettings{Required: false}
	switch voiceGatewayMetadata(gateway, bridge).Mode {
	case v2.VoiceGatewayModeEmbedded:
		settings.URL = goModeEmbeddedVoiceGatewayURL
		settings.AuthRequired = false
	case v2.VoiceGatewayModeExternal:
		settings.URL = gateway.URL
		settings.AuthRequired = true
		settings.TokenEndpoint = goModeVoiceTokenEndpoint
	case v2.VoiceGatewayModeDisabled:
	}
	return settings
}
