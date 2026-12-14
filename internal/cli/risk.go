package cli

import (
	"net/http"
	"net/url"
	"path"
	"strings"
)

// riskTier ranks how much damage a request can do if sent by mistake.
type riskTier int

const (
	riskLow riskTier = iota
	riskMedium
	riskHigh
)

func (r riskTier) String() string {
	switch r {
	case riskMedium:
		return "medium"
	case riskHigh:
		return "high"
	}
	return "low"
}

// highRiskOpIDs are operations that message real recipients, change when a
// send happens, unsubscribe people in bulk, or irreversibly delete or merge
// data. Hand-kept: a new spec operation is low risk (medium if it is a
// DELETE) until added here. Beta twins match by their ID without "_beta".
var highRiskOpIDs = map[string]bool{
	"send_campaign":                    true,
	"schedule_campaign":                true,
	"schedule_campaign_message":        true,
	"update_campaign_message_schedule": true,
	"bulk_delete_catalog_categories":   true,
	"bulk_delete_catalog_items":        true,
	"bulk_delete_catalog_variants":     true,
	"bulk_delete_object_records":       true,
	"request_profile_deletion":         true,
	"bulk_unsubscribe_profiles":        true,
	"merge_profiles":                   true,
}

// riskForOp returns the risk tier of a generated operation: high when listed
// in highRiskOpIDs, medium for any DELETE, low otherwise.
func riskForOp(op *opSpec) riskTier {
	if highRiskOpIDs[strings.TrimSuffix(op.OpID, "_beta")] {
		return riskHigh
	}
	if op.Method == http.MethodDelete {
		return riskMedium
	}
	return riskLow
}

// riskForRequest returns the risk tier of a raw `klaviyo api` call by
// matching it against the generated operations (stable and beta). Unknown
// endpoints are medium for DELETE and low otherwise.
func riskForRequest(method, path string) riskTier {
	method = strings.ToUpper(method)
	segments := pathSegments(requestPath(path))
	matched := false
	tier := riskLow
	for _, ops := range [][]opSpec{resourceOps, betaResourceOps} {
		for i := range ops {
			op := &ops[i]
			if op.Method != method || !segmentsMatch(pathSegments(op.Path), segments) {
				continue
			}
			matched = true
			tier = max(tier, riskForOp(op))
		}
	}
	if !matched && method == http.MethodDelete {
		return riskMedium
	}
	return tier
}

// requestPath reduces a raw `klaviyo api` path to the path the server acts
// on: query and fragment dropped, percent-escapes decoded, and "//", "." and
// ".." resolved. Matching the raw text instead would let
// "/api/campaign-send-jobs#x" or "/api/lists/a/../campaign-send-jobs" slip
// past the risk check.
func requestPath(raw string) string {
	// Form the path the way Client.buildURL does (leading "/", parsed after
	// a host), so "api:x/../profile-merge" is read as a path, not a scheme.
	if !strings.HasPrefix(raw, "/") {
		raw = "/" + raw
	}
	p := raw
	if u, err := url.Parse("https://host" + raw); err == nil {
		p = u.Path
	}
	return path.Clean("/" + p)
}

// pathSegments splits a request path into segments, ignoring any query
// string, leading and trailing slashes, and a leading "api" segment (so
// "/api/lists/" and "lists" compare equal).
func pathSegments(path string) []string {
	path, _, _ = strings.Cut(path, "?")
	segments := strings.Split(strings.Trim(path, "/"), "/")
	if segments[0] == "api" {
		segments = segments[1:]
	}
	return segments
}

// segmentsMatch reports whether a concrete path fits an op's template,
// where a "{param}" template segment matches exactly one segment.
func segmentsMatch(template, actual []string) bool {
	if len(template) != len(actual) {
		return false
	}
	for i, t := range template {
		isParam := strings.HasPrefix(t, "{") && strings.HasSuffix(t, "}")
		if !isParam && t != actual[i] {
			return false
		}
	}
	return true
}
