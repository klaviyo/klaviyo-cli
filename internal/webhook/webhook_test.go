package webhook

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// Vectors were generated with the Python method from Klaviyo's webhook docs:
//
//	m = hmac.new(secret, body, hashlib.sha256); m.update(timestamp.encode()); m.hexdigest()
const (
	vectorSecret    = "whsec_test_secret"
	vectorTimestamp = "Thu, 04 Jan 2024 18:05:25 GMT"
	vectorBody      = `{"meta":{"timestamp":"2024-01-04T13:05:25.891446+00:00","klaviyo_webhook_id":"cli-test-0f3a9c","klaviyo_payload_id":"X","klaviyo_account_id":"AbC123","version":"2024-06-28"},"data":[{"topic":"event:klaviyo.sent_sms","external_id":"4L3cwQae2TX","payload":{"data":{"type":"event","id":"4L3cwQae2TX"}}}]}`
	vectorSignature = "211381df7784dd223efea3e58a67a63fc2a1d5015734e5e76a63ece76bbc4eed"
	// SHA-256 of "4L3cwQae2TX5MzQ8rTuV1b6NaR9sUvW2c", computed with hashlib.
	vectorPayloadID = "35c33cf3a8d5de88fcace7826edf7bc1c90f7ceeefb645cbe33455f91402efb0"
)

func TestSignMatchesPythonVector(t *testing.T) {
	got := Sign([]byte(vectorSecret), []byte(vectorBody), vectorTimestamp)
	if got != vectorSignature {
		t.Errorf("Sign = %s, want %s", got, vectorSignature)
	}
}

func TestPayloadIDMatchesPythonVector(t *testing.T) {
	got := PayloadID([]string{"4L3cwQae2TX", "5MzQ8rTuV1b", "6NaR9sUvW2c"})
	if got != vectorPayloadID {
		t.Errorf("PayloadID = %s, want %s", got, vectorPayloadID)
	}
}

func TestVerify(t *testing.T) {
	secret, body := []byte(vectorSecret), []byte(vectorBody)
	if _, ok := Verify(secret, body, vectorTimestamp, vectorSignature); !ok {
		t.Error("valid signature rejected")
	}
	if _, ok := Verify(secret, append([]byte(" "), body...), vectorTimestamp, vectorSignature); ok {
		t.Error("tampered body accepted")
	}
	if _, ok := Verify(secret, body, "Fri, 05 Jan 2024 18:05:25 GMT", vectorSignature); ok {
		t.Error("tampered timestamp accepted")
	}
	if _, ok := Verify([]byte("other"), body, vectorTimestamp, vectorSignature); ok {
		t.Error("wrong secret accepted")
	}
}

func TestBuildBodyShape(t *testing.T) {
	now := time.Date(2024, 1, 4, 13, 5, 25, 891446000, time.UTC)
	built, err := Build(BuildOptions{Topic: "event:klaviyo.sent_sms", Count: 3, AccountID: "AbC123", WebhookID: "cli-test-0f3a9c", Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(built.Body), `{"meta":{"timestamp":"2024-01-04T13:05:25.891446+00:00","klaviyo_webhook_id":"cli-test-0f3a9c","klaviyo_payload_id":"`) {
		t.Errorf("unexpected meta prefix: %.200s", built.Body)
	}
	if LooksReserialized(built.Body) {
		t.Error("body is not compact")
	}

	var parsed struct {
		Meta struct {
			PayloadID string `json:"klaviyo_payload_id"`
			Version   string `json:"version"`
		} `json:"meta"`
		Data []struct {
			Topic      string `json:"topic"`
			ExternalID string `json:"external_id"`
			Payload    struct {
				Data struct {
					ID string `json:"id"`
				} `json:"data"`
			} `json:"payload"`
		} `json:"data"`
	}
	if err := json.Unmarshal(built.Body, &parsed); err != nil {
		t.Fatal(err)
	}
	if len(parsed.Data) != 3 || parsed.Meta.Version != Version {
		t.Fatalf("got %d events, version %q", len(parsed.Data), parsed.Meta.Version)
	}
	ids := make([]string, len(parsed.Data))
	seen := map[string]bool{}
	for i, e := range parsed.Data {
		ids[i] = e.ExternalID
		seen[e.ExternalID] = true
		if e.Payload.Data.ID != e.ExternalID || e.Topic != "event:klaviyo.sent_sms" {
			t.Errorf("event %d inconsistent: %+v", i, e)
		}
	}
	if len(seen) != 3 {
		t.Errorf("external IDs not unique: %v", ids)
	}
	if want := PayloadID(ids); parsed.Meta.PayloadID != want || built.PayloadID != want {
		t.Errorf("payload ID = %s, want %s", parsed.Meta.PayloadID, want)
	}
}

func TestBuildSampleOmitsWebhookID(t *testing.T) {
	built, err := Build(BuildOptions{Topic: "event:klaviyo.sent_sms", Count: 1, AccountID: "AbC123", Now: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(built.Body), "klaviyo_webhook_id") {
		t.Error("sample body contains klaviyo_webhook_id")
	}
	if Headers(built, "", []byte("s"), time.Now()).Get(HeaderWebhookID) != "" {
		t.Error("sample headers contain webhook ID")
	}
}

func TestBuildAllFixturesAreValidJSON(t *testing.T) {
	topics := []string{
		"event:klaviyo.sent_sms", "event:klaviyo.received_email", "event:klaviyo.opened_email",
		"event:klaviyo.clicked_email", "event:klaviyo.bounced_email",
		"event:klaviyo.subscribed_to_email_marketing", "event:acme.custom_thing",
	}
	for _, topic := range topics {
		built, err := Build(BuildOptions{Topic: topic, Count: 1, AccountID: "AbC123", Now: time.Now()})
		if err != nil {
			t.Fatalf("%s: %v", topic, err)
		}
		if !json.Valid(built.Body) {
			t.Errorf("%s: invalid JSON", topic)
		}
	}
}

func TestBuildRejectsBadInput(t *testing.T) {
	for _, o := range []BuildOptions{
		{Topic: "klaviyo.sent_sms", Count: 1},
		{Topic: "event:klaviyo.sent_sms", Count: 0},
		{Topic: "event:klaviyo.sent_sms", Count: MaxEvents + 1},
	} {
		if _, err := Build(o); err == nil {
			t.Errorf("Build(%+v) succeeded, want error", o)
		}
	}
}

func TestEventDatetimeMatchesAPIFormat(t *testing.T) {
	got := eventDatetime(time.Date(2026, 12, 14, 2, 16, 31, 853717000, time.UTC))
	if want := "2026-12-14T02:16:31+00:00"; got != want {
		t.Errorf("eventDatetime = %q, want %q", got, want)
	}
}

func TestMetaTimestampMatchesKlaviyoFormat(t *testing.T) {
	cases := map[time.Time]string{
		time.Date(2024, 1, 4, 13, 5, 25, 891446000, time.UTC): "2024-01-04T13:05:25.891446+00:00",
		time.Date(2023, 7, 10, 2, 0, 0, 0, time.UTC):          "2023-07-10T02:00:00+00:00",
	}
	for in, want := range cases {
		if got := metaTimestamp(in); got != want {
			t.Errorf("metaTimestamp(%v) = %q, want %q", in, got, want)
		}
	}
}
