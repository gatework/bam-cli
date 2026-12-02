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

func TestLoadKeepsProxyKnownHostsSeparate(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	proxy := filepath.Join(dir, "bam-proxy.known_hosts")
	profile := filepath.Join(dir, "bam.yml")
	check := func(strict string, wantError bool) {
		t.Helper()
		input := fmt.Sprintf("ssh: {proxy_hosts: [proxy.example.test], known_hosts: %q}", strict)
		if err := os.WriteFile(profile, []byte(input), 0o600); err != nil {
			t.Fatal(err)
		}
		settings, _, err := Load(t.Context(), profile)
		if (err != nil) != wantError {
			t.Errorf("known_hosts %q: error %v, want error %t", strict, err, wantError)
		}
		if err == nil && settings.SSH.ProxyKnownHosts != proxy {
			t.Errorf("proxy file = %q, want %q", settings.SSH.ProxyKnownHosts, proxy)
		}
	}
	check("known_hosts", false)
	check("bam-proxy.known_hosts", true)
	check(proxy, true)
	alias := filepath.Join(t.TempDir(), "profile")
	if err := os.Symlink(dir, alias); err != nil {
		t.Fatal(err)
	}
	check(filepath.Join(alias, filepath.Base(proxy)), true)
	if err := os.Symlink(filepath.Base(proxy), filepath.Join(dir, "strict")); err != nil {
		t.Fatal(err)
	}
	check("strict", true)
	if err := os.WriteFile(proxy, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(proxy, filepath.Join(dir, "linked")); err != nil {
		t.Fatal(err)
	}
	check("linked", true)
	check("strict", true)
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
