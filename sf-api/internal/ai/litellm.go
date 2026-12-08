package ai

// The litellm provider: the same gateway as litellm-oidc-pkjwt, without the
// OIDC authentication. The connection's standard picks OpenAI's
// chat-completions or Anthropic's messages, at the address OIDCEndpoint builds,
// and the bodies, tool calls and answers go through askOpenAI and askAnthropic
// unchanged.
//
// The API key is optional. When set it travels as `Authorization: Bearer`
// for both standards - what a LiteLLM proxy expects, Anthropic's included -
// and without one there is no Authorization header at all: the gateway needs
// none, or takes its authentication through the connection's extra headers.

import (
	"context"
	"strings"

	"strong-fish-api/internal/models"
)

// LiteLLMAuth is the headers that authenticate a litellm call: the optional
// Bearer, plus anthropic-version for the Anthropic standard.
func LiteLLMAuth(standard, apiKey string) map[string]string {
	headers := map[string]string{}
	if key := strings.TrimSpace(apiKey); key != "" {
		headers["Authorization"] = "Bearer " + key
	}
	if standard == models.AIFormatAnthropic {
		headers["anthropic-version"] = "2023-06-01"
	}
	return headers
}

// askLiteLLM asks the gateway through the adapter of the connection's standard.
func (c *Client) askLiteLLM(ctx context.Context, connection models.AIConnection,
	model string, request Request) (Response, error) {
	// The adapters append their path to the base URL: hand them the /v1 root.
	gateway := connection
	gateway.BaseURL = strings.TrimSuffix(OIDCEndpoint(connection.BaseURL, models.AIFormatOpenAI),
		"/chat/completions")
	auth := LiteLLMAuth(connection.Standard, connection.Token)
	if connection.Standard == models.AIFormatAnthropic {
		return c.askAnthropic(ctx, gateway, model, request, auth)
	}
	return c.askOpenAI(ctx, gateway, model, request, auth)
}
