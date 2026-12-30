package notify

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
)

type transport func(*http.Request) (*http.Response, error)

func (t transport) RoundTrip(r *http.Request) (*http.Response, error) { return t(r) }

func through(n *Webhooks, t transport) *Webhooks {
	if n == nil {
		return nil
	}
	n.http = &http.Client{Transport: t}
	return n
}

func ok() *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("ok"))}
}

func TestEachNoticeGoesToDiscordAndSlack(t *testing.T) {
	const discord, slack = "https://discord.com/api/webhooks/1/a/slack", "https://hooks.slack.com/services/T/B/c"
	for _, c := range []struct {
		discordToken, slackToken string
		want                     map[string]string
	}{
		{"1/a", "T/B/c", map[string]string{discord: "CONTACT :email:|<!channel> & co", slack: "CONTACT :email:|&lt;!channel&gt; &amp; co"}},
		{"1/a", "", map[string]string{discord: "CONTACT :email:|<!channel> & co"}},
		{"changeit", " https://hooks.slack.com/services/T/B/c/ ", map[string]string{slack: "CONTACT :email:|&lt;!channel&gt; &amp; co"}},
		{"", "changeit", map[string]string{}},
	} {
		got, mu := map[string]string{}, sync.Mutex{}
		n := through(New(c.discordToken, c.slackToken, nil), func(r *http.Request) (*http.Response, error) {
			var p struct {
				Attachments []struct{ Title, Text string }
			}
			if err := json.NewDecoder(r.Body).Decode(&p); err != nil || len(p.Attachments) != 1 {
				return nil, errors.New("not a message of Slack")
			}
			mu.Lock()
			defer mu.Unlock()
			got[r.URL.String()] = p.Attachments[0].Title + "|" + p.Attachments[0].Text
			return ok(), nil
		})
		if n != nil {
			n.NotifyText(t.Context(), "[CONTACT] :email: <!channel> & co")
		}
		if len(got) != len(c.want) || got[discord] != c.want[discord] || got[slack] != c.want[slack] {
			t.Errorf("tokens %q and %q: got %q, want %q", c.discordToken, c.slackToken, got, c.want)
		}
	}
}

// Discord answers only once Slack got the notice: neither waits for the other.
func TestOneWebhookDoesNotDelayTheOther(t *testing.T) {
	sent := make(chan struct{})
	n := through(New("1/a", "T/B/c", nil), func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "discord.com" {
			select {
			case <-sent:
			case <-t.Context().Done():
			}
			return nil, errors.New("no route")
		}
		close(sent)
		return ok(), nil
	})
	n.NotifyText(t.Context(), "x")
}

// The token is in the URL, which the errors of net/http quote.
func TestErrorsHideTheToken(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(previous)
	for _, end := range []string{"", "\nx"} {
		n := through(New("123/secret-token"+end, "T/B/secret-token"+end, nil), func(*http.Request) (*http.Response, error) {
			return nil, errors.New("no route to host")
		})
		n.NotifyText(t.Context(), "x")
		for _, hook := range n.all {
			if err := n.post(t.Context(), hook, nil); err == nil || strings.Contains(err.Error()+logs.String(), "secret-token") {
				t.Errorf("not reported, or the token leaks: %v %s", err, &logs)
			}
		}
	}
}

func TestTheCardOfAnEventIsEscapedForSlackOnly(t *testing.T) {
	got, mu := map[string]string{}, sync.Mutex{}
	through(New("1/a", "T/B/c", nil), func(r *http.Request) (*http.Response, error) {
		var p slackMessage
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			return nil, err
		}
		mu.Lock()
		defer mu.Unlock()
		got[r.URL.Host] = p.Attachments[0].Title + "|" + p.Attachments[0].Fields[0].Value
		return ok(), nil
	}).Notify(t.Context(), "New post", "<!here>", "", "")
	if got["discord.com"] != "New post|<!here>" || got["hooks.slack.com"] != "New post|&lt;!here&gt;" {
		t.Errorf("cards: %q", got)
	}
}
