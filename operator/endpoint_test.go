package operator_test

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gatework/bam-cli/operator"
	"github.com/gatework/bam-cli/registration"
	"github.com/gatework/netops/v2/bootstrap"
	op "github.com/gatework/netops/v2/operator"
	"github.com/gatework/netops/v2/store/environment"
)

func TestEnvironmentCatalog(t *testing.T) {
	native := operator.Operations()
	bound := operator.OperationsForEnvironment("lab", "")
	if len(bound) != len(native) {
		t.Fatalf("got %d operations, want %d", len(bound), len(native))
	}
	for i, item := range bound {
		base := native[i]
		if item.ID != base.ID || item.Effect != base.Effect || !reflect.DeepEqual(item.OutputSchema, base.OutputSchema) {
			t.Fatalf("changed operation contract for %s", base.ID)
		}
		props := maps.Clone(base.InputSchema["properties"].(map[string]any))
		delete(props, "environment")
		if !reflect.DeepEqual(item.InputSchema["properties"], props) {
			t.Fatalf("unexpected parameters for %s", item.ID)
		}
		if _, err := item.Invoke(t.Context(), map[string]any{"environment": "other"}); err == nil {
			t.Errorf("%s accepted a caller-selected environment", item.ID)
		}
		if item.Effect == "operator_cli" {
			want := slices.Concat([]string{"bam", "--environment", "lab"}, base.Route[1:])
			doc, err := item.Invoke(t.Context(), nil)
			if err != nil || doc["status"] != "requires_operator" || !slices.Equal(item.Route, want) {
				t.Fatalf("%s handoff: %v, %v", item.ID, doc, err)
			}
			result := doc["result"].(map[string]any)
			if !slices.Equal(result["cli"].([]string), want) ||
				result["usage"] != strings.Replace(base.Usage, "bam ", "bam --environment lab ", 1) {
				t.Fatalf("%s lost its bound route or operands: %v", item.ID, result)
			}
		}
	}
}

func TestEnvironmentEvidence(t *testing.T) {
	t.Setenv("GATEWORK_DATA_HOME", t.TempDir())
	t.Setenv("GATEWORK_CONFIG_HOME", t.TempDir())
	t.Setenv("GATEWORK_ENVIRONMENT", "other")
	root := (bootstrap.Env{Environ: bootstrap.Environ(os.Environ())}).DataRoot()
	path, err := environment.Path(root, "default")
	if err != nil {
		t.Fatal(err)
	}
	const target = "192.0.2.1"
	observed, err := registration.Save(t.Context(), path, "default", registration.Lookup{
		Server: "https://bam.example.test", ConfigurationID: 10, Subject: target, ObservedAt: time.Now(), Addresses: []registration.Address{},
	})
	if err != nil {
		t.Fatal(err)
	}
	call := func(ops []op.Operation, id string, args map[string]any) map[string]any {
		t.Helper()
		for _, item := range ops {
			if item.ID == id {
				result, err := item.Invoke(t.Context(), args)
				if err != nil {
					t.Fatal(err)
				}
				return result
			}
		}
		t.Fatalf("missing %s", id)
		return nil
	}

	args := map[string]any{"target": target}
	stored := call(operator.OperationsForEnvironment("", ""), "bam.ip", args)
	var lookups []registration.Lookup
	if err := json.Unmarshal(stored["result"].(json.RawMessage), &lookups); err != nil ||
		stored["status"] != "ok" || len(lookups) != 1 || lookups[0].ID != observed.ID || lookups[0].Addresses == nil || len(lookups[0].Addresses) != 0 {
		t.Fatalf("default environment confirmed-empty lookup: %v, %v", stored, err)
	}

	config := filepath.Join(t.TempDir(), "bam.yml")
	const body = "environment: lab\nbam: {url: https://bam.example.test, configuration_id: 10}\n"
	if err := os.WriteFile(config, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BAM_CONFIG", config)
	lab := operator.OperationsForEnvironment("lab", "")
	for _, tc := range []struct {
		read, refresh string
		input         map[string]any
	}{
		{"bam.ipam.address.get", "bam.ip.refresh", args},
		{"bam.dns.zone.get", "bam.dns.zone.get.refresh", map[string]any{"domain": "example.test", "view": 10}},
		{"bam.bdds", "bam.bdds.refresh", nil},
	} {
		doc := call(lab, tc.read, tc.input)
		if doc["status"] == "ok" {
			t.Fatalf("%s reported success without evidence", tc.read)
		}
		actions := doc["next_actions"].([]any)
		if len(actions) != 1 {
			t.Fatalf("%s missing refresh suggestion: %v", tc.read, doc)
		}
		next := actions[0].(map[string]any)
		replay := next["arguments"].(map[string]any)
		if next["operation"] != tc.refresh || !maps.Equal(replay, tc.input) || replay == nil {
			t.Errorf("%s refresh suggestion: %v", tc.read, next)
		}
		evidence := doc["evidence"].(map[string]any)
		if evidence["source"] != "unavailable" || evidence["reason"] != "not_collected" || !reflect.DeepEqual(evidence["next_action"], next) {
			t.Errorf("%s missing evidence: %v", tc.read, evidence)
		}
	}
}
