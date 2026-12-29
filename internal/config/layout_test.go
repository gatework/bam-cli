package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/gatework/netops/v2/bootstrap"
)

func TestValidateLayoutSettings(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	env := bootstrap.Env{App: "bam", Environ: map[string]string{"GATEWORK_HOME": root, "GATEWORK_ENVIRONMENT": "lab"}}
	doc := bootstrap.SettingsFile{Path: env.ConfigPath(), Body: []byte("cache_node_ssh: {identity_file: ../secrets/missing}\n")}
	if err := ValidateLayoutSettings(env, doc); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{
		"environment: ''", "cache_node_ssh: {identity_file: ../config/key}",
		"bam: {url: http://example.test}", "dns: {default_view: -1}", "wrong: unknown",
	} {
		doc.Body = []byte(body)
		if err := ValidateLayoutSettings(env, doc); err == nil {
			t.Errorf("accepted %q", body)
		}
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Fatal("inspection wrote files", err)
	}
}

func TestManagedTrustFilesRejectDirectories(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"known_hosts", "bam-proxy.known_hosts"} {
		env := bootstrap.Env{App: "bam", Environ: map[string]string{"GATEWORK_HOME": t.TempDir()}}
		if err := os.MkdirAll(filepath.Join(env.ConfigDir(), name), 0700); err != nil {
			t.Fatal(err)
		}
		doc := bootstrap.SettingsFile{Path: env.ConfigPath(), Body: []byte("cache_node_ssh: {proxy_hosts: [proxy.example.test]}")}
		if err := ValidateLayoutSettings(env, doc); err == nil {
			t.Fatalf("accepted directory as %s", name)
		}
	}
}
