// Defines the app-server wire shapes for quota reads and updates.

package codex

import (
	"errors"

	"github.com/maruel/genai/base"
	"github.com/maruel/genai/providers/codex"
)

// TODO: Move the quota RPC constants and the read and notification DTOs to
// genai's Codex package after it releases support for unreported usage and
// preserves absent spend-control status separately from false. Keep the task
// runtime probe and recovery policy in caic.

const (
	requestConfigRead        codex.RequestMethod = "config/read"
	requestAccountRateLimits codex.RequestMethod = "account/rateLimits/read"
)

var errRuntimeQuotaUnavailable = errors.New("no matching Codex subscription quota")

type quotaConfigParams struct {
	CWD string `json:"cwd"`
}

type quotaConfigResponse struct {
	Config *quotaConfig `json:"config"`
}

type quotaConfig struct {
	ModelProvider  string `json:"model_provider"`
	OpenAIBaseURL  string `json:"openai_base_url"`
	ChatGPTBaseURL string `json:"chatgpt_base_url"`
}

type quotaAccountResponse struct {
	OrdinaryUsageAllowed bool                            `json:"ordinaryUsageAllowed"`
	AccountID            string                          `json:"accountId"`
	RateLimits           quotaAccountSnapshot            `json:"rateLimits"`
	RateLimitsByLimitID  map[string]quotaAccountSnapshot `json:"rateLimitsByLimitId"`
}

type quotaAccountSnapshot struct {
	LimitID              string                           `json:"limitId"`
	Primary              *quotaAccountWindow              `json:"primary"`
	Secondary            *quotaAccountWindow              `json:"secondary"`
	IndividualLimit      *codex.SpendControlLimitSnapshot `json:"individualLimit"`
	SpendControlReached  *bool                            `json:"spendControlReached"`
	RateLimitReachedType codex.RateLimitReachedType       `json:"rateLimitReachedType"`
}

type codexRateLimitsUpdatedNotification struct {
	RateLimits quotaAccountSnapshot `json:"rateLimits"`
}

type quotaAccountWindow struct {
	UsedPercent        *int       `json:"usedPercent"`
	WindowDurationMins int64      `json:"windowDurationMins"`
	ResetsAt           base.TimeS `json:"resetsAt"`
}
