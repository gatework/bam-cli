package cli_test

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gatework/bam-cli/internal/cli"
	ncli "github.com/gatework/netops/v2/cli"
)

func TestHelpOutputFailure(t *testing.T) {
	t.Parallel()
	reader, output := io.Pipe()
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	defer output.Close()
	var diagnostic bytes.Buffer
	code := cli.Run(t.Context(), []string{"help", "deploy"}, output, &diagnostic)
	if code != 1 || !strings.Contains(diagnostic.String(), "标准输出") {
		t.Fatalf("exit %d, diagnostic %s", code, &diagnostic)
	}
}

func TestHelpWithoutConfiguration(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{nil, {"--help"}, {"help"}} {
		code, help, errs := invokeHuman(t, "/missing/bam.yml", args...)
		if code != 0 || errs != "" {
			t.Fatalf("help %v exit %d, output %q, errors %q", args, code, help, errs)
		}
		pos := -1
		for _, heading := range []string{"常用操作", "示例", "变更默认仅预览", "更多功能", "bam help <命令>"} {
			i := strings.Index(help, heading)
			if i <= pos {
				t.Fatalf("missing or misplaced %q in %s", heading, help)
			}
			pos = i
		}
		for _, want := range []string{"bam dns app.example.com 192.0.2.2", "ip-assign", "dns-forward", "dns-flush", "dhcp-pool", "ipam", "--apply --deploy"} {
			if !strings.Contains(help, want) {
				t.Errorf("missing %q in %s", want, help)
			}
		}
		for _, gone := range []string{"--example", "--live", "--dry-run", "--no-deploy"} {
			if strings.Contains(help, gone) {
				t.Errorf("obsolete %q in %s", gone, help)
			}
		}
	}
}

func TestDetailedHelpAndCompletion(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		args, want []string
	}{
		{[]string{"help", "dns"}, []string{"lookup", "zone", "record", "override", "blacklist", "--file", "CNAME", "--offline"}},
		{[]string{"help", "deploy"}, []string{"status", "wait", "--apply"}},
		{[]string{"help", "host"}, []string{"resume", "IPv4", "网段", "--deploy"}},
		{[]string{"help", "config", "check"}, []string{"--live"}},
		{[]string{"--json=false", "--help"}, []string{"常用操作"}},
		{[]string{"help", "deploy", "--format=text"}, []string{"部署", "--apply"}},
		{[]string{"deploy"}, []string{"用法", "status"}},
		{[]string{"dns", "record"}, []string{"可用命令", "list"}},
		{[]string{"completion"}, []string{"可用命令", "zsh"}},
		{[]string{"__complete", "deploy", "d"}, []string{"dns", "dhcp"}},
		{[]string{"__complete", "dns", "--format", ""}, []string{"json", "text"}},
	} {
		code, out, errs := invokeHuman(t, "/missing/bam.yml", tc.args...)
		if code != 0 {
			t.Fatalf("%v exit %d, errors %q", tc.args, code, errs)
		}
		for _, want := range tc.want {
			if !strings.Contains(out, want) {
				t.Errorf("%v missing %q in %s", tc.args, want, out)
			}
		}
	}
}

func TestMissingCommandJSON(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		args  []string
		field string
	}{
		{[]string{"--json"}, "command"},
		{[]string{"config", "--format", "json"}, "command"},
		{[]string{"completion", "--json"}, "command"},
		{[]string{"dns", "record", "--json"}, "command"},
		{[]string{"--json", "ipam", "network"}, "command"},
		{[]string{"dhcp", "reservation", "--json"}, "command"},
		{[]string{"deploy", "--json"}, "service"},
		{[]string{"deploy", "--apply", "--wait", "--format", "json"}, "service"},
		{[]string{"deploy", "--server-id", "10", "--json"}, "service"},
	} {
		code, out, diag := invokeNative(t, "/missing/bam.yml", tc.args...)
		var result struct {
			Status string
			Issues []struct{ Field, Reason string }
		}
		if code != 2 || json.Unmarshal([]byte(out), &result) != nil || result.Status != "invalid" ||
			len(result.Issues) != 1 || result.Issues[0].Field != tc.field || result.Issues[0].Reason != "required" {
			t.Errorf("%v exit %d, stdout %s, stderr %s", tc.args, code, out, diag)
		}
	}
}

func TestRemovedFlagsGiveCommandSpecificAdvice(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		args        []string
		want, avoid string
	}{
		{[]string{"deploy", "dns", "--no-deploy"}, "不要传 --apply", "仅保存"},
		{[]string{"deploy", "dns", "--dry-run"}, "仅预览目标", "--apply --deploy"},
		{[]string{"dns-flush", "app.example.test", "--dry-run"}, "仅预检", "--deploy"},
		{[]string{"ip", "192.0.2.2", "--dry-run"}, "查询无需此选项", "--apply"},
		{[]string{"--dry-run", "dns", "app.example.test", "192.0.2.2"}, "默认预览", "仅保存"},
		{[]string{"dns", "lookup", "app.example.test", "--no-deploy"}, "未知选项", "--apply"},
		{[]string{"dns", "app.example.test", "192.0.2.2", "--dry-run"}, "--apply --deploy", "仅预检"},
	} {
		code, out, diag := invokeHuman(t, "/missing/bam.yml", tc.args...)
		if code != 2 || out != "" || !strings.Contains(diag, tc.want) || strings.Contains(diag, tc.avoid) {
			t.Errorf("%v exit %d, stdout %s, stderr %s", tc.args, code, out, diag)
		}
	}
}

func TestInvalidCommandsExitTwo(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"bogus"}, {"help", "bogus"}, {"help", "deploy", "bogus"}, {"completion", "bogus"},
		{"completion", "zsh", "extra"}, {"deploy", "invalid-service"}, {"deploy", "submit", "dns"},
		{"dns", "bogus"}, {"dns", "zone", "bogus"}, {"dhcp", "reservation", "add", "192.0.2.20"},
		{"forward", "app.example.test"}, {"flush", "app.example.test"}, {"ip", "fix", "192.0.2.1"},
		{"host", "add", "node.example.test", "192.0.2.1"}, {"dhcp-pool", "show", "192.0.2.0/24"},
		{"ip", "192.0.2.1", "--live"}, {"ip", "192.0.2.1", "02:00:00:00:00:01"},
		{"dns", "app.example.test", "--apply"}, {"dns", "app.example.test", "--ttl", "123"},
		{"dns", "app.example.test", "192.0.2.1", "other.example.test"},
		{"dns", "app.example.test", "192.0.2.999"}, {"dns", "app.example.test", "192.0.2.1", "--offline"},
		{"dns", "app.example.test", "--cname", "other.example.test"},
		{"deploy", "dns", "--wait"}, {"deploy", "status", "not-an-id"},
	} {
		var out, errs bytes.Buffer
		if got := cli.Run(t.Context(), args, &out, &errs); got != 2 {
			t.Errorf("%v exit %d, stdout %q, stderr %q", args, got, out.String(), errs.String())
		}
	}
}

func TestOutputFormatWithOfflineConfiguration(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing.yml")
	for _, tc := range []struct {
		name    string
		flags   []string
		message string
	}{
		{"unsupported", []string{"--format", "yaml"}, "不支持的输出格式"},
		{"conflicting", []string{"--format", "text", "--json"}, "--format 与 --json 冲突"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			code, out, errs := invokeHuman(t, missing, append([]string{"config", "show"}, tc.flags...)...)
			valid := out == "" && strings.Contains(errs, tc.message)
			if tc.name == "conflicting" {
				var d struct{ Status string }
				valid = json.Unmarshal([]byte(out), &d) == nil && d.Status == "invalid" && strings.Contains(errs, "conflict")
			}
			if code != 2 || !valid || strings.Contains(errs, "文件不存在") {
				t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errs)
			}
		})
	}
	path := filepath.Join(dir, "bam.yml")
	if err := os.WriteFile(path, []byte("bam: {username: operator}"), 0o600); err != nil {
		t.Fatal(err)
	}
	var result string
	for _, flags := range [][]string{{"--json"}, {"--format", "json"}} {
		code, out, errs := invokeHuman(t, path, append([]string{"config", "show"}, flags...)...)
		var doc struct {
			Operation string
			Version   int `json:"result_version"`
			Schema    string
			Generated time.Time
			Result    json.RawMessage
		}
		if err := json.Unmarshal([]byte(out), &doc); err != nil || code != 0 || errs != "" ||
			doc.Schema != "gatework.operation.v2" || doc.Operation != "bam.config.show" || doc.Version != 1 || doc.Generated.IsZero() || !bytes.Contains(doc.Result, []byte("operator")) {
			t.Fatalf("%v: exit %d, stdout %q, stderr %q, decode %v", flags, code, out, errs, err)
		}
		if result != "" && result != string(doc.Result) {
			t.Fatalf("%v: result %s, want %s", flags, doc.Result, result)
		}
		result = string(doc.Result)
	}
}

func TestRecordListReportsMissingZoneAndCredential(t *testing.T) {
	for _, key := range []string{"BAM_PASSWORD", "BAM_API_TOKEN", "BAM_BEARER_TOKEN"} {
		t.Setenv(key, "")
	}
	path := filepath.Join(t.TempDir(), "bam.yml")
	if err := os.WriteFile(path, []byte("bam: {url: https://bam.example.test, configuration_id: 1, username: operator}"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		flags   []string
		message string
	}{
		{nil, "用 --zone 指定"},
		{[]string{"--zone", "example.test", "--view", "10"}, "缺少 BAM 凭据"},
	} {
		code, _, stderr := invokeHuman(t, path, append([]string{"dns", "record", "list"}, tc.flags...)...)
		if code != 2 || !strings.Contains(stderr, tc.message) {
			t.Errorf("flags %v: exit %d, stderr %s", tc.flags, code, stderr)
		}
	}
}

func TestCacheFlushRejectsMissingCredentialBeforeStartingHosts(t *testing.T) {
	t.Setenv("BAM_SSH_PASSWORD", "")
	path := filepath.Join(t.TempDir(), "bam.yml")
	data := []byte("cache_node_ssh: {username: operator, host_timeout: 1ns, hosts: [192.0.2.1, 192.0.2.2]}")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, names := range [][]string{{"oa.example.test"}, {"oa.example.test", "api.example.test"}} {
		var stdout, stderr bytes.Buffer
		args := append([]string{"--config", path, "dns-flush"}, names...)
		code := cli.Run(t.Context(), args, &stdout, &stderr)
		if code != 2 || stdout.Len() != 0 || strings.Contains(stderr.String(), "正在检查缓存服务器") ||
			!strings.Contains(stderr.String(), "请设置 BAM_SSH_PASSWORD") {
			t.Fatalf("%v: exit %d, stdout %q, stderr %q", names, code, stdout.String(), stderr.String())
		}
	}
}

func TestConfigRejectsPasswords(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "bam.yml")
	source := []byte("bam: {username: operator, password: fixture-bam}\ncache_node_ssh: {username: operator, password: 'fixture&secret#21'}")
	if err := os.WriteFile(path, source, 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errs := invoke(t, path, "config", "show")
	if code != 2 || strings.Contains(out+errs, "fixture&secret#21") || strings.Contains(out+errs, "fixture-bam") {
		t.Fatalf("config show returned an invalid or unsanitized result (exit %d)", code)
	}
}

func TestCacheHelpUsesChinese(t *testing.T) {
	t.Parallel()
	var out, stderr bytes.Buffer
	code := cli.Run(t.Context(), []string{"dns-flush", "--help"}, &out, &stderr)
	if code != 0 || !strings.Contains(out.String(), "用法") || !strings.Contains(out.String(), "指定域名") ||
		strings.Contains(out.String(), "Flags:") {
		t.Fatalf("exit %d, help %q, stderr %q", code, out.String(), stderr.String())
	}
}

func TestDailyOperationHelp(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"ip", "ip-assign", "dns", "dhcp-pool", "host", "dns-forward", "dns-flush"} {
		var out, stderr bytes.Buffer
		if code := cli.Run(t.Context(), []string{name, "--help"}, &out, &stderr); code != 0 || !strings.Contains(out.String(), "bam "+name+" ") {
			t.Errorf("%s: exit %d, output %s, errors %s", name, code, out.String(), stderr.String())
		}
	}
}

func TestVersionWithMachineOutput(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"--version", "--json"}, {"--format=json", "-v"}} {
		var out, diag bytes.Buffer
		code := cli.Run(t.Context(), args, &out, &diag)
		var doc struct {
			Schema    string
			Operation string
			Result    struct{ Version string }
		}
		if err := json.Unmarshal(out.Bytes(), &doc); err != nil || code != 0 || doc.Operation != "bam.version" || doc.Schema != "gatework.operation.v2" || doc.Result.Version == "" {
			t.Fatalf("%v: exit %d out %s err %s", args, code, out.String(), diag.String())
		}
	}
}

func TestCatalogSeparatesHelpGroupsFromRunnableParents(t *testing.T) {
	t.Parallel()
	var out, diag bytes.Buffer
	code := ncli.Discover(t.Context(), cli.OperatorCommands(), []string{"commands", "--json"}, &out, &diag)
	var doc struct {
		Result struct {
			Commands []struct {
				Path     string
				Runnable bool
			}
		}
	}
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil || code != 0 {
		t.Fatalf("catalog exit %d, output error %v: %s", code, err, diag.String())
	}
	paths := map[string]bool{}
	for _, c := range doc.Result.Commands {
		paths[c.Path] = c.Runnable
	}
	for name, want := range map[string]bool{"bam config": false, "bam dhcp": false, "bam ipam network": false, "bam dns": true, "bam deploy": true, "bam host": true, "bam ipam network get": true} {
		if got, ok := paths[name]; !ok || got != want {
			t.Errorf("%s: present=%t, runnable=%t, want runnable=%t", name, ok, got, want)
		}
	}
}
