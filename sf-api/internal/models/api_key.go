package models

import (
	"strings"
	"time"
)

// ApiKey lets a member authenticate a script - or the mobile app, enrolled by
// scanning a QR code - with the X-Api-Key header instead of a JWT. KeyHash is
// the sha256 of the plaintext token; the plaintext only ever exists in the
// response to the call that created it (see ApiKeyCreated).
type ApiKey struct {
	ID          string     `json:"id"`
	UserID      string     `json:"userId"`
	KeyHash     string     `json:"-"`
	Description string     `json:"description"`
	ExpiresAt   *time.Time `json:"expiresAt,omitempty"`
	CreatedAt   time.Time  `json:"createdAt"`
	UpdatedAt   time.Time  `json:"updatedAt"`
}

// ApiKeyCreated is returned only from the create endpoint: it is the one and
// only time Token is available, so a client that means to keep it has to keep
// it now.
type ApiKeyCreated struct {
	ID          string     `json:"id"`
	Description string     `json:"description"`
	ExpiresAt   *time.Time `json:"expiresAt,omitempty"`
	CreatedAt   time.Time  `json:"createdAt"`
	Token       string     `json:"token"`
}

// ToolKeyPrefix names the short-lived keys the AI assistant mints for its own
// tool calls: one per chat prompt, "ai-agent-" + 6 random [a-z0-9], valid for
// SF_AI_TOOL_KEY_TTL_HOURS and deleted as soon as the answer is done. They are
// listed like any key (the member may revoke one mid-prompt), and a member
// cannot create a key under this prefix, so the prefix alone says a key is the
// assistant's.
const ToolKeyPrefix = "ai-agent-"

// ToolKeyPattern is the exact shape of an assistant key's description (a SQL
// regular expression), so a purge only ever touches keys the assistant minted.
const ToolKeyPattern = "^ai-agent-[a-z0-9]{6}$"

// PromptKeyName names the key of the external prompt (GET /v1/ai/prompt-template).
// It is reserved: opening a new prompt expires the previous key of this name.
const PromptKeyName = "sf-mcp-prompt"

// IsPromptKeyName reports whether description is the reserved PromptKeyName.
func IsPromptKeyName(description string) bool {
	return strings.EqualFold(strings.TrimSpace(description), PromptKeyName)
}
