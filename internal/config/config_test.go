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
		{"mixed documents", "dns: {}\n---\ncache_node_ssh: {}"},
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
		input := fmt.Sprintf("cache_node_ssh: {proxy_hosts: [proxy.example.test], known_hosts: %q}", strict)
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

func TestRejectPlaintextEndpoint(t *testing.T) {
	t.Parallel()
	_, err := decode([]byte("bam: {url: 'http://192.0.2.10/api/v2', configuration_id: 1}"))
	if err == nil {
		t.Fatal("accepted plaintext BAM endpoint")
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
		body := fmt.Sprintf("cache_node_ssh: {known_hosts: %q, proxy_hosts: [proxy.example.test]}", strict)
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

func TestNamedEnvironmentNeverFallsBackToDefault(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GATEWORK_CONFIG_HOME", dir)
	t.Setenv("BAM_CONFIG", "")
	root := filepath.Join(dir, "bam.yml")
	target := filepath.Join(dir, "environments", "lab", "bam.yml")
	if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
		t.Fatal(err)
	}
	write := func(path, body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(root, "bam: {url: https://default.example.test}")
	if _, path, err := LoadEnvironment(t.Context(), "", "lab"); err == nil || path != target {
		t.Fatalf("missing lab file: %q %v", path, err)
	}
	write(target, "bam: {url: https://lab.example.test}")
	s, _, err := LoadEnvironment(t.Context(), "", "lab")
	if err != nil || s.Environment != "lab" || s.BAM.URL != "https://lab.example.test" {
		t.Fatalf("selected wrong settings: %+v %v", s, err)
	}
	t.Setenv("BAM_CONFIG", root)
	if _, _, err := LoadEnvironment(t.Context(), "", "lab"); err == nil {
		t.Fatal("default selected via BAM_CONFIG")
	}
	write(target, "environment: another\nbam: {url: https://another.example.test}")
	if _, _, err := LoadEnvironment(t.Context(), target, "lab"); err == nil {
		t.Fatal("mismatched scope accepted")
	}
}

func TestManagedSettings(t *testing.T) {
	root := t.TempDir()
	t.Setenv("GATEWORK_HOME", root)
	t.Setenv("GATEWORK_ENVIRONMENT", "lab")
	t.Setenv("BAM_CONFIG", "")
	if err := os.WriteFile(filepath.Join(root, "gatework.yml"), []byte("layout_version: 4\n"), 0600); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(root, "environments", "lab")
	dir := filepath.Join(base, "config")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "bam.yml")
	write := func(doc string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(doc), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("cache_node_ssh: {proxy_hosts: [appliance.example], identity_file: ../secrets/id}\n")
	cfg, selected, err := LoadEnvironment(t.Context(), "", "lab")
	if err != nil || selected != path || cfg.Environment != "lab" ||
		cfg.SSH.IdentityFile != filepath.Join(base, "secrets", "id") ||
		cfg.SSH.KnownHosts != filepath.Join(dir, "known_hosts") ||
		cfg.SSH.ProxyKnownHosts != filepath.Join(dir, "bam-proxy.known_hosts") {
		t.Fatalf("managed settings = %+v, %q, %v", cfg, selected, err)
	}
	if entries, err := os.ReadDir(base); err != nil || len(entries) != 1 {
		t.Fatalf("settings read created runtime files: %v, %v", entries, err)
	}
	outside := filepath.Join(t.TempDir(), "valid.yml")
	if err := os.WriteFile(outside, []byte("bam: {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "alias.yml")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{outside, link} {
		if _, _, err := LoadEnvironment(t.Context(), file, "lab"); err == nil {
			t.Errorf("accepted external config %s", file)
		}
	}
	for _, document := range []string{
		"environment: other", "cache_node_ssh: {known_hosts: ../../other/config/known_hosts}",
		"cache_node_ssh: {identity_file: id}", "bam: {ca_file: ../ca.pem}",
	} {
		write(document)
		if _, _, err := LoadEnvironment(t.Context(), "", "lab"); err == nil {
			t.Errorf("accepted invalid reference %s", document)
		}
	}
}
