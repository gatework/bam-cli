package config

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/gatework/netops/v2/bootstrap"
)

// Settings groups the public operational configuration.
type Settings struct {
	Environment string `yaml:"environment,omitempty" json:"environment"`
	DHCP        DHCP   `yaml:"dhcp" json:"dhcp"`
	BAM         BAM    `yaml:"bam" json:"bam"`
	DNS         DNS    `yaml:"dns" json:"dns"`
	IPAM        IPAM   `yaml:"ipam" json:"ipam"`
	SSH         SSH    `yaml:"cache_node_ssh" json:"cache_node_ssh"`
}

// BAM defines the address manager endpoint and configuration scope.
type BAM struct {
	URL             string `yaml:"url" json:"url"`
	ConfigurationID int64  `yaml:"configuration_id" json:"configuration_id"`
	Username        string `yaml:"username" json:"username"`
	CAFile          string `yaml:"ca_file" json:"ca_file,omitempty"`
}

// DNS describes the views and roles used by the DNS workflows.
type DNS struct {
	DefaultView       int64                     `yaml:"default_view" json:"default_view"`
	ViewGroups        map[string][]int64        `yaml:"view_groups" json:"view_groups"`
	PrimaryInterfaces map[int64]int64           `yaml:"primary_interfaces" json:"primary_interfaces"`
	ForwardProfiles   map[string]ForwardProfile `yaml:"forward_profiles" json:"forward_profiles"`
	ForwarderGroups   map[string][]netip.Addr   `yaml:"forwarder_groups,omitempty" json:"forwarder_groups,omitempty"`
	ResponsePolicyID  int64                     `yaml:"response_policy_id" json:"response_policy_id"`
}

// ForwardProfile maps a forwarding policy to authoritative interfaces.
type ForwardProfile struct {
	Primary     int64   `yaml:"primary" json:"primary"`
	Secondaries []int64 `yaml:"secondaries" json:"secondaries"`
}

// IPAM holds the network deletion protection scope.
type IPAM struct {
	ProtectedNetworkIDs []int64 `yaml:"protected_network_ids" json:"protected_network_ids"`
}

// SSH configures access to the cache nodes.
type SSH struct {
	ProxyHosts      []string          `yaml:"proxy_hosts,omitempty" json:"proxy_hosts,omitempty"`
	ProxyKnownHosts string            `yaml:"-" json:"proxy_known_hosts,omitempty"`
	HostNames       map[string]string `yaml:"host_names,omitempty" json:"host_names,omitempty"`
	Hosts           []string          `yaml:"hosts" json:"hosts"`
	Username        string            `yaml:"username" json:"username"`
	KnownHosts      string            `yaml:"known_hosts" json:"known_hosts,omitempty"`
	IdentityFile    string            `yaml:"identity_file" json:"identity_file,omitempty"`
	HostTimeout     time.Duration     `yaml:"host_timeout" json:"host_timeout"`
}

// DHCP supplies site-specific defaults only when provisioning a new network.
type DHCP struct {
	DefaultDNS []string `yaml:"default_dns,omitempty" json:"default_dns,omitempty"`
}

// Load resolves the configuration path and validates its public fields.
func Load(ctx context.Context, path string) (Settings, string, error) {
	return LoadEnvironment(ctx, path, "default")
}

// LoadEnvironment never falls back from a named environment to the default server.
func LoadEnvironment(ctx context.Context, path, name string) (Settings, string, error) {
	home, _ := os.UserHomeDir()
	layout := bootstrap.Env{App: "bam", Home: home, Environ: bootstrap.Environ(os.Environ())}
	if name == "" || !filepath.IsLocal(name) || filepath.Base(name) != name || name == "." {
		return Settings{}, "", errors.New("环境名无效")
	}
	expected := layout.ConfigPath()
	if layout.Managed() {
		expected = layout.Paths(name).ConfigFile()
	} else if name != "default" {
		expected = filepath.Join(layout.ConfigDir(), "environments", name, "bam.yml")
	}
	if path == "" {
		path = os.Getenv("BAM_CONFIG")
	}
	if path == "" {
		path = expected
	}
	path = bootstrap.ResolvePath(path, ".", home)
	if layout.Managed() && (path == "" || layout.CheckConfigPath(path) != nil) {
		return Settings{}, "", errors.New("BAM 配置文件必须位于当前环境的 config 目录内")
	}
	body, _, err := bootstrap.ReadFile(ctx, path, false)
	if err != nil {
		return Settings{}, path, fmt.Errorf("读取配置文件 %q 失败：%w", path, err)
	}
	return parseDocument(layout, bootstrap.SettingsFile{Path: path, Body: body}, name, expected)
}

// ValidateLayoutSettings applies the CLI's scope and path checks without
// opening any credentials, contacting BAM or creating a trust file.
func ValidateLayoutSettings(env bootstrap.Env, doc bootstrap.SettingsFile) error {
	if !env.Managed() || doc.Path == "" || env.CheckConfigPath(doc.Path) != nil {
		return bootstrap.ErrConfig
	}
	_, _, err := parseDocument(env, doc, env.EnvironmentName(nil), env.ConfigPath())
	return err
}

func parseDocument(layout bootstrap.Env, doc bootstrap.SettingsFile, name, expected string) (Settings, string, error) {
	path, home := doc.Path, layout.Home
	settings, err := decode(doc.Body)
	if err != nil {
		return settings, path, err
	}
	if layout.Managed() {
		if err := bootstrap.CheckModuleSettings(doc.Body); err != nil {
			return Settings{}, path, fmt.Errorf("%w: %w", bootstrap.ErrConfig, err)
		}
		settings.Environment = name
	}
	if settings.Environment == "" {
		settings.Environment = "default"
		if filepath.Clean(path) == filepath.Clean(expected) {
			settings.Environment = name
		}
	}
	if settings.Environment != name {
		return Settings{}, path, errors.New("配置与所选环境不符，请核对 environment 或使用对应环境的 bam.yml")
	}
	base := filepath.Dir(path)
	settings.BAM.CAFile = bootstrap.ResolvePath(settings.BAM.CAFile, base, home)
	settings.SSH.IdentityFile = bootstrap.ResolvePath(settings.SSH.IdentityFile, base, home)
	settings.SSH.KnownHosts = bootstrap.ResolvePath(settings.SSH.KnownHosts, base, home)
	if layout.Managed() {
		base = filepath.Dir(expected)
		if err := checkManagedPaths(layout, name, &settings); err != nil {
			return Settings{}, path, err
		}
	}
	if len(settings.SSH.ProxyHosts) > 0 {
		if err := setupProxyHosts(layout, base, home, &settings); err != nil {
			return Settings{}, path, err
		}
	}
	return settings, path, nil
}

func setupProxyHosts(layout bootstrap.Env, base, home string, settings *Settings) error {
	settings.SSH.ProxyKnownHosts = filepath.Join(base, "bam-proxy.known_hosts")
	if _, err := layout.ManagedKnownHosts(settings.SSH.ProxyKnownHosts); err != nil {
		return errors.New("代理指纹文件路径无效")
	}
	strictPath := settings.SSH.KnownHosts
	if strictPath == "" {
		strictPath = filepath.Join(home, ".ssh", "known_hosts")
	}
	same, err := sameFilePath(strictPath, settings.SSH.ProxyKnownHosts)
	if err != nil {
		return fmt.Errorf("核对 SSH 指纹文件：%w", err)
	}
	if same {
		return errors.New("代理指纹文件必须与常规 known_hosts 分开")
	}
	return nil
}

// A proxy may update only its own environment's trust file. Even when a
// custom document is selected the proxy path is bound to the config root.
func checkManagedPaths(layout bootstrap.Env, name string, s *Settings) error {
	knownHosts, err := layout.ManagedKnownHosts(s.SSH.KnownHosts)
	if err != nil || layout.CheckConfigPath(s.BAM.CAFile) != nil {
		return errors.New("CA 和主机指纹文件必须位于当前环境的 config 目录内")
	}
	s.SSH.KnownHosts = knownHosts
	if identity := s.SSH.IdentityFile; identity != "" {
		rel, err := filepath.Rel(layout.Paths(name).Secrets(), identity)
		if err != nil || rel == "." || !filepath.IsLocal(rel) || layout.CheckPath(identity) != nil {
			return errors.New("SSH 密钥文件必须位于当前环境的 secrets 目录内")
		}
	}
	return nil
}

// sameFilePath compares existing files by identity. Before creation, compare
// their nearest existing directories by identity and the remaining components.
func sameFilePath(first, second string) (bool, error) {
	left, leftTail, err := existingPrefix(first)
	if err != nil {
		return false, err
	}
	right, rightTail, err := existingPrefix(second)
	if err != nil {
		return false, err
	}
	// A missing fingerprint filename must also be distinct on filesystems
	// with case-insensitive lookup. Existing files both have the relative tail ".".
	return os.SameFile(left, right) && strings.EqualFold(leftTail, rightTail), nil
}

func existingPrefix(path string) (os.FileInfo, string, error) {
	full, err := filepath.Abs(path)
	if err != nil {
		return nil, "", err
	}
	for prefix := full; ; prefix = filepath.Dir(prefix) {
		info, err := os.Stat(prefix)
		if err == nil {
			tail, err := filepath.Rel(prefix, full)
			return info, tail, err
		}
		if !errors.Is(err, os.ErrNotExist) || prefix == filepath.Dir(prefix) {
			return nil, "", err
		}
		// A missing component can be created later. A dangling link already
		// chooses a different destination and cannot be treated as missing.
		if _, linkErr := os.Lstat(prefix); linkErr == nil {
			return nil, "", fmt.Errorf("指纹路径中存在悬空符号链接 %q", prefix)
		} else if !errors.Is(linkErr, os.ErrNotExist) {
			return nil, "", linkErr
		}
	}
}

func decode(body []byte) (Settings, error) {
	settings := Settings{SSH: SSH{HostTimeout: 3 * time.Second}}
	decoder := yaml.NewDecoder(bytes.NewReader(body))
	decoder.KnownFields(true)
	if err := decoder.Decode(&settings); err != nil {
		return Settings{}, errors.New("配置文件中的 YAML 无效，请检查字段名称和类型")
	}
	var trailing yaml.Node
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return Settings{}, errors.New("配置文件必须包含一份 YAML 文档")
	}
	return settings, settings.validate()
}

func (s Settings) validate() error {
	for _, raw := range s.DHCP.DefaultDNS {
		if ip, err := netip.ParseAddr(raw); err != nil || !ip.Is4() || ip.IsUnspecified() || ip.IsMulticast() {
			return errors.New("dhcp.default_dns 需要有效的 IPv4 服务器地址")
		}
	}
	if s.BAM.URL != "" {
		u, err := url.Parse(s.BAM.URL)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" ||
			!slices.Contains([]string{"", "/", "/api/v2", "/api/v2/"}, u.Path) {
			return errors.New("bam.url 必须是 HTTPS 服务地址，可包含 /api/v2")
		}
	}
	if s.BAM.ConfigurationID < 0 || s.DNS.DefaultView < 0 || s.DNS.ResponsePolicyID < 0 || s.SSH.HostTimeout <= 0 {
		return errors.New("配置 ID、视图 ID、策略 ID 或 SSH 超时无效")
	}
	for name, ids := range s.DNS.ViewGroups {
		if strings.TrimSpace(name) == "" || !validIDs(ids) {
			return errors.New("每个视图组都需要名称和不重复的正整数视图 ID")
		}
	}
	for view, id := range s.DNS.PrimaryInterfaces {
		if view <= 0 || id <= 0 {
			return errors.New("主接口映射中的视图和接口 ID 必须是正整数")
		}
	}
	for name, target := range s.DNS.ForwardProfiles {
		if (name != "local" && name != "global") || !validIDs(append([]int64{target.Primary}, target.Secondaries...)) {
			return errors.New("转发配置名称必须为 local 或 global，接口 ID 必须为不重复的正整数")
		}
	}
	if err := validateForwarderGroups(s.DNS.ForwarderGroups); err != nil {
		return err
	}
	if len(s.IPAM.ProtectedNetworkIDs) > 0 && !validIDs(s.IPAM.ProtectedNetworkIDs) {
		return errors.New("受保护网段的 ID 必须是不重复的正整数")
	}
	return nil
}

func validateForwarderGroups(groups map[string][]netip.Addr) error {
	seen := make(map[netip.Addr]bool)
	for name, addresses := range groups {
		if name != "local" && name != "global" || len(addresses) == 0 {
			return errors.New("DNS 转发服务器分组必须为 local 或 global，并至少提供一个 IP 地址")
		}
		for _, address := range addresses {
			if !address.IsValid() || address.Zone() != "" || seen[address.Unmap()] {
				return errors.New("DNS 转发服务器分组需要有效且不重复的 IP 地址")
			}
			seen[address.Unmap()] = true
		}
	}
	return nil
}

func validIDs(ids []int64) bool {
	seen := make(map[int64]bool, len(ids))
	for _, id := range ids {
		if id <= 0 || seen[id] {
			return false
		}
		seen[id] = true
	}
	return len(ids) > 0
}
