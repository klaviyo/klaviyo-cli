package cli

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/klaviyo/klaviyo-cli/internal/webhook"
)

const testWebhookSecret = "whsec_test_secret"

func testNow() time.Time { return time.Date(2026, 12, 10, 19, 5, 25, 0, time.UTC) }

type capturedWebhook struct {
	header http.Header
	body   []byte
}

func newWebhookReceiver(t *testing.T, status int) (*httptest.Server, func() capturedWebhook) {
	t.Helper()
	var mu sync.Mutex
	var got capturedWebhook
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		got = capturedWebhook{header: r.Header.Clone(), body: body}
		mu.Unlock()
		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	return srv, func() capturedWebhook {
		mu.Lock()
		defer mu.Unlock()
		return got
	}
}

func TestWebhooksTriggerDeliversVerifiableRequest(t *testing.T) {
	t.Setenv("KLAVIYO_WEBHOOK_SECRET", testWebhookSecret)
	srv, received := newWebhookReceiver(t, http.StatusOK)

	out, err := runCommand(t, "webhooks", "trigger", "event:klaviyo.sent_sms", "--count", "2", "--to", srv.URL+"/hooks/klaviyo")
	if err != nil {
		t.Fatalf("trigger: %v\n%s", err, out)
	}
	got := received()
	for _, name := range []string{"Klaviyo-Timestamp", "Klaviyo-Signature", "Klaviyo-Webhook-Id", "Klaviyo-Payload-Id"} {
		if got.header.Get(name) == "" {
			t.Errorf("missing header %s", name)
		}
	}
	if !strings.HasPrefix(got.header.Get("Klaviyo-Webhook-Id"), "cli-test-") {
		t.Errorf("webhook ID = %q", got.header.Get("Klaviyo-Webhook-Id"))
	}
	if _, ok := webhook.Verify([]byte(testWebhookSecret), got.body, got.header.Get("Klaviyo-Timestamp"), got.header.Get("Klaviyo-Signature")); !ok {
		t.Error("delivered body does not verify against its signature")
	}
	for _, want := range []string{"POST " + srv.URL, "2 events, topic event:klaviyo.sent_sms", "200 OK"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, got.header.Get("Klaviyo-Signature")) {
		t.Errorf("output should show a shortened signature:\n%s", out)
	}
}

func TestWebhooksTriggerSampleOmitsWebhookID(t *testing.T) {
	t.Setenv("KLAVIYO_WEBHOOK_SECRET", testWebhookSecret)
	srv, received := newWebhookReceiver(t, http.StatusAccepted)

	if out, err := runCommand(t, "webhooks", "trigger", "event:klaviyo.sent_sms", "--sample", "--to", srv.URL); err != nil {
		t.Fatalf("trigger: %v\n%s", err, out)
	}
	got := received()
	if got.header.Get("Klaviyo-Webhook-Id") != "" || strings.Contains(string(got.body), "klaviyo_webhook_id") {
		t.Error("--sample still sent a webhook ID")
	}
}

func TestWebhooksTriggerDryRunSendsNothing(t *testing.T) {
	t.Setenv("KLAVIYO_WEBHOOK_SECRET", testWebhookSecret)
	srv, received := newWebhookReceiver(t, http.StatusOK)

	out, err := runCommand(t, "webhooks", "trigger", "event:klaviyo.sent_sms", "--to", srv.URL, "--dry-run")
	if err != nil {
		t.Fatalf("trigger --dry-run: %v\n%s", err, out)
	}
	if received().body != nil {
		t.Error("--dry-run sent the webhook")
	}
	for _, want := range []string{"Klaviyo-Signature", "Dry run: nothing was sent."} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}

func TestWebhooksTriggerErrorStatusFails(t *testing.T) {
	t.Setenv("KLAVIYO_WEBHOOK_SECRET", testWebhookSecret)
	srv, _ := newWebhookReceiver(t, http.StatusInternalServerError)

	if _, err := runCommand(t, "webhooks", "trigger", "event:klaviyo.sent_sms", "--to", srv.URL); err == nil {
		t.Error("expected error for HTTP 500")
	}
}

func TestWebhooksTriggerRefusesRemoteHost(t *testing.T) {
	t.Setenv("KLAVIYO_WEBHOOK_SECRET", testWebhookSecret)
	for _, target := range []string{"https://example.com/hook", "http://10.0.0.5/hook", "http://localhost.evil.com/hook"} {
		_, err := runCommand(t, "webhooks", "trigger", "event:klaviyo.sent_sms", "--to", target)
		if err == nil || !strings.Contains(err.Error(), "--allow-remote") {
			t.Errorf("%s: err = %v, want refusal mentioning --allow-remote", target, err)
		}
	}
}

func TestIsLoopbackHost(t *testing.T) {
	for host, want := range map[string]bool{
		"localhost": true, "LOCALHOST.": true, "127.0.0.1": true, "127.9.9.9": true, "::1": true,
		"0.0.0.0": false, "192.168.1.5": false, "example.com": false,
	} {
		if got := isLoopbackHost(host); got != want {
			t.Errorf("isLoopbackHost(%q) = %v, want %v", host, got, want)
		}
	}
}

func TestWebhooksTriggerRequiresSecret(t *testing.T) {
	t.Setenv("KLAVIYO_WEBHOOK_SECRET", "")
	_, err := runCommand(t, "webhooks", "trigger", "event:klaviyo.sent_sms", "--to", "http://localhost:1/hook")
	if err == nil || !strings.Contains(err.Error(), "KLAVIYO_WEBHOOK_SECRET") {
		t.Errorf("err = %v, want missing-secret error", err)
	}
}

func TestWebhooksTriggerSecretFromStdin(t *testing.T) {
	t.Setenv("KLAVIYO_WEBHOOK_SECRET", "")
	srv, received := newWebhookReceiver(t, http.StatusOK)

	if out, err := runCommandWithStdin(t, "from-stdin\n", "webhooks", "trigger", "event:klaviyo.sent_sms", "--secret-stdin", "--to", srv.URL); err != nil {
		t.Fatalf("trigger: %v\n%s", err, out)
	}
	got := received()
	if _, ok := webhook.Verify([]byte("from-stdin"), got.body, got.header.Get("Klaviyo-Timestamp"), got.header.Get("Klaviyo-Signature")); !ok {
		t.Error("signature does not match the stdin secret")
	}
}

func TestWebhooksTriggerPrintNeedsNoSecretAndSendsNothing(t *testing.T) {
	t.Setenv("KLAVIYO_WEBHOOK_SECRET", "")
	out, err := runCommand(t, "webhooks", "trigger", "event:klaviyo.opened_email", "--print")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, `{"meta":{"timestamp":"`) || webhook.LooksReserialized([]byte(out)) {
		t.Errorf("unexpected --print output: %.200s", out)
	}
}

func TestWebhooksVerifyStdin(t *testing.T) {
	t.Setenv("KLAVIYO_WEBHOOK_SECRET", testWebhookSecret)
	built, err := webhook.Build(webhook.BuildOptions{Topic: "event:klaviyo.sent_sms", Count: 1, AccountID: "AbC123", Now: testNow()})
	if err != nil {
		t.Fatal(err)
	}
	headers := webhook.Headers(built, "wh1", []byte(testWebhookSecret), testNow())
	timestamp, signature := headers.Get("Klaviyo-Timestamp"), headers.Get("Klaviyo-Signature")

	out, err := runCommandWithStdin(t, string(built.Body), "webhooks", "verify", "--timestamp", timestamp, "--signature", signature)
	if err != nil || !strings.Contains(out, "Valid signature.") {
		t.Fatalf("valid body: err=%v out=%q", err, out)
	}

	out, err = runCommandWithStdin(t, string(built.Body)+"\n", "webhooks", "verify", "--timestamp", timestamp, "--signature", signature)
	if err == nil {
		t.Fatal("tampered body accepted")
	}
	for _, want := range []string{"Invalid signature.", "expected", "raw bytes", "not compact JSON"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}

func TestWebhooksVerifyRequestFile(t *testing.T) {
	t.Setenv("KLAVIYO_WEBHOOK_SECRET", testWebhookSecret)
	srv, received := newWebhookReceiver(t, http.StatusOK)
	if out, err := runCommand(t, "webhooks", "trigger", "event:klaviyo.clicked_email", "--to", srv.URL); err != nil {
		t.Fatalf("trigger: %v\n%s", err, out)
	}
	got := received()

	var raw strings.Builder
	raw.WriteString("POST /hooks/klaviyo HTTP/1.1\r\nHost: localhost\r\nContent-Type: application/json\r\n")
	for _, name := range []string{"Klaviyo-Timestamp", "Klaviyo-Signature", "Klaviyo-Webhook-Id", "Klaviyo-Payload-Id"} {
		raw.WriteString(name + ": " + got.header.Get(name) + "\r\n")
	}
	raw.WriteString("\r\n" + string(got.body))
	path := filepath.Join(t.TempDir(), "captured.http")
	if err := os.WriteFile(path, []byte(raw.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	out, err := runCommand(t, "webhooks", "verify", "--request", path)
	if err != nil || !strings.Contains(out, "Valid signature.") {
		t.Fatalf("verify --request: err=%v out=%q", err, out)
	}

	t.Setenv("KLAVIYO_WEBHOOK_SECRET", "wrong")
	if _, err := runCommand(t, "webhooks", "verify", "--request", path); err == nil {
		t.Error("wrong secret accepted")
	}
}

func TestWebhooksCommandsAttachToGeneratedGroup(t *testing.T) {
	root := newRootCmd()
	var group *cobra.Command
	for _, c := range root.Commands() {
		if c.Name() == "webhooks" {
			group = c
		}
	}
	if group == nil {
		t.Fatal("no webhooks group")
	}
	names := map[string]bool{}
	for _, c := range group.Commands() {
		names[c.Name()] = true
	}
	for _, want := range []string{"trigger", "verify", "list", "get"} {
		if !names[want] {
			t.Errorf("webhooks group missing %q", want)
		}
	}
}
