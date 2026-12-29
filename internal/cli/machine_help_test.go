package cli_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	ncli "github.com/gatework/netops/v2/cli"
)

func TestMachineHelpWithoutSettings(t *testing.T) {
	t.Parallel()
	root := filepath.Join(t.TempDir(), "missing")
	for _, tc := range []struct {
		args          []string
		command, flag string
	}{
		{[]string{"--help", "--json"}, "bam", "json"},
		{[]string{"ip", "--help", "--json"}, "bam ip", "detail"},
		{[]string{"ip", "--format=json", "-h"}, "bam ip", "detail"},
		{[]string{"--format", "json", "ip", "--help"}, "bam ip", "detail"},
		{[]string{"help", "ip", "--json"}, "bam ip", "detail"},
		{[]string{"dns", "lookup", "--help", "--format=json"}, "bam dns lookup", "json"},
	} {
		code, out, diag := invokeHuman(t, filepath.Join(root, "missing.yml"), tc.args...)
		var doc struct {
			Status, Operation string
			Result            struct {
				Command, Usage, Description string
				ProjectURL                  string `json:"project_url"`
				Flags                       []struct{ Name string }
			}
		}
		if err := json.Unmarshal([]byte(out), &doc); err != nil || code != 0 || diag != "" || doc.Status != "ok" || doc.Operation != "bam.help" || doc.Result.Command != tc.command || doc.Result.Usage == "" || doc.Result.Description == "" {
			t.Fatalf("%v: code=%d err=%v command=%q operation=%q diag=%q out=%.260s", tc.args, code, err, doc.Result.Command, doc.Operation, diag, out)
		}
		if doc.Result.ProjectURL != ncli.ProjectURL {
			t.Errorf("%v: project_url = %q", tc.args, doc.Result.ProjectURL)
		}
		if !slices.ContainsFunc(doc.Result.Flags, func(f struct{ Name string }) bool { return f.Name == tc.flag }) {
			t.Errorf("%v: missing flag %q", tc.args, tc.flag)
		}
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Errorf("help initialized settings: %v", err)
	}
}

func TestHelpFooter(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"--help"}, {"help", "dns"}, {"dns", "lookup", "--help"}} {
		code, out, diag := invokeHuman(t, "/missing/bam.yml", args...)
		if code != 0 || diag != "" || strings.Count(out, ncli.ProjectURL) != 1 || strings.Count(out, "bam commands --json") != 1 {
			t.Errorf("%v: code=%d diag=%q help=%q", args, code, diag, out)
		}
	}
}
