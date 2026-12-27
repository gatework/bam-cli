package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/gatework/netops/v2/bootstrap"
)

func TestManagedChangeDirectory(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "gatework.yml"), []byte("layout_version: 3\n"), 0600); err != nil {
		t.Fatal(err)
	}
	env := bootstrap.Env{App: "bam", Environ: map[string]string{"GATEWORK_HOME": root, "GATEWORK_ENVIRONMENT": "lab"}}
	base := filepath.Join(root, "environments", "lab", "data", "changes", "bam")
	for _, tt := range []struct {
		hosts bool
		path  string
	}{{false, base}, {true, filepath.Join(base, "hosts")}} {
		got, err := changeDirectory(env, "lab", tt.hosts)
		if err != nil || got != tt.path {
			t.Errorf("changeDirectory(hosts=%v) = %q, %v", tt.hosts, got, err)
		}
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 1 {
		t.Fatalf("unexpected initialization: %v, %v", entries, err)
	}
}
