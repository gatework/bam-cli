package cli_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gatework/bam-cli/internal/cli"
	"github.com/gatework/netops/v2/term"
)

func TestMachineFailureAndScopedRefresh(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("GATEWORK_ENVIRONMENT", "lab")
	t.Setenv("BAM_CONFIG", filepath.Join(dir, "bam.yml"))
	t.Setenv("GATEWORK_DATA_HOME", filepath.Join(dir, "data"))
	t.Setenv("GATEWORK_CONFIG_HOME", dir)
	if err := os.WriteFile(filepath.Join(dir, "bam.yml"), []byte("environment: lab\nbam: {url: https://127.0.0.1:1, configuration_id: 1}\ndns: {default_view: 10}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	const hidden = "private-input-marker"
	for _, tc := range []struct {
		args          []string
		code          int
		field, reason string
	}{
		{[]string{"ip", hidden, "--json"}, 2, "target", "invalid_value"},
		{[]string{"dns", "zone", "get", "x.test", "--view", hidden, "--format", "json"}, 2, "view", "invalid_value"},
		{[]string{"ip", "--" + hidden, "--json"}, 2, "", "unknown_field"},
	} {
		var out, diag bytes.Buffer
		code := cli.Run(t.Context(), tc.args, &out, &diag)
		var d struct {
			Status string
			Issues []term.Issue
		}
		if code != tc.code || json.Unmarshal(out.Bytes(), &d) != nil || strings.Contains(out.String()+diag.String(), hidden) || d.Status != "invalid" || len(d.Issues) != 1 || d.Issues[0].Field != tc.field || d.Issues[0].Reason != tc.reason {
			t.Fatalf("%v: %d %s %s", tc.args, code, out.Bytes(), diag.Bytes())
		}
	}
	var out, diag bytes.Buffer
	code := cli.Run(t.Context(), []string{"dns", "lookup", "one.test", "two.test", "--view", "42", "--client-matches", "--offline", "--json"}, &out, &diag)
	var doc struct {
		Next []struct {
			Operation string
			Arguments map[string]any
			CLI       []string
		} `json:"next_actions"`
	}
	if code != 1 || json.Unmarshal(out.Bytes(), &doc) != nil || len(doc.Next) != 1 {
		t.Fatalf("miss %d %s %s", code, out.Bytes(), diag.Bytes())
	}
	action := doc.Next[0]
	if action.Operation != "bam.dns.lookup.refresh" || action.Arguments["view"] != float64(42) || action.Arguments["environment"] != "lab" || action.Arguments["client-matches"] != true || len(action.CLI) < 3 || !slices.Equal(action.CLI[len(action.CLI)-3:], []string{"--", "one.test", "two.test"}) {
		t.Fatal(action)
	}
}
