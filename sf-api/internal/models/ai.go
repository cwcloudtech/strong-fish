package models

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// The wire formats a provider can speak.
//
// Three cover every vendor worth naming, which is why the catalogue stores one
// of these rather than a vendor: what differs between OpenAI, Mistral,
// DeepSeek, OpenRouter, a LiteLLM and an Ollama is the address, not the
// protocol. Only Claude and Gemini need a format of their own. The fourth is
// not a vendor at all.
const (
	AIFormatOpenAI    = "openai"
	AIFormatAnthropic = "anthropic"
	AIFormatGemini    = "gemini"
	// AIFormatCWCloud is CWCloud's own prompt API (CWAI), which is a layer
	// over the vendors rather than one of them: one key reaches whichever
	// adapters the CWCloud account is granted, and the model is named in an
	// `adapter` field. It takes this app's tools like the vendors' formats
	// do, as long as `tools` is always sent (see ai.askCWCloud).
	AIFormatCWCloud = "cwcloud"
	// AIFormatOIDC is an AI gateway (typically LiteLLM) behind an OIDC
	// authorization server: a Bearer access token obtained by the client
	// credentials grant with a private_key_jwt assertion, then OpenAI's or
	// Anthropic's API as the connection's standard says (see AIOIDCSettings).
	AIFormatOIDC = "litellm-oidc-pkjwt"
	// AIFormatLiteLLM is the same gateway without the OIDC authentication:
	// OpenAI's or Anthropic's API as the connection's Standard says, with an
	// optional API key sent as a Bearer (no Authorization header without one).
	AIFormatLiteLLM = "litellm"
)

// AIOIDCSettings is how a litellm-oidc-pkjwt connection gets its access token,
// and which API the gateway speaks.
//
// Credentials and P12Password are write-only, like a connection's token: set
// through the form, never sent back, only the two "set" flags are.
type AIOIDCSettings struct {
	// Standard is the API flavour of the gateway: openai or anthropic.
	Standard string `json:"standard"`
	// TokenURL is the OIDC token endpoint, also the assertion audience.
	// Optional: blank sends the signed JWT (aud = base URL) as the Bearer.
	TokenURL string `json:"tokenUrl"`
	// ClientID and KeyID may be blank when the credentials JSON carries them.
	ClientID string `json:"clientId,omitempty"`
	KeyID    string `json:"keyId,omitempty"`
	// Scopes, space or comma separated; blank sends none (or the JSON's).
	Scopes string `json:"scopes,omitempty"`
	// Credentials is one pasted value: a PKCS#12 bundle in base64, a
	// credentials JSON, or a PEM private key - detected, not declared.
	Credentials    string `json:"-"`
	P12Password    string `json:"-"`
	CredentialsSet bool   `json:"credentialsSet"`
	P12PasswordSet bool   `json:"p12PasswordSet"`
}

// AIHeader is one extra HTTP header of a connection. Value may be a secret
// (a gateway's key), so it is write-only: never sent back, only HasValue is.
type AIHeader struct {
	Name     string `json:"name"`
	Value    string `json:"-"`
	HasValue bool   `json:"hasValue"`
}

// MaxAIHeaders is how many extra headers a connection may carry.
const MaxAIHeaders = 20

// reservedAIHeaders are the headers the API sets itself on a model call: an
// extra header can never replace the authentication or the content type.
var reservedAIHeaders = map[string]bool{
	"authorization":     true,
	"x-api-key":         true,
	"x-goog-api-key":    true,
	"anthropic-version": true,
	"content-type":      true,
	"accept":            true,
	"x-auth-token":      true,
}

// ErrInvalidAIHeaders is a list of extra headers that cannot be sent.
var ErrInvalidAIHeaders = errors.New("invalid headers")

// isHeaderToken reports whether name is an RFC 7230 token (a field name).
func isHeaderToken(name string) bool {
	if name == "" {
		return false
	}
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case strings.ContainsRune("!#$%&'*+-.^_`|~", r):
		default:
			return false
		}
	}
	return true
}

// ValidateAIHeaders refuses extra headers that cannot or must not be sent:
// too many, an empty or invalid name, a duplicate (case-insensitive), a header
// the API sets itself, or a value carrying a line break. The error names the
// header, never its value.
func ValidateAIHeaders(headers []AIHeader) error {
	if len(headers) > MaxAIHeaders {
		return fmt.Errorf("%w: at most %d headers", ErrInvalidAIHeaders, MaxAIHeaders)
	}
	seen := map[string]bool{}
	for _, header := range headers {
		name := header.Name
		if !isHeaderToken(name) {
			return fmt.Errorf("%w: %q is not a valid header name", ErrInvalidAIHeaders, name)
		}
		lower := strings.ToLower(name)
		if reservedAIHeaders[lower] {
			return fmt.Errorf("%w: %s is set by the application and cannot be overridden",
				ErrInvalidAIHeaders, name)
		}
		if seen[lower] {
			return fmt.Errorf("%w: %s is listed twice", ErrInvalidAIHeaders, name)
		}
		seen[lower] = true
		if strings.ContainsAny(header.Value, "\r\n") {
			return fmt.Errorf("%w: the value of %s contains a line break", ErrInvalidAIHeaders, name)
		}
	}
	return nil
}

// IsValidAIStandard reports whether standard is an API a gateway may speak.
func IsValidAIStandard(standard string) bool {
	return standard == AIFormatOpenAI || standard == AIFormatAnthropic
}

// AIProviderInfo is one row of the provider catalogue (see the ai_providers
// table): where a provider lives, how to talk to it, and what it serves.
//
// Data rather than code. A vendor renames a model, an operator points the
// whole deployment at a gateway, a new OpenAI-compatible service appears -
// none of that should be a release, and none of it is anything this API has
// to understand beyond the format.
type AIProviderInfo struct {
	Name string `json:"name"`
	// Label is what a picker shows. Vendor branding, so it is the same in
	// every language and is not in the dictionaries.
	Label  string `json:"label"`
	Format string `json:"format"`
	// BaseURL and DefaultModel are a starting point offered to the member,
	// never imposed: pointing a connection at a local gateway is the reason
	// both fields are editable.
	BaseURL      string `json:"defaultUrl"`
	DefaultModel string `json:"defaultModel"`
	// Models are the names to suggest. A suggestion, never a constraint - a
	// vendor ships a model the day before this table hears about it, and a
	// form that refuses it would be a form nobody can use.
	Models []string `json:"models"`
	// KeyHint is what this provider's key looks like, for the form's
	// placeholder - an empty box tells a member nothing about what to paste.
	KeyHint string `json:"keyHint,omitempty"`
}

// Roles on a connection.
//
// Two, not storage's three: there is no reading a connection without spending
// it, so "may look at it" is not a thing worth granting.
const (
	AIRoleOwner = "owner"
	AIRoleUser  = "user"
)

// IsValidAIRole reports whether role is one an owner may grant.
func IsValidAIRole(role string) bool { return role == AIRoleUser }

// CanUseAI reports whether role may ask the model.
func CanUseAI(role string) bool { return role == AIRoleOwner || role == AIRoleUser }

// DefaultMaxTokens is how long an answer may run when a subscription carries no
// ceiling of its own. A full fitness read - steps, cardio, body composition,
// bar speed and the coaching note at the end - runs long, and a lower cap cut
// answers off mid-sentence; this leaves room for the whole answer while still
// stopping a runaway model from spending a budget in one question. It is the
// value a new subscription is given and the one an older one is backfilled to.
const DefaultMaxTokens = 4096

// MaxMaxTokens is the largest ceiling the form and the API will accept, so a
// slipped digit cannot turn one question into a bill.
const MaxMaxTokens = 32000

// AIConnection is one account's access to a model.
type AIConnection struct {
	ID      string `json:"id"`
	OwnerID string `json:"ownerId"`
	// Name is what the member calls it - "my Mistral key", "the club's
	// LiteLLM". Blank falls back to the provider's name on screen.
	Name     string `json:"name,omitempty"`
	Provider string `json:"provider"`
	// Format is the provider's wire protocol, read from the catalogue when a
	// connection is about to be spent. Blank everywhere else: it is not the
	// member's to set, and a client has no use for it.
	Format  string `json:"-"`
	BaseURL string `json:"baseUrl"`
	Model   string `json:"model,omitempty"`
	// MaxTokens caps one answer from this subscription - how long a reply may
	// run before the provider stops it. Per connection because a member on a
	// cheap local model and a member on a large hosted one want different
	// ceilings; zero means the deployment default (DefaultMaxTokens).
	MaxTokens int `json:"maxTokens,omitempty"`
	// Token is write-only. It is set through the form and never sent back:
	// what a client needs to render is whether one is stored, not what it is.
	Token string `json:"-"`
	// HasToken is that answer, so a form can say "a key is saved" and offer
	// to replace it rather than showing a blank field that would wipe it.
	HasToken bool `json:"hasToken"`
	// OIDC is set on litellm-oidc-pkjwt connections, which authenticate
	// with these settings instead of Token.
	OIDC *AIOIDCSettings `json:"oidc,omitempty"`
	// Standard is the API a litellm gateway speaks: openai or anthropic. Set on
	// litellm connections only (an OIDC one keeps it in OIDC.Standard).
	Standard string `json:"standard,omitempty"`
	// Headers are extra HTTP headers sent with every call to the model API of
	// this connection (a gateway's own key, a tenant or tracing header). Their
	// values are write-only like the token: only the names and HasValue
	// leave the API.
	Headers []AIHeader `json:"headers,omitempty"`
	// Role is the caller's own role, filled in by the queries that read a
	// connection for somebody.
	Role      string    `json:"role,omitempty"`
	OwnerName string    `json:"ownerName,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// Configured reports whether this connection has enough to attempt a call. A
// shape check, not a reachability one: the first question is what finds out
// whether the key actually works.
func (c AIConnection) Configured() bool {
	if strings.TrimSpace(c.Provider) == "" || strings.TrimSpace(c.BaseURL) == "" {
		return false
	}
	if c.Format == AIFormatOIDC || c.Provider == AIFormatOIDC {
		return c.OIDC != nil && strings.TrimSpace(c.OIDC.Credentials) != ""
	}
	if c.IsLiteLLM() {
		// The API key is optional: a gateway may need none, or take its
		// authentication through an extra header.
		return true
	}
	return strings.TrimSpace(c.Token) != ""
}

// IsLiteLLM reports whether c is a plain litellm connection (no OIDC), whose
// API key is optional.
func (c AIConnection) IsLiteLLM() bool {
	return c.Format == AIFormatLiteLLM || (c.Format == "" && c.Provider == AIFormatLiteLLM)
}

// StripSecrets drops every credential before a connection leaves the API,
// keeping only the flags saying which are stored.
func (c *AIConnection) StripSecrets() {
	c.Token = ""
	for i := range c.Headers {
		c.Headers[i].Value = ""
	}
	if c.OIDC != nil {
		c.OIDC.Credentials = ""
		c.OIDC.P12Password = ""
	}
}

// AIGrant is one line of a connection's access list, as its owner reads it.
type AIGrant struct {
	UserID    string    `json:"userId"`
	Name      string    `json:"name"`
	Handle    string    `json:"handle,omitempty"`
	Picture   string    `json:"picture,omitempty"`
	Role      string    `json:"role"`
	CreatedAt time.Time `json:"createdAt"`
}

// ChatMessage is one turn of a conversation, in the shape cwclock's web agent
// uses - role plus message, rather than the provider-specific "content" shapes
// underneath.
type ChatMessage struct {
	Role    string `json:"role"`
	Message string `json:"message"`
}

// Chat roles.
const (
	ChatRoleUser      = "user"
	ChatRoleAssistant = "assistant"
	ChatRoleSystem    = "system"
)

// SessionFeedback is what the model said about one session, as stored.
//
// Kept rather than regenerated on every visit: the answer costs money, two
// askings of the same question give two different readings, and a member
// should be able to come back in March to what it told them. Deleting it is
// how you ask for a new one.
type SessionFeedback struct {
	ID           string `json:"id"`
	AssignmentID string `json:"assignmentId"`
	DayID        string `json:"dayId"`
	AuthorID     string `json:"authorId"`
	AuthorName   string `json:"authorName,omitempty"`
	Content      string `json:"content"`
	// Provider and Model say what produced it, so a reading from a small
	// local model is not later mistaken for one from a large hosted one, and
	// Connection names the subscription that paid - what the credit line
	// under the reading says.
	Provider   string    `json:"provider,omitempty"`
	Model      string    `json:"model,omitempty"`
	Connection string    `json:"connection,omitempty"`
	CreatedAt  time.Time `json:"createdAt"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

// AIConversation is a thread of questions and answers.
//
// Shaped on cwcloud's prompt_list: a title derived from the first question,
// and the exchanges under it.
type AIConversation struct {
	ID string `json:"id"`
	// OwnerID is whose thread it is, which a shared read does not disclose.
	OwnerID string `json:"ownerId,omitempty"`
	Title   string `json:"title"`
	// Shared is whether a link exists. The token itself only goes out once,
	// in the response to sharing it, and to the owner asking for it back -
	// a list of everybody's conversations carrying their share tokens would
	// be a list of readable links.
	Shared     bool   `json:"shared"`
	ShareToken string `json:"shareToken,omitempty"`
	// ShareURL is that token as the link to hand somebody, filled in by the
	// API so a client does not have to know how a shared thread is addressed.
	ShareURL  string       `json:"shareUrl,omitempty"`
	Exchanges []AIExchange `json:"exchanges,omitempty"`
	// Count is how many exchanges it holds, for a list that shows the thread
	// without loading it.
	Count     int       `json:"count"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// AIExchange is one question and the answer it got.
type AIExchange struct {
	ID       string `json:"id"`
	Question string `json:"question"`
	Answer   string `json:"answer"`
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`
	// Connection is the subscription it was spent on, as it was named at the
	// time: with a picker above the thread, two answers in one conversation
	// can come from two different keys and two different models.
	Connection string `json:"connection,omitempty"`
	// Usage is what the provider reported spending, kept so somebody lending
	// a key can see where it went.
	Usage     map[string]any `json:"usage,omitempty"`
	CreatedAt time.Time      `json:"createdAt"`
}

// AIConversationTitle is what a thread is called before anybody renames it: the
// first question, cut at a word boundary.
//
// Derived rather than asked for. Nobody titles a conversation they are about
// to have, and a list of "New chat" tells a member nothing about which one to
// open.
func AIConversationTitle(question string) string {
	const limit = 60
	title := strings.Join(strings.Fields(question), " ")
	if title == "" {
		return "New conversation"
	}
	if len(title) <= limit {
		return title
	}
	cut := strings.LastIndex(title[:limit], " ")
	if cut < 20 {
		cut = limit
	}
	return strings.TrimSpace(title[:cut]) + "..."
}

// HealthFeedback is what the model said about a member's health data.
//
// Replaced rather than accumulated: the subject is a rolling ninety-day
// window, so an old reading of it is not a second record but a stale one.
type HealthFeedback struct {
	ID string `json:"id"`
	// Source is the device account it was read from - google_health,
	// withings - as against Provider, which is the AI vendor.
	Source     string `json:"source"`
	Content    string `json:"content"`
	Provider   string `json:"provider,omitempty"`
	Model      string `json:"model,omitempty"`
	Connection string `json:"connection,omitempty"`
	// Days is how long a window it read, so a fortnight's reading is not
	// mistaken for a quarter's.
	Days      int       `json:"days,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}
