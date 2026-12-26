package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
)

func TestConfigurationAndQueryScopeBelongToOneInvocation(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GATEWORK_CONFIG_HOME", dir)
	t.Setenv("GATEWORK_DATA_HOME", t.TempDir())
	t.Setenv("GATEWORK_ENVIRONMENT", "lab")
	cmd := &cobra.Command{Use: "bdds"}
	cmd.SetContext(t.Context())
	cmd.Flags().String("environment", "", "")
	path := filepath.Join(dir, "explicit.yml")
	write := func(env string) {
		t.Helper()
		body := "environment: " + env + "\nbam: {url: https://" + env + ".example.test, configuration_id: 10}\n"
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("lab")
	opts := &options{path: path}
	db, name, err := opts.queryDatabase(cmd)
	if err != nil || name != "lab" {
		t.Fatalf("selected environment %q: %v", name, err)
	}
	t.Setenv("GATEWORK_ENVIRONMENT", "other")
	first, _, err := load(cmd, opts)
	if err != nil || first.Environment != name {
		t.Fatalf("query scope changed to %s: %v", first.Environment, err)
	}
	write("other")
	second, _, err := load(cmd, opts)
	if err != nil || first.BAM.URL != second.BAM.URL {
		t.Fatalf("command changed its endpoint: %v", err)
	}
	fresh := &options{path: path}
	third, _, err := load(cmd, fresh)
	if err != nil || third.Environment != "other" || fresh.environment.database == db {
		t.Fatalf("independent command reused previous environment: %v", err)
	}
}
