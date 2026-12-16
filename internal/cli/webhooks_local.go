package cli

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/klaviyo/klaviyo-cli/internal/webhook"
)

const (
	webhookSecretEnv     = "KLAVIYO_WEBHOOK_SECRET"
	defaultWebhookAcctID = "AbC123"
	webhookSendTimeout   = 30 * time.Second
	maxWebhookReplyBytes = 64 << 10
)

// addLocalWebhookCmds adds the offline `trigger` and `verify` commands to the
// generated `webhooks` group. They never call the Klaviyo API.
func addLocalWebhookCmds(root *cobra.Command) {
	group := findSubcommand(root, "webhooks")
	if group == nil {
		group = &cobra.Command{Use: "webhooks", Short: "Manage webhooks"}
		root.AddCommand(group)
	}
	group.AddCommand(newWebhooksTriggerCmd(), newWebhooksVerifyCmd())
}

func findSubcommand(parent *cobra.Command, name string) *cobra.Command {
	for _, c := range parent.Commands() {
		if c.Name() == name {
			return c
		}
	}
	return nil
}

type webhookTriggerOpts struct {
	to          string
	count       int
	accountID   string
	webhookID   string
	sample      bool
	printOnly   bool
	allowRemote bool
	secretStdin bool
}

func newWebhooksTriggerCmd() *cobra.Command {
	var o webhookTriggerOpts
	cmd := &cobra.Command{
		Annotations: dryRunSupported,
		Use:         "trigger <topic>",
		Short:       "Send a signed test webhook to a local URL",
		Long: `Build a webhook request the way Klaviyo sends it, sign it, and POST it to
a URL you control. Klaviyo cannot deliver to localhost, so this is how to
test a webhook handler on your machine. Nothing is sent to the Klaviyo API.

The signing secret is read from the KLAVIYO_WEBHOOK_SECRET env var or from
stdin with --secret-stdin, never from a flag, so it stays out of shell
history. Use the same secret your handler verifies with.

Topics with bundled sample data: event:klaviyo.sent_sms,
event:klaviyo.received_email, event:klaviyo.opened_email,
event:klaviyo.clicked_email, event:klaviyo.bounced_email, and
event:klaviyo.subscribed_to_email_marketing. Any other event: topic gets a
generic event. All sample data is made up.

Only loopback targets (localhost, 127.0.0.0/8, ::1) are allowed unless you
pass --allow-remote.

Examples:
  export KLAVIYO_WEBHOOK_SECRET=...
  klaviyo webhooks trigger event:klaviyo.sent_sms --to http://localhost:3000/hooks/klaviyo
  klaviyo webhooks trigger event:klaviyo.opened_email --count 1000 --to http://localhost:3000/hooks/klaviyo
  klaviyo webhooks trigger event:klaviyo.sent_sms --print > body.json   # body only, nothing sent
  klaviyo webhooks trigger event:klaviyo.sent_sms --to http://localhost:3000/hooks --dry-run   # signed headers, nothing sent`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runWebhookTrigger(cmd, args[0], o)
		},
	}
	f := cmd.Flags()
	f.StringVar(&o.to, "to", "", "URL to POST the webhook to (required unless --print)")
	f.IntVar(&o.count, "count", 1, fmt.Sprintf("number of events in the request (1-%d)", webhook.MaxEvents))
	f.StringVar(&o.accountID, "account-id", defaultWebhookAcctID, "klaviyo_account_id to put in the request")
	f.StringVar(&o.webhookID, "webhook-id", "", "webhook ID to send (default: generated cli-test-<hex>)")
	f.BoolVar(&o.sample, "sample", false, "omit the webhook ID header and field, like Klaviyo's sample sends")
	f.BoolVar(&o.printOnly, "print", false, "write the request body to stdout and send nothing (no secret needed)")
	f.BoolVar(&o.allowRemote, "allow-remote", false, "allow a --to host that is not loopback")
	f.BoolVar(&o.secretStdin, "secret-stdin", false, "read the signing secret from stdin instead of "+webhookSecretEnv)
	cmd.MarkFlagsMutuallyExclusive("webhook-id", "sample")
	return cmd
}

func runWebhookTrigger(cmd *cobra.Command, topic string, o webhookTriggerOpts) error {
	webhookID := o.webhookID
	if o.sample {
		webhookID = ""
	} else if webhookID == "" {
		webhookID = webhook.GenerateWebhookID()
	}
	now := time.Now()
	built, err := webhook.Build(webhook.BuildOptions{
		Topic:     topic,
		Count:     o.count,
		AccountID: o.accountID,
		WebhookID: webhookID,
		Now:       now,
	})
	if err != nil {
		return err
	}

	if o.printOnly {
		_, err := cmd.OutOrStdout().Write(built.Body)
		return err
	}

	if o.to == "" {
		return errors.New("--to is required (or use --print to write the body without sending)")
	}
	target, err := parseWebhookTarget(o.to, o.allowRemote)
	if err != nil {
		return err
	}
	secret, err := readWebhookSecret(cmd, o.secretStdin)
	if err != nil {
		return err
	}

	headers := webhook.Headers(built, webhookID, secret, now)
	req, err := http.NewRequestWithContext(cmd.Context(), http.MethodPost, target.String(), bytes.NewReader(built.Body))
	if err != nil {
		return err
	}
	req.Header = headers

	out := cmd.OutOrStdout()
	fmt.Fprintf(out, "POST %s\n", target.Redacted())
	for _, name := range []string{webhook.HeaderWebhookID, webhook.HeaderPayloadID, webhook.HeaderTimestamp, webhook.HeaderSignature} {
		display := headers.Get(name)
		if display == "" {
			continue
		}
		if name == webhook.HeaderPayloadID || name == webhook.HeaderSignature {
			display = shortenHex(display)
		}
		fmt.Fprintf(out, "  %-20s %s\n", name, display)
	}
	fmt.Fprintf(out, "  %s, topic %s\n", pluralize(built.Events, "event"), topic)
	if opts.dryRun {
		fmt.Fprintln(cmd.ErrOrStderr(), "Dry run: nothing was sent.")
		return nil
	}

	client := &http.Client{
		Timeout: webhookSendTimeout,
		// A redirect could carry the signed body to a host that failed the loopback check.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("sending webhook: %w", err)
	}
	defer resp.Body.Close()
	elapsed := time.Since(start).Round(time.Millisecond)
	reply, _ := io.ReadAll(io.LimitReader(resp.Body, maxWebhookReplyBytes))

	fmt.Fprintf(out, "%s  %s\n", sanitizeTerminal(resp.Status), elapsed)
	if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusCreated || resp.StatusCode == http.StatusAccepted {
		return nil
	}
	if len(reply) > 0 {
		fmt.Fprintf(out, "  response: %s\n", sanitizeTerminal(truncate(strings.TrimSpace(string(reply)), 200)))
	}
	return fmt.Errorf("endpoint responded with HTTP %d; Klaviyo treats only 200, 201 and 202 as success", resp.StatusCode)
}

// parseWebhookTarget validates the destination and enforces the loopback-only
// default so a test run can't be pointed at a real endpoint by accident.
func parseWebhookTarget(raw string, allowRemote bool) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid --to URL: %w", err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return nil, fmt.Errorf("--to must be an http:// or https:// URL, got %q", raw)
	}
	if !allowRemote && !isLoopbackHost(u.Hostname()) {
		return nil, fmt.Errorf("refusing to send to %q: not a loopback host (localhost, 127.0.0.0/8, ::1); pass --allow-remote to override", u.Hostname())
	}
	return u, nil
}

func isLoopbackHost(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// readWebhookSecret returns the signing secret from stdin or the environment.
func readWebhookSecret(cmd *cobra.Command, fromStdin bool) ([]byte, error) {
	var secret string
	if fromStdin {
		raw, err := io.ReadAll(cmd.InOrStdin())
		if err != nil {
			return nil, err
		}
		secret = strings.TrimSpace(string(raw))
	} else {
		secret = os.Getenv(webhookSecretEnv)
	}
	if secret == "" {
		return nil, fmt.Errorf("webhook signing secret required: set %s or pass --secret-stdin", webhookSecretEnv)
	}
	return []byte(secret), nil
}

func shortenHex(s string) string {
	if len(s) <= 16 {
		return s
	}
	return s[:8] + "..." + s[len(s)-4:]
}

func pluralize(n int, noun string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, noun)
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

type webhookVerifyOpts struct {
	timestamp   string
	signature   string
	requestFile string
	secretStdin bool
}

func newWebhooksVerifyCmd() *cobra.Command {
	var o webhookVerifyOpts
	cmd := &cobra.Command{
		Use:   "verify",
		Short: "Check a webhook request's signature against your secret",
		Long: `Check that a webhook request was signed with your secret, using the same
method as Klaviyo: HMAC-SHA256 over the raw body followed by the
Klaviyo-Timestamp value. Exits non-zero when the signature does not match.

Give either the timestamp and signature with the raw body on stdin, or a
file holding the whole raw HTTP request (headers and body).

The secret is read from the KLAVIYO_WEBHOOK_SECRET env var, or from stdin
with --secret-stdin when the request comes from --request (stdin carries the
body otherwise).

The body must be the exact bytes Klaviyo sent. Re-serialized or
pretty-printed JSON, or a trailing newline from echo, changes the signature.

Examples:
  klaviyo webhooks verify --timestamp "Thu, 04 Jan 2024 18:05:25 GMT" --signature 3c7f0a12... < body.json
  klaviyo webhooks verify --request captured.http`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runWebhookVerify(cmd, o)
		},
	}
	f := cmd.Flags()
	f.StringVar(&o.timestamp, "timestamp", "", "Klaviyo-Timestamp header value")
	f.StringVar(&o.signature, "signature", "", "Klaviyo-Signature header value")
	f.StringVar(&o.requestFile, "request", "", "file holding a raw HTTP request (headers and body)")
	f.BoolVar(&o.secretStdin, "secret-stdin", false, "read the signing secret from stdin instead of "+webhookSecretEnv)
	cmd.MarkFlagsRequiredTogether("timestamp", "signature")
	cmd.MarkFlagsMutuallyExclusive("request", "timestamp")
	cmd.MarkFlagsMutuallyExclusive("request", "signature")
	return cmd
}

func runWebhookVerify(cmd *cobra.Command, o webhookVerifyOpts) error {
	if o.requestFile == "" && o.timestamp == "" {
		return errors.New("give --timestamp and --signature with the body on stdin, or --request <file>")
	}
	if o.secretStdin && o.requestFile == "" {
		return fmt.Errorf("--secret-stdin needs --request, since stdin carries the body otherwise; set %s instead", webhookSecretEnv)
	}
	secret, err := readWebhookSecret(cmd, o.secretStdin)
	if err != nil {
		return err
	}

	var body []byte
	timestamp, signature := o.timestamp, o.signature
	if o.requestFile != "" {
		body, timestamp, signature, err = readCapturedRequest(o.requestFile)
	} else {
		body, err = readStdinBody(cmd)
	}
	if err != nil {
		return err
	}

	expected, ok := webhook.Verify(secret, body, timestamp, signature)
	if ok {
		fmt.Fprintln(cmd.OutOrStdout(), "Valid signature.")
		return nil
	}
	w := cmd.ErrOrStderr()
	fmt.Fprintln(w, "Invalid signature.")
	fmt.Fprintf(w, "  expected  %s\n  got       %s\n", expected, sanitizeTerminal(signature))
	fmt.Fprintln(w, "Check that the body is the raw bytes Klaviyo sent, not re-serialized JSON, and that the timestamp is the exact Klaviyo-Timestamp header value.")
	if webhook.LooksReserialized(body) {
		fmt.Fprintln(w, "Warning: this body is not compact JSON (extra whitespace, pretty-printing or a trailing newline). Klaviyo sends compact JSON, so the body was likely modified.")
	}
	return errors.New("invalid signature")
}

func readStdinBody(cmd *cobra.Command) ([]byte, error) {
	if cmd.InOrStdin() == os.Stdin && stdinIsTTY() {
		return nil, errors.New("pipe the raw request body on stdin, or use --request <file>")
	}
	return io.ReadAll(cmd.InOrStdin())
}

// readCapturedRequest parses a raw HTTP request file into its body and the
// Klaviyo timestamp and signature headers.
func readCapturedRequest(path string) (body []byte, timestamp, signature string, err error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, "", "", err
	}
	reader := bufio.NewReader(bytes.NewReader(raw))
	req, err := http.ReadRequest(reader)
	if err != nil {
		return nil, "", "", fmt.Errorf("parsing %s as an HTTP request: %w", path, err)
	}
	if req.Header.Get("Content-Length") == "" && len(req.TransferEncoding) == 0 {
		// Hand-saved captures often lack Content-Length; treat the rest of the file as the body.
		body, err = io.ReadAll(reader)
	} else {
		body, err = io.ReadAll(req.Body)
	}
	if err != nil {
		return nil, "", "", fmt.Errorf("reading request body from %s: %w", path, err)
	}
	timestamp = req.Header.Get(webhook.HeaderTimestamp)
	signature = req.Header.Get(webhook.HeaderSignature)
	if timestamp == "" || signature == "" {
		return nil, "", "", fmt.Errorf("%s is missing the %s or %s header", path, webhook.HeaderTimestamp, webhook.HeaderSignature)
	}
	return body, timestamp, signature, nil
}
