package webhook

import (
	"bytes"
	"crypto/rand"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"strings"
	"time"
)

// Header names Klaviyo sends, in canonical form.
const (
	HeaderTimestamp = "Klaviyo-Timestamp"
	HeaderSignature = "Klaviyo-Signature"
	HeaderWebhookID = "Klaviyo-Webhook-Id"
	HeaderPayloadID = "Klaviyo-Payload-Id"
)

const (
	// Version is the meta.version Klaviyo's webhook loader currently sends.
	Version = "2024-06-28"

	// MaxEvents is the most events Klaviyo puts in a single request.
	MaxEvents = 1000

	topicPrefix        = "event:"
	klaviyoTopicPrefix = topicPrefix + "klaviyo."
	genericFixture     = "generic"
	base62             = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
)

//go:embed fixtures/*.json
var fixtureFS embed.FS

// BuildOptions controls the generated request body.
type BuildOptions struct {
	Topic     string
	Count     int
	AccountID string
	// WebhookID is omitted from meta when empty, like Klaviyo's sample sends.
	WebhookID string
	Now       time.Time
}

// Built is a generated request body with the values the headers derive from.
type Built struct {
	Body      []byte
	PayloadID string
	Events    int
}

// The body types declare fields in Klaviyo's key order; encoding/json keeps it.
type body struct {
	Meta meta    `json:"meta"`
	Data []event `json:"data"`
}

type meta struct {
	Timestamp string `json:"timestamp"`
	WebhookID string `json:"klaviyo_webhook_id,omitempty"`
	PayloadID string `json:"klaviyo_payload_id"`
	AccountID string `json:"klaviyo_account_id"`
	Version   string `json:"version"`
}

type event struct {
	Topic      string       `json:"topic"`
	ExternalID string       `json:"external_id"`
	Payload    eventPayload `json:"payload"`
}

type eventPayload struct {
	Data eventResource `json:"data"`
}

type eventResource struct {
	Type          string             `json:"type"`
	ID            string             `json:"id"`
	Attributes    eventAttributes    `json:"attributes"`
	Relationships eventRelationships `json:"relationships"`
	Links         links              `json:"links"`
}

type eventAttributes struct {
	Timestamp       int64           `json:"timestamp"`
	EventProperties json.RawMessage `json:"event_properties"`
	Datetime        string          `json:"datetime"`
	UUID            string          `json:"uuid"`
}

type eventRelationships struct {
	Profile relationship `json:"profile"`
	Metric  relationship `json:"metric"`
}

type relationship struct {
	Data  relationshipRef `json:"data"`
	Links links           `json:"links"`
}

type links struct {
	Self    string `json:"self"`
	Related string `json:"related,omitempty"`
}

type relationshipRef struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

type fixture struct {
	MetricID        string          `json:"metric_id"`
	ProfileID       string          `json:"profile_id"`
	EventProperties json.RawMessage `json:"event_properties"`
}

// Build generates opts.Count events for opts.Topic from the bundled fixtures
// and returns the compact JSON body in Klaviyo's key order.
func Build(opts BuildOptions) (*Built, error) {
	if !strings.HasPrefix(opts.Topic, topicPrefix) || len(opts.Topic) == len(topicPrefix) {
		return nil, fmt.Errorf("topic %q must look like event:<integration>.<metric>, e.g. event:klaviyo.sent_sms", opts.Topic)
	}
	if opts.Count < 1 || opts.Count > MaxEvents {
		return nil, fmt.Errorf("count must be between 1 and %d", MaxEvents)
	}
	fx, err := loadFixture(opts.Topic)
	if err != nil {
		return nil, err
	}

	now := opts.Now.UTC()
	events := make([]event, opts.Count)
	ids := make([]string, opts.Count)
	for i := range events {
		events[i], err = newEvent(opts.Topic, fx, now)
		if err != nil {
			return nil, err
		}
		ids[i] = events[i].ExternalID
	}

	payloadID := PayloadID(ids)
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	err = enc.Encode(body{
		Meta: meta{
			Timestamp: metaTimestamp(now),
			WebhookID: opts.WebhookID,
			PayloadID: payloadID,
			AccountID: opts.AccountID,
			Version:   Version,
		},
		Data: events,
	})
	if err != nil {
		return nil, err
	}
	return &Built{Body: bytes.TrimSuffix(buf.Bytes(), []byte("\n")), PayloadID: payloadID, Events: opts.Count}, nil
}

// Timestamp formats t as Klaviyo's Klaviyo-Timestamp header value.
func Timestamp(t time.Time) string {
	return t.UTC().Format(http.TimeFormat)
}

// Headers returns the headers Klaviyo sends with a webhook request, signed
// with secret. The webhook ID header is omitted when webhookID is empty.
func Headers(built *Built, webhookID string, secret []byte, sentAt time.Time) http.Header {
	timestamp := Timestamp(sentAt)
	h := http.Header{}
	h.Set("Content-Type", "application/json")
	h.Set(HeaderTimestamp, timestamp)
	h.Set(HeaderSignature, Sign(secret, built.Body, timestamp))
	h.Set(HeaderPayloadID, built.PayloadID)
	if webhookID != "" {
		h.Set(HeaderWebhookID, webhookID)
	}
	return h
}

// GenerateWebhookID returns a fresh ID for locally triggered webhooks.
func GenerateWebhookID() string {
	return "cli-test-" + randomHex(3)
}

func loadFixture(topic string) (*fixture, error) {
	name := genericFixture
	if short, ok := strings.CutPrefix(topic, klaviyoTopicPrefix); ok {
		if _, err := fs.Stat(fixtureFS, "fixtures/"+short+".json"); err == nil {
			name = short
		}
	}
	raw, err := fixtureFS.ReadFile("fixtures/" + name + ".json")
	if err != nil {
		return nil, err
	}
	var fx fixture
	if err := json.Unmarshal(raw, &fx); err != nil {
		return nil, fmt.Errorf("fixture %s: %w", name, err)
	}
	return &fx, nil
}

func newEvent(topic string, fx *fixture, now time.Time) (event, error) {
	id := randomBase62(11)
	props, err := expandProperties(fx.EventProperties, id, now)
	if err != nil {
		return event{}, err
	}
	eventURL := "https://a.klaviyo.com/api/events/" + id + "/"
	return event{
		Topic:      topic,
		ExternalID: id,
		Payload: eventPayload{Data: eventResource{
			Type: "event",
			ID:   id,
			Attributes: eventAttributes{
				Timestamp:       now.Unix(),
				EventProperties: props,
				Datetime:        eventDatetime(now),
				UUID:            randomUUID(),
			},
			Relationships: eventRelationships{
				Profile: relationship{
					Data:  relationshipRef{Type: "profile", ID: fx.ProfileID},
					Links: links{Self: eventURL + "relationships/profile/", Related: eventURL + "profile/"},
				},
				Metric: relationship{
					Data:  relationshipRef{Type: "metric", ID: fx.MetricID},
					Links: links{Self: eventURL + "relationships/metric/", Related: eventURL + "metric/"},
				},
			},
			Links: links{Self: eventURL},
		}},
	}, nil
}

// expandProperties fills the fixture placeholders and compacts the result.
func expandProperties(raw json.RawMessage, eventID string, now time.Time) (json.RawMessage, error) {
	expanded := strings.NewReplacer(
		"{{event_id}}", eventID,
		"{{hex}}", randomHex(16),
		"{{now}}", now.Format(time.RFC3339),
	).Replace(string(raw))
	var buf bytes.Buffer
	if err := json.Compact(&buf, []byte(expanded)); err != nil {
		return nil, fmt.Errorf("fixture event_properties: %w", err)
	}
	return buf.Bytes(), nil
}

// rand.Read never returns an error since Go 1.24.
func randomBytes(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return b
}

func randomHex(n int) string {
	return hex.EncodeToString(randomBytes(n))
}

func randomBase62(n int) string {
	out := randomBytes(n)
	for i, v := range out {
		out[i] = base62[int(v)%len(base62)]
	}
	return string(out)
}

func randomUUID() string {
	b := randomBytes(16)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b)
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// eventDatetime formats an event's datetime attribute the way the API's
// converter does: UTC isoformat at second precision, e.g.
// "2026-12-14T02:16:31+00:00". The docs' webhook example still shows an older
// space-separated form that Klaviyo no longer sends.
func eventDatetime(t time.Time) string {
	return t.UTC().Truncate(time.Second).Format("2006-01-02T15:04:05-07:00")
}

// metaTimestamp formats meta.timestamp the way Klaviyo sends it: UTC with
// microseconds only when non-zero, e.g.
// "2024-01-04T13:05:25.891446+00:00" or "2023-07-10T02:00:00+00:00".
func metaTimestamp(t time.Time) string {
	t = t.UTC().Truncate(time.Microsecond)
	if t.Nanosecond() == 0 {
		return t.Format("2006-01-02T15:04:05-07:00")
	}
	return t.Format("2006-01-02T15:04:05.000000-07:00")
}
