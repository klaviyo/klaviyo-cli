// Package webhook builds, signs and verifies Klaviyo system webhook requests
// the way Klaviyo's webhook loader does, so handlers can be tested locally.
package webhook

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
)

// Sign returns the lowercase hex HMAC-SHA256 of the raw body followed
// immediately by the Klaviyo-Timestamp header value, keyed with secret.
func Sign(secret, body []byte, timestamp string) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	mac.Write([]byte(timestamp))
	return hex.EncodeToString(mac.Sum(nil))
}

// Verify reports whether signature matches the body and timestamp under
// secret, comparing in constant time. It also returns the expected signature.
func Verify(secret, body []byte, timestamp, signature string) (expected string, ok bool) {
	expected = Sign(secret, body, timestamp)
	got := strings.ToLower(strings.TrimSpace(signature))
	return expected, hmac.Equal([]byte(expected), []byte(got))
}

// PayloadID returns the lowercase hex SHA-256 of every event's external ID
// concatenated in order with no separator, as Klaviyo-Payload-ID carries.
func PayloadID(externalIDs []string) string {
	sum := sha256.Sum256([]byte(strings.Join(externalIDs, "")))
	return hex.EncodeToString(sum[:])
}

// LooksReserialized reports whether body is valid JSON that differs from its
// compact form. Klaviyo sends compact JSON, so a difference usually means the
// body was pretty-printed, re-serialized or gained a trailing newline.
func LooksReserialized(body []byte) bool {
	var compact bytes.Buffer
	if err := json.Compact(&compact, body); err != nil {
		return false
	}
	return !bytes.Equal(compact.Bytes(), body)
}
