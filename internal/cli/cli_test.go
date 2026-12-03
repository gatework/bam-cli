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
	var out, errs bytes.Buffer
	code := cli.Run(t.Context(), []string{"--help"}, &out, &errs)
	if code != 0 || !strings.Contains(out.String(), "设置多值 A 记录") || strings.Contains(out.String(), "bam example.com") || !strings.Contains(out.String(), "bam --example") {
		t.Fatalf("help exit %d, output %q, errors %q", code, out.String(), errs.String())
	}
	help := out.String()
	commands := strings.Index(help, "\n查询\n")
	flags := strings.Index(help, "\n选项\n")
	if commands < 0 || flags <= commands {
		t.Fatalf("help sections out of order: %s", help)
	}
	out.Reset()
	code = cli.Run(t.Context(), []string{"--config", "/missing/bam.yml", "--example"}, &out, &errs)
	if code != 0 {
		t.Fatalf("example exit %d, errors %q", code, errs.String())
	}
	help = out.String()
	positions := []int{
		strings.Index(exampleLine(help, "bam example.com api.example.com"), "查询一个或多个域名"),
		strings.Index(exampleLine(help, "bam ip 192.0.2.20"), "查看 IP 分配状态"),
		strings.Index(exampleLine(help, "bam deploy status 42"), "查询部署结果"),
	}
	if positions[0] < 0 || positions[0] != positions[1] || positions[0] != positions[2] {
		t.Fatalf("example descriptions do not align: %s", help)
	}
}

func exampleLine(help, command string) string {
	_, examples, _ := strings.Cut(help, "\n示例\n")
	for line := range strings.SplitSeq(examples, "\n") {
		if strings.HasPrefix(line, "  "+command+"  ") {
			return line
		}
	}
	return ""
}

func TestInvalidCommandsExitTwo(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"bogus"}, {"help", "bogus"}, {"help", "deploy", "bogus"}, {"completion", "bogus"}, {"completion", "zsh", "extra"}, {"flush"}, {"deploy", "invalid-service"}, {"dns", "bogus"}, {"dns", "zone", "bogus"}, {"dhcp", "reservation", "add", "192.0.2.20"}, {"dns", "cache", "flush", "example.test", "--bogus"}} {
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
			Schema    string
			Generated time.Time
			Result    json.RawMessage
		}
		if err := json.Unmarshal([]byte(out), &doc); err != nil || code != 0 || errs != "" ||
			doc.Schema != "bam.config.show.v1" || doc.Generated.IsZero() || !bytes.Contains(doc.Result, []byte("operator")) {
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
		{[]string{"--zone", "example.test"}, "缺少 BAM 凭据"},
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
	data := []byte("ssh: {username: operator, host_timeout: 1ns, hosts: [192.0.2.1, 192.0.2.2]}")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, names := range [][]string{{"oa.example.test"}, {"oa.example.test", "api.example.test"}} {
		var stdout, stderr bytes.Buffer
		args := append([]string{"--config", path, "dns", "cache", "flush"}, names...)
		code := cli.Run(t.Context(), args, &stdout, &stderr)
		if code != 2 || stdout.Len() != 0 || strings.Contains(stderr.String(), "正在检查缓存服务器") ||
			!strings.Contains(stderr.String(), "请设置 BAM_SSH_PASSWORD") {
			t.Fatalf("%v: exit %d, stdout %q, stderr %q", names, code, stdout.String(), stderr.String())
		}
	}
}

func TestConfigShowOmitsPasswords(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "bam.yml")
	source := []byte("bam: {username: operator, password: fixture-bam}\nssh: {username: operator, password: 'fixture&secret#21'}")
	if err := os.WriteFile(path, source, 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errs := invoke(t, path, "config", "show")
	if code != 0 || !strings.Contains(out, "operator") || strings.Contains(out+errs, "fixture&secret#21") || strings.Contains(out+errs, "fixture-bam") || strings.Contains(out, "password") {
		t.Fatalf("config show returned an invalid or unsanitized result (exit %d)", code)
	}
}

func TestCacheHelpUsesChinese(t *testing.T) {
	t.Parallel()
	var out, stderr bytes.Buffer
	code := cli.Run(t.Context(), []string{"dns", "cache", "flush", "--help"}, &out, &stderr)
	if code != 0 || !strings.Contains(out.String(), "用法") || !strings.Contains(out.String(), "指定域名") ||
		strings.Contains(out.String(), "Flags:") {
		t.Fatalf("exit %d, help %q, stderr %q", code, out.String(), stderr.String())
	}
}

func TestDailyOperationHelp(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"ip-assign", "dns", "dhcp-pool"} {
		var out, stderr bytes.Buffer
		if code := cli.Run(t.Context(), []string{name, "--help"}, &out, &stderr); code != 0 || !strings.Contains(out.String(), "bam "+name+" ") {
			t.Errorf("%s: exit %d, output %s, errors %s", name, code, out.String(), stderr.String())
		}
	}
}
