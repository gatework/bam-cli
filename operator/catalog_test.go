package operator_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/gatework/bam-cli/operator"
	op "github.com/gatework/netops/operator"
)

func TestCatalogSeparatesReadRefreshAndPreview(t *testing.T) {
	t.Parallel()
	for _, ops := range [][]op.Operation{operator.Operations(), operator.OperationsForEnvironment("lab", "")} {
		registry, err := op.NewRegistry(ops)
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range ops {
			permission, scope := item.ManagedAccess()
			if permission == "" || scope == "" {
				t.Errorf("%s missing managed permission or scope", item.ID)
			}
			fields := item.InputSchema["properties"].(map[string]any)
			for _, field := range []string{"apply", "confirm", "confirmed-ip", "password", "api-token", "env-file", "config", "offline", "live"} {
				if _, ok := fields[field]; ok {
					t.Errorf("%s exposes %s", item.ID, field)
				}
			}
			switch permission {
			case "read":
				if item.Effect != "read" || !slices.Contains(item.Route, "--offline") {
					t.Errorf("%s missing offline scope: %v", item.ID, item.Route)
				}
			case "online_read":
				base, found := registry.Lookup(strings.TrimSuffix(item.ID, ".refresh"))
				if !found || base.Effect != "read" || item.Effect != "collect" || slices.Contains(item.Route, "--offline") {
					t.Errorf("unexpected refresh %s: %v", item.ID, item.Route)
				}
			case "operator_cli":
				if item.ID != "bam.change.apply" && (slices.Contains(item.Route, "--apply") || slices.Contains(item.Route, "--confirm")) {
					t.Errorf("%s generated an authorized command: %v", item.ID, item.Route)
				}
			}
		}
		for _, id := range []string{"bam.lookup", "bam.host.add", "bam.dhcp-pool.show", "bam.flush", "bam.forward", "bam.deploy.submit", "bam.dns.forward.get"} {
			if _, ok := registry.Lookup(id); ok {
				t.Errorf("obsolete route %s", id)
			}
		}
		for _, input := range []map[string]any{{"apply": true}, {"confirm": "anything"}, {"confirmed-ip": "192.0.2.20"}} {
			if err := registry.ValidateArguments("bam.host.resume", input); !errors.Is(err, op.ErrArguments) {
				t.Errorf("unexpected approval validation: %v", err)
			}
		}
	}
}

func TestRecordListingUsesOneOwnerOrZone(t *testing.T) {
	t.Parallel()
	reg, err := op.NewRegistry(operator.Operations())
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"bam.dns.record.list", "bam.dns.record.list.refresh"} {
		for _, tc := range []struct {
			input map[string]any
			valid bool
		}{
			{map[string]any{}, false},
			{map[string]any{"zone": "example.test"}, true},
			{map[string]any{"targets": []string{"one.example.test"}, "detail": true}, true},
			{map[string]any{"targets": []string{"one.example.test"}, "zone": "example.test"}, true},
			{map[string]any{"targets": []string{"one.example.test", "two.example.test"}}, false},
		} {
			if err := reg.ValidateArguments(id, tc.input); (err == nil) != tc.valid {
				t.Errorf("%s input %v: %v", id, tc.input, err)
			}
		}
	}
}

func TestLinkedReadsExecuteOfflineAndRecordGetRequiresZone(t *testing.T) {
	t.Parallel()
	ops := operator.Operations()
	for _, item := range ops {
		permission, _ := item.ManagedAccess()
		if permission != "read" && permission != "online_read" {
			continue
		}
		required, _ := item.InputSchema["required"].([]string)
		args := map[string]any{}
		for _, k := range required {
			args[k] = "1"
		}
		if strings.HasPrefix(item.ID, "bam.dns.record.") {
			args["zone"] = "example.test"
		}
		argv, err := item.CommandLine(args)
		if err != nil || slices.Contains(argv, "--offline") != (permission == "read") || !slices.Contains(argv, "--json") {
			t.Errorf("unexpected %s argv %q: %v", item.ID, argv, err)
		}
	}
	reg, err := op.NewRegistry(ops)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"bam.dns.record.get", "bam.dns.record.get.refresh"} {
		if err := reg.ValidateArguments(id, map[string]any{"id": "1"}); !errors.Is(err, op.ErrArguments) {
			t.Errorf("%s accepted a record ID with no parent zone: %v", id, err)
		}
	}
}
