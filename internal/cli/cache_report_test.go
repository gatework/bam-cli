package cli

import (
	"context"
	"strings"
	"testing"

	"github.com/gatework/bam-cli/internal/cache"
)

func TestCacheReportExplainsIndividualFailures(t *testing.T) {
	t.Parallel()
	var out strings.Builder
	rows := []cache.Result{
		{Host: "192.0.2.1:22", HostName: "BDDS01", State: "failed", Reason: "ssh: host_key"},
		{Host: "192.0.2.2:22", State: "unconfirmed", Reason: "context deadline exceeded"},
		{Host: "192.0.2.3:22", State: "failed", Reason: "ssh: unreachable"},
	}
	if err := writeCacheReport(&out, cache.Request{Name: "oa.example.test"}, rows, countCacheResults(rows)); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"oa.example.test", "设备", "BDDS01  ", "192.0.2.1", "主机密钥校验失败", "单台服务器的超时", "SSH 网络不可达", "失败 2 · 结果未确认 1"} {
		if !strings.Contains(out.String(), text) {
			t.Errorf("缺少 %q，实际输出 %s", text, out.String())
		}
	}
}

func TestCacheTaskStateUsesServerReceipts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		states []string
		want   string
	}{
		{[]string{"flushed", "skipped"}, "complete"},
		{[]string{"planned", "skipped"}, "planned"},
		{[]string{"planned", "failed"}, "partial"},
		{[]string{"flushed", "not_started"}, "partial"},
		{[]string{"unconfirmed", "not_started"}, "unconfirmed"},
		{[]string{"not_started", "not_started"}, "not_started"},
		{[]string{"skipped", "skipped"}, "failed"},
	} {
		var rows []cache.Result
		for _, state := range tc.states {
			rows = append(rows, cache.Result{State: state})
		}
		if got := taskState(rows, context.Canceled); got != tc.want {
			t.Errorf("%v: got %s, want %s", tc.states, got, tc.want)
		}
	}
}
