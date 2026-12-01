package cli_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestDNSAndBatchPreviewDetailRequiresDryRun(t *testing.T) {
	path, bam := mockDNSScope(t, 1)
	for _, args := range [][]string{
		{"dns", "app.example.test", "192.0.2.2"},
		{"batch", "unused.yml", "--dry-run=false"},
	} {
		code, out, errs := invokeHuman(t, path, append(args, "--detail")...)
		if code != 2 || out != "" || !strings.Contains(errs, "--dry-run") || bam.requests.Load() != 0 {
			t.Errorf("%v: exit %d, requests %d, stdout %s, stderr %s", args, code, bam.requests.Load(), out, errs)
		}
	}
}

func TestBatchAndDirectRecordSharePreview(t *testing.T) {
	path, bam := mockDNSScope(t, 1)
	file := filepath.Join(t.TempDir(), "changes.yml")
	const manifest = `tasks:
  - {action: record, name: bad.example.test, view: null, addresses: [192.0.2.3]}
  - {action: record, name: app.example.test, view: 12, addresses: [192.0.2.2], replace: true}
`
	if err := os.WriteFile(file, []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, detail := range []bool{false, true} {
		flags := []string{"--dry-run", "--no-deploy"}
		if detail {
			flags = append(flags, "--detail")
		}
		args := []string{"dns", "app.example.test", "192.0.2.2", "--replace", "--view=12"}
		code, direct, errs := invokeHuman(t, path, slices.Concat(args, flags)...)
		if code != 0 || errs != "" || !strings.Contains(direct, "192.0.2.1") || !strings.Contains(direct, "192.0.2.2") {
			t.Fatalf("direct: exit %d, stdout %s, stderr %s", code, direct, errs)
		}
		body, _, ok := strings.Cut(direct, "执行时仅写入 BAM")
		if !ok {
			t.Fatalf("missing deployment mode: %s", direct)
		}
		code, out, _ := invokeHuman(t, path, slices.Concat([]string{"batch", file}, flags)...)
		if code != 1 || !strings.Contains(out, "bad.example.test") || !strings.Contains(out, "参数有误") ||
			!strings.Contains(out, strings.TrimSpace(body)) || strings.Count(out, "执行时仅写入 BAM") != 1 {
			t.Errorf("batch: exit %d, stdout %s; direct preview %s", code, out, direct)
		}
	}
	if bam.writes.Load() != 0 {
		t.Fatalf("preview made %d writes", bam.writes.Load())
	}
}

func TestBatchPreviewListsDeploymentAfterRecords(t *testing.T) {
	path, bam := mockDNSScope(t, 1)
	file := filepath.Join(t.TempDir(), "changes.yml")
	const manifest = `tasks:
  - {action: record, name: app.example.test, view: 12, addresses: [192.0.2.2]}
  - {action: record, name: app.example.test, view: 13, addresses: [192.0.2.3]}
  - {action: record, name: app.example.test, view: 11, addresses: [192.0.2.1]}
`
	if err := os.WriteFile(file, []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errs := invokeHuman(t, path, "batch", file, "--dry-run")
	if code != 0 || errs != "" || bam.writes.Load() != 0 || strings.Count(out, "resolver-a") != 1 ||
		!strings.Contains(out, "192.0.2.3") || !strings.Contains(out, "配置已一致") ||
		strings.Index(out, "resolver-a") < strings.Index(out, "配置已一致") {
		t.Fatalf("exit %d, writes %d, stdout %s, stderr %s", code, bam.writes.Load(), out, errs)
	}
}

func TestBatchPreviewExplainsSequentialReplacements(t *testing.T) {
	path, bam := mockDNSScope(t, 1)
	file := filepath.Join(t.TempDir(), "sequential.yml")
	const manifest = `tasks:
  - {action: record, name: app.example.test, view: 12, addresses: [192.0.2.2], replace: true}
  - {action: record, name: app.example.test, view: 13, addresses: [192.0.2.1], replace: true}
  - {action: record, name: app.example.test, view: 12, addresses: [192.0.2.3], replace: true}
`
	if err := os.WriteFile(file, []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errs := invokeHuman(t, path, "batch", file, "--dry-run", "--no-deploy")
	if code != 0 || errs != "" || bam.writes.Load() != 0 || strings.Count(out, "单项预览") != 1 ||
		!strings.Contains(out, "3. 单项预览") || !strings.Contains(out, "第 1 项") || !strings.Contains(out, "重新读取") {
		t.Fatalf("exit %d, stdout %s, stderr %s", code, out, errs)
	}
}

func TestPreviewIdentifiesNewRecordsInExecutionOrder(t *testing.T) {
	path, _ := mockDNSScope(t, 1)
	code, out, errs := invokeHuman(t, path, "dns", "app.example.test", "192.0.2.99", "192.0.2.55",
		"--view=12", "--replace", "--dry-run", "--no-deploy", "--detail")
	first := strings.Index(out, "新建 DNS 记录 · A 192.0.2.99")
	second := strings.Index(out, "新建 DNS 记录 · A 192.0.2.55")
	if code != 0 || errs != "" || first < 0 || second <= first || strings.Index(out, "删除 DNS 记录") <= second {
		t.Fatalf("exit %d, stdout %s, stderr %s", code, out, errs)
	}
}

func TestNoopPreviewWithNoDeployDoesNotAnnounceWrites(t *testing.T) {
	path, bam := mockDNSScope(t, 1)
	file := filepath.Join(t.TempDir(), "unchanged.yml")
	if err := os.WriteFile(file, []byte("tasks:\n  - {action: record, name: app.example.test, addresses: [192.0.2.1]}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"dns", "app.example.test", "192.0.2.1"}, {"batch", file}} {
		code, out, errs := invokeHuman(t, path, append(args, "--dry-run", "--no-deploy")...)
		if code != 0 || errs != "" || !strings.Contains(out, "一致") || strings.Contains(out, "执行时仅写入 BAM") ||
			bam.writes.Load() != 0 {
			t.Errorf("%v: exit %d, stdout %s, stderr %s", args, code, out, errs)
		}
	}
}
