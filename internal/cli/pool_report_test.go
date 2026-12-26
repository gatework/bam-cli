package cli_test

import (
	"bytes"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/gatework/bam-cli/internal/cli"
)

func TestPoolResultShowsConfigurationAndRunningTask(t *testing.T) {
	path, _ := mockPoolRoleWrites(t, false, "", 0, map[string]string{
		"POST /blocks/5/networks":  strings.Replace(dhcpNetwork, "192.0.2.254", "192.0.2.253", 1),
		"POST /networks/61/ranges": `{"id":62,"type":"IPv4DHCPRange","range":"192.0.2.1-192.0.2.200"}`,
		poolServerDeploy:           `{"id":903,"type":"FullDeployment","state":"RUNNING","service":"DHCPv4"}`,
	})
	var stdout, stderr bytes.Buffer
	args := []string{"--config", path, "dhcp-pool", "add", dhcpCIDR, "--server", "dhcp-a", "--gateway", "192.0.2.253", "--dns", "192.0.2.2,192.0.2.1", "--apply", "--deploy"}
	code := cli.Run(t.Context(), args, &stdout, &stderr)
	out, errs := stdout.String(), stderr.String()
	if code != 0 || errs != "" || !strings.HasPrefix(out, dhcpCIDR) || strings.Count(out, "\n") > 7 {
		t.Fatalf("exit %d, stdout %q, stderr %s", code, out, errs)
	}
	for _, want := range []string{"已写入 BAM", "192.0.2.1-192.0.2.200", "Option 3", "192.0.2.2、192.0.2.1",
		"DHCP 主服务器", "dhcp-a", "执行中", "任务 903", "bam deploy status 903"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %s", want, out)
		}
	}
	if strings.Count(out, "192.0.2.253") != 1 || strings.Count(out, "dhcp-a") != 1 || strings.Contains(out, "已完成") || strings.Contains(out, `"type"`) {
		t.Errorf("repeated configuration, premature completion or raw resource in %s", out)
	}
}

func TestPoolResultSavedRangeAndDetail(t *testing.T) {
	for _, detail := range []bool{false, true} {
		name := "summary"
		if detail {
			name = "detail"
		}
		t.Run(name, func(t *testing.T) {
			path, _ := mockPoolRoleWrites(t, false, "", 0)
			args := []string{"dhcp-pool", "add", dhcpCIDR, "--server", "dhcp-a", "--apply"}
			if detail {
				args = append(args, "--detail")
			}
			code, out, errs := invokeHuman(t, path, args...)
			if code != 0 || errs != "" || !strings.Contains(out, "已保存") || !strings.Contains(out, "尚未部署") ||
				!strings.Contains(out, "dhcp-a") || !strings.Contains(out, "192.0.2.1-192.0.2.200") ||
				strings.Contains(out, `"type"`) || strings.Contains(out, "任务") {
				t.Fatalf("exit %d, stdout %q, stderr %s", code, out, errs)
			}
			if detail {
				for _, want := range []string{"ID 61", "ID 71", "ID 62", "Option 3", "Option 6"} {
					if !strings.Contains(out, want) {
						t.Errorf("missing detail %q in %s", want, out)
					}
				}
			}
		})
	}
}

func TestPoolResultUsesExistingSelectedRangeAndNetworkOptions(t *testing.T) {
	path, calls := mockDHCPTargets(t, map[string]string{
		"GET /networks/61/deploymentOptions": resourcePage(scopedDNS, previewDNS, previewRouters),
		"GET /networks/61/ranges":            resourcePage(dhcpPool, secondPool),
	}, "")
	args := []string{"dhcp-pool", "add", dhcpCIDR, "--start", "192.0.2.80", "--end", "192.0.2.90", "--apply"}
	code, out, errs := invokeHuman(t, path, args...)
	if code != 0 || errs != "" || len(writeCalls(calls())) != 0 || strings.Contains(out, "已写入") ||
		strings.Contains(out, "192.0.2.10-") || strings.Contains(out, "203.0.113.53") {
		t.Fatalf("exit %d, writes %v, stdout %s, stderr %s", code, writeCalls(calls()), out, errs)
	}
	for _, want := range []string{"已一致", "192.0.2.80-192.0.2.90", "192.0.2.254", "192.0.2.253", "192.0.2.53、192.0.2.54"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %s", want, out)
		}
	}
	code, out, errs = invokeHuman(t, path, append(args, "--detail")...)
	if code != 0 || errs != "" || !strings.Contains(out, "网段 ID 61") || !strings.Contains(out, "ID 66") || strings.Contains(out, "ID 62") {
		t.Fatalf("unchanged detail: exit %d, stdout %q, stderr %s", code, out, errs)
	}
}

func TestPoolReceiptConflictsStopDeployment(t *testing.T) {
	for _, tc := range []struct {
		name, route, receipt, id string
		args                     []string
		reads                    map[string]string
	}{
		{"old range after resize", "PUT /ranges/62", dhcpPool, "62",
			[]string{"dhcp-pool", "update", dhcpCIDR, "--start", "192.0.2.10", "--end", "192.0.2.23"}, nil},
		{"different range after creation", "POST /networks/61/ranges", dhcpPool, "62",
			[]string{"dhcp", "range", "add", dhcpCIDR, "--start", "192.0.2.25", "--end", "192.0.2.30"}, nil},
		{"changed DNS preference order", "PUT /deploymentOptions/64", previewDNS, "64",
			[]string{"dhcp-pool", "update", dhcpCIDR, "--dns", "192.0.2.54,192.0.2.53"}, map[string]string{
				"GET /networks/61/deploymentOptions": resourcePage(previewDNS), "GET /deploymentOptions/64": previewDNS,
			}},
		{"null DNS after creation", "POST /networks/61/deploymentOptions", `{"id":64,"type":"DHCPv4ClientOption","code":6,"value":null}`, "64",
			[]string{"dhcp-pool", "update", dhcpCIDR, "--dns", "192.0.2.53"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.reads == nil {
				tc.reads = make(map[string]string)
			}
			tc.reads[tc.route] = tc.receipt
			path, calls := mockDHCPTargets(t, tc.reads, "")
			code, out, errs := invoke(t, path, append(tc.args, "--apply", "--deploy")...)
			if code != 1 || errs == "" || !strings.Contains(out, `"state":"unconfirmed"`) ||
				!strings.Contains(out, `"result":{"id":`+tc.id) || !slices.Equal(writeCalls(calls()), []string{tc.route}) {
				t.Fatalf("exit %d, writes %v, result %s, stderr %s", code, writeCalls(calls()), out, errs)
			}
		})
	}
}

func TestPoolResultShowsTerminalWarningFromWait(t *testing.T) {
	path, _ := mockPoolRoleWrites(t, false, "", 0, map[string]string{
		"GET /deployments/1201": `{"id":1201,"type":"FullDeployment","state":"COMPLETED_WITH_WARNINGS","service":"DHCPv4","message":"Fixture warning"}`,
	})
	code, out, errs := invokeHuman(t, path, "dhcp-pool", "add", dhcpCIDR, "--server", "dhcp-a", "--apply", "--deploy", "--wait")
	if code != 0 || errs != "" || !strings.Contains(out, "已完成，存在告警 · 任务 1201") ||
		!strings.Contains(out, "Fixture warning") || strings.Contains(out, "bam deploy status") {
		t.Fatalf("exit %d, stdout %s, stderr %s", code, out, errs)
	}
}

func TestPoolResultIdentifiesInterruptedWrites(t *testing.T) {
	for _, tc := range []struct {
		name, fail, want string
		status           int
	}{
		{"approval", poolRolePost, "工作流 909", http.StatusAccepted},
		{"unverified role", "GET /deploymentRoles/71/interfaces", "ID 71", http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, _ := mockPoolRoleWrites(t, false, tc.fail, tc.status)
			code, out, errs := invokeHuman(t, path, "dhcp-pool", "add", dhcpCIDR, "--server", "dhcp-a", "--apply", "--deploy")
			if code != 1 || errs == "" || strings.Contains(out, `"type"`) || strings.Contains(out, "bam deploy status") {
				t.Fatalf("exit %d, stdout %s, stderr %s", code, out, errs)
			}
			for _, want := range []string{dhcpCIDR, "部分", "已完成", "ID 61", "未执行", "Option 6", tc.want, "重新预览"} {
				if !strings.Contains(out, want) {
					t.Errorf("missing %q in %s", want, out)
				}
			}
		})
	}
}

func TestPoolResultReportsEveryDeploymentAfterPartialSubmission(t *testing.T) {
	path, _ := mockDHCPTargets(t, nil, "POST /servers/201/deployments")
	code, out, _ := invokeHuman(t, path, "dhcp-pool", "update", dhcpCIDR, "--start", "192.0.2.10", "--end", "192.0.2.23", "--apply", "--deploy")
	if code != 1 || strings.Contains(out, `"type"`) {
		t.Fatalf("exit %d, stdout %s", code, out)
	}
	for _, want := range []string{"已写入 BAM", "部署未全部", "dhcp-a · BAM 拒绝提交部署", "dhcp-b · 已排队 · 任务 1202"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %s", want, out)
		}
	}
}
