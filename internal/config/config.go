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

	"github.com/gatework/netops/bootstrap"
	"github.com/gatework/netops/secret"
)

// Settings groups the public operational configuration.
type Settings struct {
	BAM  BAM  `yaml:"bam" json:"bam"`
	DNS  DNS  `yaml:"dns" json:"dns"`
	IPAM IPAM `yaml:"ipam" json:"ipam"`
	SSH  SSH  `yaml:"ssh" json:"ssh"`
}

// BAM defines the address manager endpoint and configuration scope.
type BAM struct {
	Password        yamlPassword `yaml:"password,omitempty" json:"-"`
	URL             string       `yaml:"url" json:"url"`
	ConfigurationID int64        `yaml:"configuration_id" json:"configuration_id"`
	Username        string       `yaml:"username" json:"username"`
	CAFile          string       `yaml:"ca_file" json:"ca_file,omitempty"`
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
	Password        yamlPassword      `yaml:"password,omitempty" json:"-"`
	ProxyHosts      []string          `yaml:"proxy_hosts,omitempty" json:"proxy_hosts,omitempty"`
	ProxyKnownHosts string            `yaml:"-" json:"proxy_known_hosts,omitempty"`
	HostNames       map[string]string `yaml:"host_names,omitempty" json:"host_names,omitempty"`
	Hosts           []string          `yaml:"hosts" json:"hosts"`
	Username        string            `yaml:"username" json:"username"`
	KnownHosts      string            `yaml:"known_hosts" json:"known_hosts,omitempty"`
	IdentityFile    string            `yaml:"identity_file" json:"identity_file,omitempty"`
	HostTimeout     time.Duration     `yaml:"host_timeout" json:"host_timeout"`
}

type yamlPassword struct{ secret.Secret }

// UnmarshalText wraps the configured value in a redacting credential type.
func (p *yamlPassword) UnmarshalText(value []byte) error {
	p.Secret = secret.New(string(value))
	return nil
}

// Load resolves the configuration path and validates its public fields.
func Load(ctx context.Context, path string) (Settings, string, error) {
	home, _ := os.UserHomeDir()
	if path == "" {
		path = os.Getenv("BAM_CONFIG")
	}
	if path == "" {
		path = (bootstrap.Env{App: "bam", Home: home}).ConfigPath()
	}
	path = bootstrap.ResolvePath(path, ".", home)
	var settings Settings
	body, _, err := bootstrap.ReadFile(ctx, path, false)
	if err != nil {
		return settings, path, fmt.Errorf("读取配置文件 %q 失败：%w", path, err)
	}
	settings, err = decode(body)
	if err != nil {
		return settings, path, err
	}
	base := filepath.Dir(path)
	settings.BAM.CAFile = bootstrap.ResolvePath(settings.BAM.CAFile, base, home)
	settings.SSH.IdentityFile = bootstrap.ResolvePath(settings.SSH.IdentityFile, base, home)
	settings.SSH.KnownHosts = bootstrap.ResolvePath(settings.SSH.KnownHosts, base, home)
	if len(settings.SSH.ProxyHosts) > 0 {
		settings.SSH.ProxyKnownHosts = filepath.Join(base, "bam-proxy.known_hosts")
		strictPath := settings.SSH.KnownHosts
		if strictPath == "" {
			strictPath = filepath.Join(home, ".ssh", "known_hosts")
		}
		if err := checkKnownHostsPaths(strictPath, settings.SSH.ProxyKnownHosts); err != nil {
			return Settings{}, path, err
		}
	}
	return settings, path, nil
}

func checkKnownHostsPaths(strict, proxy string) error {
	strict, err := filepath.Abs(strict)
	if err != nil {
		return err
	}
	proxy, err = filepath.Abs(proxy)
	if err != nil {
		return err
	}
	strictInfo, err := knownHostsInfo(strict)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	proxyInfo, err := knownHostsInfo(proxy)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	// On first use the file may not exist yet, but the directories can already be aliases.
	if strictInfo == nil && proxyInfo == nil && filepath.Base(strict) == filepath.Base(proxy) {
		strictInfo, _ = os.Stat(filepath.Dir(strict))
		proxyInfo, _ = os.Stat(filepath.Dir(proxy))
	}
	if strict == proxy || os.SameFile(strictInfo, proxyInfo) {
		return errors.New("代理指纹文件必须与常规 known_hosts 分开")
	}
	return nil
}

func knownHostsInfo(path string) (os.FileInfo, error) {
	info, err := os.Stat(path)
	if !errors.Is(err, os.ErrNotExist) {
		return info, err
	}
	if _, err := os.Lstat(path); err != nil {
		return nil, err
	}
	// A dangling link may start pointing into the other store after the first SSH connection.
	return nil, fmt.Errorf("SSH 指纹文件 %q 指向不存在的文件，无法核对路径", path)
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
	if s.BAM.URL != "" {
		u, err := url.Parse(s.BAM.URL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" ||
			!slices.Contains([]string{"", "/", "/api/v2", "/api/v2/"}, u.Path) {
			return errors.New("bam.url 必须是 HTTP 或 HTTPS 服务地址，可包含 /api/v2")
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
