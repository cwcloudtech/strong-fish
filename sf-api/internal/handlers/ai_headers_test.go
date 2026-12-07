package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"strong-fish-api/internal/models"
)

func TestResolveHeaders(t *testing.T) {
	stored := []models.AIHeader{{Name: "X-Gateway-Key", Value: "gw-secret", HasValue: true}}

	// Absent (a client that knows nothing of headers) keeps the stored list.
	w := httptest.NewRecorder()
	headers, ok := resolveHeaders(w, nil, stored)
	if !ok || len(headers) != 1 || headers[0].Value != "gw-secret" {
		t.Fatalf("absent: %+v %v", headers, ok)
	}

	// A blank value keeps the stored one (case-insensitive name); a new value
	// replaces it; an empty list clears.
	sent := []aiHeaderPayload{{Name: " x-gateway-key ", Value: ""}, {Name: "X-Tenant", Value: " club "}}
	headers, ok = resolveHeaders(httptest.NewRecorder(), &sent, stored)
	if !ok || len(headers) != 2 || headers[0].Value != "gw-secret" || headers[0].Name != "x-gateway-key" ||
		headers[1].Value != "club" {
		t.Fatalf("kept: %+v %v", headers, ok)
	}
	empty := []aiHeaderPayload{}
	if headers, ok = resolveHeaders(httptest.NewRecorder(), &empty, stored); !ok || len(headers) != 0 {
		t.Fatalf("cleared: %+v %v", headers, ok)
	}

	refused := map[string][]aiHeaderPayload{
		"reserved":         {{Name: "Authorization", Value: "Bearer x"}},
		"blank, not kept":  {{Name: "X-New", Value: ""}},
		"invalid name":     {{Name: "X New", Value: "v"}},
		"duplicate":        {{Name: "X-A", Value: "1"}, {Name: "x-a", Value: "2"}},
		"line break value": {{Name: "X-A", Value: "a\nsecret"}},
	}
	for label, sent := range refused {
		w := httptest.NewRecorder()
		if _, ok := resolveHeaders(w, &sent, stored); ok {
			t.Errorf("%s: accepted", label)
			continue
		}
		var body errorBody
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		if w.Code != http.StatusBadRequest || body.I18nCode != CodeInvalidAIHeaders {
			t.Errorf("%s: %d %+v", label, w.Code, body)
		}
		if strings.Contains(w.Body.String(), "secret") {
			t.Errorf("%s: a value leaked into %s", label, w.Body.String())
		}
	}
}
