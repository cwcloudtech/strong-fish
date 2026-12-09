package ai

import (
	"strings"
	"testing"
)

func TestReproduceMasksEverySecret(t *testing.T) {
	trace := NewChatTrace()
	trace.AddSecrets("sk-key-123456", "hdr-value-1")
	call := &TracedCall{Request: TracedRequest{
		Method: "POST",
		URL:    "https://gen.example/v1/models/m:generateContent?alt=json&key=AIza-query-key",
		Headers: map[string]string{
			"Content-Type": "application/json", "Accept": "application/json", "anthropic-version": "2023-06-01",
			"Authorization": "Bearer sk-key-123456", "x-api-key": "<API key>", "x-goog-api-key": "x",
			"api-key": "y", "X-Auth-Token": "z", "x-litellm-api-key": "w", "X-Tenant": "<value of X-Tenant>",
		},
		Body: `{"model":"m","max_tokens":16,"tools":[{"name":"t","parameters":{"properties":{"token":{"type":"string"}}}}],` +
			`"messages":[{"role":"tool","content":"{\"apiKey\":\"abc\",\"password\":\"pw-1\",\"name\":\"ai-agent-zz99aa\"}"},` +
			`{"role":"user","content":"key sk-key-123456 and hdr-value-1"}],"client_secret":"cs-1","x-auth-token":"xa-1"}`,
	}}
	out := trace.Reproduce(call)
	for name, value := range out.Headers {
		switch strings.ToLower(name) {
		case "content-type", "accept", "anthropic-version":
			if value != call.Request.Headers[name] {
				t.Errorf("%s changed: %q", name, value)
			}
		case "authorization":
			if value != "Bearer "+Masked {
				t.Errorf("Authorization: %q", value)
			}
		default:
			if value != Masked {
				t.Errorf("%s: %q", name, value)
			}
		}
	}
	if out.URL != "https://gen.example/v1/models/m:generateContent?alt=json&key="+Masked {
		t.Errorf("url: %s", out.URL)
	}
	for _, leak := range []string{"sk-key-123456", "hdr-value-1", "abc", "pw-1", "ai-agent-zz99aa", "cs-1", "xa-1"} {
		if strings.Contains(out.Body, leak) {
			t.Errorf("body leaks %q: %s", leak, out.Body)
		}
	}
	// The rest is as sent: the schema's "token" property, max_tokens.
	for _, kept := range []string{`"max_tokens":16`, `"token":{"type":"string"}`, `"model":"m"`} {
		if !strings.Contains(out.Body, kept) {
			t.Errorf("body lost %q: %s", kept, out.Body)
		}
	}
}

func TestReproduceMasksTokenForm(t *testing.T) {
	trace := NewChatTrace()
	call := &TracedCall{Request: TracedRequest{
		Method: "POST", URL: "https://idp.example/token",
		Headers: map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
		Body:    "client_assertion=eyJ.abc.def&client_assertion_type=urn%3Ajwt&grant_type=client_credentials&scope=llm&client_secret=s3",
	}}
	out := trace.Reproduce(call)
	want := "client_assertion=" + Masked + "&client_assertion_type=urn%3Ajwt&grant_type=client_credentials&scope=llm&client_secret=" + Masked
	if out.Body != want {
		t.Errorf("form: %s", out.Body)
	}
}
