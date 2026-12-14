package cli

import (
	"encoding/json"
	"os"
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

func TestSchemaSendCampaignGolden(t *testing.T) {
	out, err := runCommand(t, "schema", "campaigns", "send-campaign")
	if err != nil {
		t.Fatal(err)
	}
	golden, err := os.ReadFile("testdata/schema_send_campaign.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	help, _ := json.Marshal(dataFlagHelp)
	goldenText := strings.ReplaceAll(string(golden), `"{{DATA_FLAG_HELP}}"`, string(help))

	var got, want any
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("output is not JSON: %v\n%s", err, out)
	}
	if err := json.Unmarshal([]byte(goldenText), &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("schema output differs from golden:\n%s", out)
	}
}

func TestSchemaBeta(t *testing.T) {
	op := betaResourceOps[0]
	out, err := runCommand(t, "schema", "beta", op.Group, op.Name)
	if err != nil {
		t.Fatal(err)
	}
	var got opSchema
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	if !got.Beta || !strings.HasPrefix(got.Command, "beta ") || !strings.HasSuffix(got.Revision, ".pre") {
		t.Errorf("unexpected beta schema: %+v", got)
	}
}

func TestSchemaAllLengthAndNoNulls(t *testing.T) {
	out, err := runCommand(t, "schema", "--all")
	if err != nil {
		t.Fatal(err)
	}
	var got []map[string]any
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	if want := len(resourceOps) + len(betaResourceOps); len(got) != want {
		t.Fatalf("schema --all has %d entries, want %d", len(got), want)
	}
	for _, key := range []string{"scopes", "optional_scopes", "path_params", "flags"} {
		if got[0][key] == nil {
			t.Errorf("%s marshals as null, want []", key)
		}
	}
}

func TestSchemaUnknownCommand(t *testing.T) {
	if _, err := runCommand(t, "schema", "campaigns", "nope"); err == nil {
		t.Error("expected an error for an unknown command")
	}
}

func TestSchemaBodyRequiredAndCompleteness(t *testing.T) {
	out, err := runCommand(t, "schema", "lists", "create", "--jq", `{complete: .body_flags_complete, name: (.flags[] | select(.name == "name") | .required)}`)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(strings.Fields(out), ""); got != `{"complete":null,"name":true}` {
		t.Errorf("lists create schema = %s, want body_flags_complete null and --name required", got)
	}
}
