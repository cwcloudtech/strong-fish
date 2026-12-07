package models

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestValidateAIHeaders(t *testing.T) {
	ok := [][]AIHeader{
		nil,
		{{Name: "X-Api-Key-Gateway", Value: "v"}, {Name: "x-tenant", Value: "club"}},
		{{Name: "X_Trace!#$%&'*+.^`|~1", Value: "v"}},
	}
	for _, headers := range ok {
		if err := ValidateAIHeaders(headers); err != nil {
			t.Errorf("%v: %v", headers, err)
		}
	}

	tooMany := make([]AIHeader, MaxAIHeaders+1)
	for i := range tooMany {
		tooMany[i] = AIHeader{Name: fmt.Sprintf("X-H%d", i), Value: "v"}
	}
	refused := map[string][]AIHeader{
		"empty name":     {{Name: "", Value: "v"}},
		"space in name":  {{Name: "X Key", Value: "v"}},
		"colon in name":  {{Name: "X-Key:", Value: "v"}},
		"authorization":  {{Name: "AUTHORIZATION", Value: "v"}},
		"x-api-key":      {{Name: "X-Api-Key", Value: "v"}},
		"x-goog-api-key": {{Name: "x-goog-api-key", Value: "v"}},
		"anthropic":      {{Name: "Anthropic-Version", Value: "v"}},
		"content-type":   {{Name: "content-type", Value: "v"}},
		"accept":         {{Name: "Accept", Value: "v"}},
		"x-auth-token":   {{Name: "X-Auth-Token", Value: "v"}},
		"duplicate":      {{Name: "X-A", Value: "1"}, {Name: "x-a", Value: "2"}},
		"CR":             {{Name: "X-A", Value: "a\rb"}},
		"LF":             {{Name: "X-A", Value: "secret\nInjected: 1"}},
		"too many":       tooMany,
	}
	for label, headers := range refused {
		err := ValidateAIHeaders(headers)
		if !errors.Is(err, ErrInvalidAIHeaders) {
			t.Errorf("%s: err = %v, want ErrInvalidAIHeaders", label, err)
			continue
		}
		if strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: the value leaked into %q", label, err)
		}
	}
}

func TestStripSecretsDropsHeaderValues(t *testing.T) {
	connection := AIConnection{Token: "k", Headers: []AIHeader{{Name: "X-A", Value: "secret", HasValue: true}}}
	connection.StripSecrets()
	if connection.Headers[0].Value != "" || !connection.Headers[0].HasValue || connection.Headers[0].Name != "X-A" {
		t.Errorf("headers = %+v", connection.Headers)
	}
}
