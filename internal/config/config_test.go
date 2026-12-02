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

func TestHostKeyPathsBeforeCreation(t *testing.T) {
	dir := t.TempDir()
	alias := filepath.Join(dir, "alias")
	if err := os.Symlink(dir, alias); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "strict"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	dangling := filepath.Join(dir, "dangling")
	if err := os.Symlink("uncreated", dangling); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, strict, proxy string
		same, invalid       bool
	}{
		{"through directory alias", "alias/new", "new", true, false},
		{"case variants before creation", "alias/NEW", "new", true, false},
		{"uncreated ancestor through alias", "new/sub/keys", "alias/new/sub/keys", true, false},
		{"separate new files", "new/strict", "alias/new/proxy", false, false},
		{"existing strict, dangling proxy", "strict", "dangling", false, true},
		{"uncreated strict, dangling proxy", "new", "dangling", false, true},
		{"dangling strict", "dangling", "new", false, true},
		{"dangling ancestor", "dangling/keys", "new", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			same, err := sameFilePath(filepath.Join(dir, tc.strict), filepath.Join(dir, tc.proxy))
			if (err != nil) != tc.invalid || same != tc.same {
				t.Fatalf("same=%t, err=%v", same, err)
			}
		})
	}
}
