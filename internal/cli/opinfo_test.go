package cli

import (
	"reflect"
	"strings"
	"testing"
)

func TestParsersCoverEveryOp(t *testing.T) {
	ops := allOps()
	if len(ops) != len(resourceOps)+len(betaResourceOps) {
		t.Fatalf("allOps() = %d ops, want %d", len(ops), len(resourceOps)+len(betaResourceOps))
	}
	withScopes := 0
	for _, op := range ops {
		if parseRateLimits(op.Description) == nil {
			t.Errorf("%s: no rate limits parsed", opCommandPath(op))
		}
		scopes, optional := parseScopes(op.Description)
		if len(scopes) > 0 {
			withScopes++
		}
		for _, s := range append(scopes, optional...) {
			if !strings.Contains(s, ":") || strings.ContainsAny(s, " \t") {
				t.Errorf("%s: suspicious scope %q", opCommandPath(op), s)
			}
		}
	}
	if withScopes < 555 {
		t.Errorf("%d ops have scopes, want at least 555", withScopes)
	}
}

func TestParseDescriptionBlocks(t *testing.T) {
	desc := "Do a thing.\n\nRate limits:\nBurst: 1/s\nSteady: 15/m\n\n" +
		"Rate limits when using the additional-fields[x]=y query param:\nBurst: 1/s\nSteady: 5/m\n\n" +
		"Scopes:\na:read\nb:read\n\nOptional Scopes:\nc:read"
	if got := parseRateLimits(desc); got == nil || *got != (rateLimits{Burst: "1/s", Steady: "15/m"}) {
		t.Errorf("parseRateLimits = %+v, want the first block", got)
	}
	scopes, optional := parseScopes(desc)
	if !reflect.DeepEqual(scopes, []string{"a:read", "b:read"}) || !reflect.DeepEqual(optional, []string{"c:read"}) {
		t.Errorf("parseScopes = %v, %v", scopes, optional)
	}
	if got := parseRateLimits("no limits here"); got != nil {
		t.Errorf("parseRateLimits on plain text = %+v, want nil", got)
	}
}
