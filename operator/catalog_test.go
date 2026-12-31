package operator_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/gatework/bam-cli/operator"
	op "github.com/gatework/netops/v2/operator"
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
				if item.Effect != "read" || !slices.Contains(item.Route, "--offline") && item.ID != "bam.patrol" && item.ID != "bam.review" {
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
		if item.ID == "bam.patrol" || item.ID == "bam.review" {
			// A typed, archive-only source has no live argv path.
			if _, err := item.Invoke(t.Context(), map[string]any{"live": true}); permission != "read" || !errors.Is(err, op.ErrArguments) || !slices.Equal(item.Route, strings.Split(item.ID, ".")) {
				t.Fatalf("patrol must deny live requests: %s %v %v", permission, item.Route, err)
			}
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

func TestChangeReviewReferences(t *testing.T) {
	t.Parallel()
	attempt := strings.Repeat("a", 32)
	for _, ops := range [][]op.Operation{operator.Operations(), operator.OperationsForEnvironment("lab", "")} {
		reg, err := op.NewRegistry(ops)
		if err != nil {
			t.Fatal(err)
		}
		for _, action := range []string{"show", "verify"} {
			id := "bam.change." + action
			item, ok := reg.Lookup(id)
			if !ok {
				t.Fatal(id)
			}
			for _, ref := range []string{attempt, attempt + attempt, strings.ToUpper(attempt), ""} {
				args := map[string]any{"reference": ref}
				good := action == "show" && ref == attempt+attempt || action == "verify" && ref == attempt
				if err := reg.ValidateArguments(id, args); (err == nil) != good {
					t.Fatalf("%s %q validation: %v", id, ref, err)
				}
				if _, err := item.CommandLine(args); (err == nil) != good {
					t.Fatalf("%s %q route: %v", id, ref, err)
				}
				if !good {
					if _, err := item.Invoke(t.Context(), args); !errors.Is(err, op.ErrArguments) {
						t.Fatalf("%s dispatched %q: %v", id, ref, err)
					}
				}
			}
		}
	}
}

func TestHostStatusAccess(t *testing.T) {
	t.Parallel()
	reg, err := op.NewRegistry(operator.Operations())
	if err != nil {
		t.Fatal(err)
	}
	item, ok := reg.Lookup("bam.host.status")
	permission, scope := item.ManagedAccess()
	if !ok || item.Effect != "read" || permission != "sensitive_read" || scope != "environment" {
		t.Fatalf("status access: %t %s %s", ok, permission, scope)
	}
	for _, id := range []string{"../receipt", strings.Repeat("0", 31), strings.Repeat("0", 32)} {
		if err := reg.ValidateArguments(item.ID, map[string]any{"execution_id": id}); (err == nil) != (len(id) == 32) {
			t.Errorf("%q: %v", id, err)
		}
	}
}
