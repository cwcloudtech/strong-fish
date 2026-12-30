// Package notify announces events to a Discord and to a Slack channel through
// their incoming webhooks. It is the outward half of the IP feature: a sign-in, a sign-out, a
// finished session or a new post, each posted with who did it and - resolved on
// the spot from the address - where they did it from.
//
// Both take the messages of Slack (Discord on its Slack-compatible endpoint,
// https://discord.com/api/webhooks/{token}/slack) and are independent: with a
// DISCORD_TOKEN and a SLACK_TOKEN, each event goes to both. Everything here
// is best-effort: a webhook that is slow or down must never be felt by the
// member whose action triggered the message, so the caller runs Notify on its
// own goroutine and Notify itself never returns an error to surface.
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	discordWebhooks = "https://discord.com/api/webhooks/"
	slackWebhooks   = "https://hooks.slack.com/services/"
)

// slackEscape keeps the text of a member from being read as a mention or a
// link: "<!channel>" would ping everyone.
var slackEscape = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

// limitSize caps a plain-text message: Discord truncates long messages, so this
// matches ~/uprodit's AlertService.LIMIT_SIZE.
const limitSize = 2000

// disabledToken is the placeholder a deployment that has not set a real webhook
// carries (matching the API's default), treated as "no notifier".
const disabledToken = "changeit"

// Enricher resolves what is known about an address. It matches geo.Geo.Enrich
// and middleware.Enricher structurally, so main wires the same function here
// without this package importing either.
type Enricher func(ctx context.Context, ip string) (map[string]string, error)

// Webhooks posts each event to every webhook that has a token.
type Webhooks struct {
	all    []webhook
	enrich Enricher
	http   *http.Client
}

type webhook struct {
	name, url string
	escape    *strings.Replacer
}

// New builds a notifier from the tokens of the webhooks, or their whole
// addresses: {id}/{token} for Discord (DISCORD_TOKEN), T.../B.../... for Slack
// (SLACK_TOKEN). It returns nil when both are blank or a placeholder, so main can
// leave the handlers' notifier unset - the no-op case - rather than wire a
// sender with nowhere to send.
func New(discordToken, slackToken string, enrich Enricher) *Webhooks {
	w := &Webhooks{enrich: enrich, http: &http.Client{Timeout: 5 * time.Second}}
	if token := clean(discordToken, discordWebhooks); token != "" {
		w.all = append(w.all, webhook{name: "discord", url: discordWebhooks + token + "/slack", escape: strings.NewReplacer()})
	}
	if token := clean(slackToken, slackWebhooks); token != "" {
		w.all = append(w.all, webhook{name: "slack", url: slackWebhooks + token, escape: slackEscape})
	}
	if len(w.all) == 0 {
		return nil
	}
	return w
}

func clean(token, webhooks string) string {
	token = strings.Trim(strings.TrimPrefix(strings.TrimSpace(token), webhooks), "/")
	if strings.Contains(token, disabledToken) {
		return ""
	}
	return token
}

// infoBlue is the attachment colour for every notice - the "info" blue
// ~/comwork-cloud-api uses (utils/logger get_color_level), so the alerts read as
// one family.
const infoBlue = "#95C8F3"

// slackMessage is the payload both webhooks accept.
// Everything is sent as a coloured attachment, so Text is unused here.
type slackMessage struct {
	Username    string            `json:"username,omitempty"`
	Text        string            `json:"text,omitempty"`
	Attachments []slackAttachment `json:"attachments,omitempty"`
}

type slackAttachment struct {
	Color  string       `json:"color,omitempty"`
	Title  string       `json:"title"`
	Text   string       `json:"text,omitempty"`
	Fields []slackField `json:"fields,omitempty"`
	TS     int64        `json:"ts,omitempty"`
}

type slackField struct {
	Title string `json:"title"`
	Value string `json:"value"`
	Short bool   `json:"short"`
}

// Notify resolves the address's geolocation and posts the event as a rich
// attachment (the sign-in-with-geo cards). Synchronous by design - the caller
// owns the goroutine.
func (w *Webhooks) Notify(ctx context.Context, event, member, email, ip string) {
	var geo map[string]string
	if w.enrich != nil && ip != "" {
		if info, err := w.enrich(ctx, ip); err == nil {
			geo = info
		}
	}

	w.send(ctx, slackAttachment{
		Title:  event,
		TS:     time.Now().UTC().Unix(),
		Fields: fieldsFor(member, email, ip, geo),
	})
}

// NotifyText posts a notice as a coloured attachment, the shape
// ~/comwork-cloud-api uses: the "[TAG] :emoji:" prefix becomes the attachment
// title ("TAG :emoji:") and the rest becomes the body. Truncated to the Discord
// limit. Synchronous; the caller owns the goroutine.
func (w *Webhooks) NotifyText(ctx context.Context, text string) {
	if len(text) > limitSize {
		text = text[:limitSize]
	}
	title, body := splitNotice(text)
	w.send(ctx, slackAttachment{Title: title, Text: body})
}

// send posts the attachment to every webhook at once: one that is slow or down
// neither stops nor delays the others.
func (w *Webhooks) send(ctx context.Context, a slackAttachment) {
	var wg sync.WaitGroup
	for _, hook := range w.all {
		wg.Add(1)
		go func() {
			defer wg.Done()
			raw, err := json.Marshal(slackMessage{Username: "StrongFish", Attachments: []slackAttachment{hook.escaped(a)}})
			if err != nil {
				return
			}
			_ = w.post(ctx, hook, raw)
		}()
	}
	wg.Wait()
}

// escaped is the attachment as this webhook wants it, in the colour of the
// notices.
func (h webhook) escaped(a slackAttachment) slackAttachment {
	a.Color, a.Title, a.Text = infoBlue, h.escape.Replace(a.Title), h.escape.Replace(a.Text)
	fields := make([]slackField, len(a.Fields))
	for i, f := range a.Fields {
		f.Value = h.escape.Replace(f.Value)
		fields[i] = f
	}
	a.Fields = fields
	return a
}

// splitNotice turns a "[TAG] :emoji: rest" line into an attachment title
// ("TAG :emoji:") and body ("rest"). A line that doesn't open with a [tag] has
// no title and becomes the body as-is.
func splitNotice(text string) (title, body string) {
	s := strings.TrimSpace(text)
	if !strings.HasPrefix(s, "[") {
		return "", s
	}
	close := strings.IndexByte(s, ']')
	if close < 0 {
		return "", s
	}
	tag := strings.TrimSpace(s[1:close])
	rest := strings.TrimSpace(s[close+1:])
	// An optional :emoji: right after the tag joins it in the title.
	if strings.HasPrefix(rest, ":") {
		if end := strings.IndexByte(rest[1:], ':'); end >= 0 {
			tag += " " + rest[:end+2]
			rest = strings.TrimSpace(rest[end+2:])
		}
	}
	return tag, rest
}

// post sends one webhook body and - like ~/uprodit - always logs the
// webhook's answer (status + body; Discord and Slack usually reply 200 "ok", or
// 204 empty). The URL carries the secret token, so it is never logged.
func (w *Webhooks) post(ctx context.Context, hook webhook, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, hook.url, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("invalid %s webhook token", hook.name)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := w.http.Do(req)
	if err != nil {
		err = withoutURL(err)
		slog.ErrorContext(ctx, "webhook transport error", "webhook", hook.name, "error", err)
		return err
	}
	defer resp.Body.Close()
	answer, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		slog.ErrorContext(ctx, "webhook response", "webhook", hook.name, "status", resp.StatusCode, "body", string(answer))
		return fmt.Errorf("%s webhook responded %d", hook.name, resp.StatusCode)
	}
	slog.InfoContext(ctx, "webhook response", "webhook", hook.name, "status", resp.StatusCode, "body", string(answer))
	return nil
}

// fieldsFor lays out the member, the address, and whatever geolocation came
// back, dropping anything blank so a lookup that found nothing leaves no empty
// fields behind.
func fieldsFor(member, email, ip string, geo map[string]string) []slackField {
	who := member
	if email != "" {
		who = fmt.Sprintf("%s (%s)", member, email)
	}
	fields := []slackField{{Title: "Member", Value: orDash(who), Short: false}}
	fields = append(fields, slackField{Title: "IP", Value: orDash(ip), Short: true})

	if loc := location(geo); loc != "" {
		fields = append(fields, slackField{Title: "Location", Value: loc, Short: true})
	}
	if net := network(geo); net != "" {
		fields = append(fields, slackField{Title: "Network", Value: net, Short: true})
	}
	return fields
}

// location reads "City, Region, Country" out of the geo map, using only the
// parts that resolved.
func location(geo map[string]string) string {
	if geo == nil {
		return ""
	}
	parts := []string{}
	for _, key := range []string{"city", "region", "country"} {
		if v := strings.TrimSpace(geo[key]); v != "" {
			parts = append(parts, v)
		}
	}
	loc := strings.Join(parts, ", ")
	if code := strings.TrimSpace(geo["countryCode"]); code != "" && loc != "" {
		loc += " (" + code + ")"
	}
	return loc
}

// network names the operator behind the address - the ISP, or the organisation
// and its AS number when that is all that resolved.
func network(geo map[string]string) string {
	if geo == nil {
		return ""
	}
	if isp := strings.TrimSpace(geo["isp"]); isp != "" {
		return isp
	}
	org := strings.TrimSpace(geo["org"])
	asn := strings.TrimSpace(geo["asn"])
	switch {
	case org != "" && asn != "":
		return org + " · " + asn
	case org != "":
		return org
	default:
		return asn
	}
}

func orDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "—"
	}
	return s
}

// withoutURL keeps the cause of an error of net/http: its message quotes the
// URL of the webhook, which carries the secret token.
func withoutURL(err error) error {
	var u *url.Error
	if errors.As(err, &u) {
		return u.Err
	}
	return err
}
