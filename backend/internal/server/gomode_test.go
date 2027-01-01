// Tests the Go Mode manifest of each voice gateway mode.

package server

import (
	"testing"

	"github.com/gomodedev/gomode/mcp"
	"github.com/gomodedev/gomode/voicegateway/voicertc"
)

func TestNewGoModeSettings(t *testing.T) {
	t.Parallel()
	got := newGoModeSettings("test", &VoiceGatewayConfig{
		Mode: VoiceGatewayModeExternal,
		URL:  "https://voice.example.com",
	}, nil, true)
	if got.Service != "caic" {
		t.Fatalf("Service = %q, want caic", got.Service)
	}
	if got.APIVersion != 1 {
		t.Fatalf("APIVersion = %d, want 1", got.APIVersion)
	}
	if got.WebShell.BridgeVersion != 3 {
		t.Fatalf("WebShell = %+v", got.WebShell)
	}
	if len(got.WebShell.ToolGroups) != 1 {
		t.Fatalf("ToolGroups = %+v, want 1", got.WebShell.ToolGroups)
	}
	if grp := got.WebShell.ToolGroups[0]; grp.Name != "tasks" || grp.Endpoint != "/api/caic/v2/mcp" || grp.ProtocolVersion != mcp.ProtocolVersion || !grp.AuthRequired {
		t.Fatalf("ToolGroup = %+v", got.WebShell.ToolGroups[0])
	}
	if got.WebShell.VoiceGateway.Required {
		t.Fatal("VoiceGateway.Required = true, want false")
	}
	if got.WebShell.VoiceGateway.URL != "https://voice.example.com" || !got.WebShell.VoiceGateway.AuthRequired {
		t.Fatalf("VoiceGateway = %+v", got.WebShell.VoiceGateway)
	}
	if err := got.Validate(); err != nil {
		t.Fatalf("Validate() error = %v", err)
	}

	embedded := newGoModeSettings("test", &VoiceGatewayConfig{Mode: VoiceGatewayModeEmbedded}, &voicertc.Bridge{}, false)
	if embedded.WebShell.VoiceGateway.URL != "/" || embedded.WebShell.VoiceGateway.AuthRequired {
		t.Fatalf("Embedded VoiceGateway = %+v", embedded.WebShell.VoiceGateway)
	}
	if embedded.WebShell.VoiceGateway.TokenEndpoint != "" {
		t.Fatalf("embedded token endpoint = %q", embedded.WebShell.VoiceGateway.TokenEndpoint)
	}
	if err := embedded.Validate(); err != nil {
		t.Fatalf("Embedded Validate() error = %v", err)
	}
}
