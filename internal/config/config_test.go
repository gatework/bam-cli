package config

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestStrictYAML(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, document string }{
		{"secret field", "bam: {api_token: hidden}"},
		{"mixed documents", "dns: {}\n---\nssh: {}"},
		{"userinfo", "bam: {url: 'https://user:secret@example.test'}"},
		{"duplicate views", "dns: {view_groups: {site: [10, 10]}}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := decode([]byte(tc.document)); err == nil {
				t.Fatal("invalid configuration accepted")
			}
		})
	}
	s, err := decode([]byte("bam: {url: 'https://bam.example.test', configuration_id: 1}\ndns: {view_groups: {site: [10, 11]}}"))
	if err != nil || s.SSH.HostTimeout != 3*time.Second {
		t.Fatalf("settings %#v, error %v", s, err)
	}
}

func TestExplicitHTTPEndpoint(t *testing.T) {
	t.Parallel()
	settings, err := decode([]byte("bam: {url: 'http://192.0.2.10/api/v2', configuration_id: 1}"))
	if err != nil || settings.BAM.URL != "http://192.0.2.10/api/v2" {
		t.Fatalf("无法加载显式 HTTP 地址，错误 %v", err)
	}
}

func TestProxyAndStrictHostKeyFiles(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "bam.yml")
	proxy := filepath.Join(dir, "bam-proxy.known_hosts")
	if err := os.WriteFile(proxy, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(proxy, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(proxy, filepath.Join(dir, "hardlink")); err != nil {
		t.Fatal(err)
	}
	for _, strict := range []string{"bam-proxy.known_hosts", proxy, "link", "hardlink", "separate"} {
		body := fmt.Sprintf("ssh: {known_hosts: %q, proxy_hosts: [proxy.example.test]}", strict)
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		_, _, err := Load(t.Context(), path)
		if (err == nil) != (strict == "separate") {
			t.Errorf("known_hosts %q: %v", strict, err)
		}
	}
}
