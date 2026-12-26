package cli_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

const (
	previewRouters = `{"id":63,"type":"DHCPv4ClientOption","code":3,"value":["192.0.2.253"]}`
	previewDNS     = `{"id":64,"type":"DHCPv4ClientOption","code":6,"value":["192.0.2.53","192.0.2.54"]}`
	scopedDNS      = `{"id":65,"type":"DHCPv4ClientOption","code":6,"serverScope":{"id":201},"value":["203.0.113.53"]}`
	secondPool     = `{"id":66,"type":"IPv4DHCPRange","range":"192.0.2.80-192.0.2.90"}`
)

func hasPoolPreviewHeader(out string) bool {
	scope, body, ok := strings.Cut(out, "\n")
	return ok && strings.HasPrefix(scope, "环境  default · https://") && strings.HasSuffix(scope, " · 配置 1") &&
		strings.HasPrefix(body, dhcpCIDR+" · DHCP 地址池变更预览\n")
}

func TestPoolPreviewUpdatesSelectedPoolAndNetworkOptions(t *testing.T) {
	path, calls := mockDHCPTargets(t, map[string]string{
		"GET /networks/61/ranges":            resourcePage(dhcpPool, secondPool),
		"GET /networks/61/deploymentOptions": resourcePage(scopedDNS, previewDNS, previewRouters),
	}, "")
	args := []string{"dhcp-pool", "update", dhcpCIDR, "--range-id", "62", "--start", "192.0.2.10",
		"--end", "192.0.2.23", "--gateway", "192.0.2.252", "--dns", "192.0.2.54,192.0.2.53", "--deploy"}
	code, summary, stderr := invokeHuman(t, path, args...)
	if code != 0 || stderr != "" || !hasPoolPreviewHeader(summary) {
		t.Fatalf("summary exit %d, stdout %q, stderr %q", code, summary, stderr)
	}
	for _, s := range []string{
		"地址池 ID 62", "192.0.2.10-192.0.2.20 → 192.0.2.10-192.0.2.23",
		"网段网关", "192.0.2.254 → 192.0.2.252",
		"下发网关", "192.0.2.253 → 192.0.2.252",
		"下发 DNS", "192.0.2.53、192.0.2.54 → 192.0.2.54、192.0.2.53",
		"dhcp-a", "dhcp-b",
	} {
		if !strings.Contains(summary, s) {
			t.Errorf("summary missing %q: %s", s, summary)
		}
	}
	reads := calls()
	code, detail, stderr := invokeHuman(t, path, append(slices.Clone(args), "--detail")...)
	if code != 0 || stderr != "" {
		t.Fatalf("detail exit %d, stdout %q, stderr %q", code, detail, stderr)
	}
	_, ordered, found := strings.Cut(detail, "执行步骤\n")
	if !found {
		t.Fatalf("detail missing planned writes: %s", detail)
	}
	for _, id := range []string{"ID 61", "ID 63", "ID 64", "ID 62"} {
		_, ordered, found = strings.Cut(ordered, id)
		if !found {
			t.Fatalf("planned writes missing %s in execution order: %s", id, detail)
		}
	}
	for _, output := range []string{summary, detail} {
		if strings.Contains(output, "192.0.2.80") || strings.Contains(output, "203.0.113.53") {
			t.Errorf("unselected range or server override in preview: %s", output)
		}
	}
	code, data, stderr := invoke(t, path, append(slices.Clone(args), "--detail")...)
	if code != 0 || stderr != "" || !json.Valid([]byte(data)) || strings.Contains(data, "preview") {
		t.Fatalf("JSON exit %d, stdout %q, stderr %q", code, data, stderr)
	}
	all := calls()
	if len(writeCalls(all)) != 0 || len(all) != 3*len(reads) ||
		!slices.Equal(all[len(reads):2*len(reads)], reads) || !slices.Equal(all[2*len(reads):], reads) {
		t.Errorf("summary, detail and JSON must use identical reads: %v", all)
	}
}

func TestPoolPreviewShowsValidatedCreationDefaults(t *testing.T) {
	path, calls := mockDHCPTargets(t, map[string]string{
		"GET /networks": resourcePage(),
		"GET /blocks":   resourcePage(),
	}, "")
	code, out, stderr := invokeHuman(t, path, "dhcp-pool", "add", dhcpCIDR)
	if code != 0 || stderr != "" || !hasPoolPreviewHeader(out) {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out, stderr)
	}
	for _, s := range []string{"新建地址块", "192.0.0.0/16", "新建网段", "默认", "192.0.2.1-192.0.2.200",
		"网段网关", "下发网关", "192.0.2.254", "下发 DNS", "10.250.101.243", "仅写入 BAM"} {
		if !strings.Contains(out, s) {
			t.Errorf("new network preview missing %q: %s", s, out)
		}
	}
	if got := calls(); !slices.Equal(got, []string{"GET /networks", "GET /blocks"}) {
		t.Errorf("new network preview requests %v", got)
	}
}

func TestPoolPreviewUsesTheRangeAfterGatewayExclusion(t *testing.T) {
	path, calls := mockDHCPTargets(t, map[string]string{"GET /networks": resourcePage()}, "")
	code, out, stderr := invokeHuman(t, path, "dhcp-pool", "add", dhcpCIDR,
		"--gateway", "192.0.2.1", "--detail")
	if code != 0 || stderr != "" || !strings.Contains(out, "192.0.2.2-192.0.2.200（默认）") ||
		strings.Contains(out, "192.0.2.1（默认）") || !strings.Contains(out, "上级地址块 ID 5") ||
		strings.Contains(out, "新建地址块") {
		t.Fatalf("validated range preview exit %d, stdout %q, stderr %q", code, out, stderr)
	}
	if got := calls(); !slices.Equal(got, []string{"GET /networks", "GET /blocks"}) {
		t.Errorf("existing block preview requests %v", got)
	}
}

func TestPoolRangeRequiresReadableEffectiveRouters(t *testing.T) {
	for _, value := range []string{"null", `["2001:db8::1"]`, `[null]`} {
		t.Run(value, func(t *testing.T) {
			badRouter := strings.Replace(previewRouters, `["192.0.2.253"]`, value, 1)
			path, calls := mockDHCPTargets(t, map[string]string{
				"GET /networks/61/deploymentOptions": resourcePage(badRouter),
			}, "")
			args := []string{"dhcp-pool", "update", dhcpCIDR, "--start", "192.0.2.10", "--end", "192.0.2.30", "--apply"}
			for _, flags := range [][]string{{"--deploy"}, nil} {
				code, out, errs := invokeHuman(t, path, slices.Concat(args, flags)...)
				if code != 1 || out != "" || !strings.Contains(errs, "网关") || len(writeCalls(calls())) != 0 {
					t.Fatalf("flags %v, exit %d, requests %v, result %s, stderr %s", flags, code, calls(), out, errs)
				}
			}
			code, out, errs := invokeHuman(t, path, "dhcp-pool", "update", dhcpCIDR, "--dns", "192.0.2.53", "--detail")
			if code != 0 || errs != "" || !strings.Contains(out, "BAM 选项值无法识别") || !strings.Contains(out, "192.0.2.53") {
				t.Fatalf("DNS-only preview exit %d, result %s, stderr %s", code, out, errs)
			}
		})
	}
}

func TestPoolPreviewIdempotentAddFocusesOnMatchingRange(t *testing.T) {
	path, calls := mockDHCPTargets(t, map[string]string{
		"GET /networks/61/ranges": resourcePage(dhcpPool, secondPool),
	}, "")
	code, out, stderr := invokeHuman(t, path, "dhcp-pool", "add", dhcpCIDR,
		"--start", "192.0.2.80", "--end", "192.0.2.90", "--deploy", "--detail")
	if code != 0 || stderr != "" || !strings.Contains(out, "已一致") ||
		!strings.Contains(out, "地址池 ID 66 范围") || strings.Contains(out, "地址池 ID 62") {
		t.Fatalf("existing range detail exit %d, stdout %q, stderr %q", code, out, stderr)
	}
	if got := calls(); len(got) != 3 || len(writeCalls(got)) != 0 {
		t.Errorf("existing range preview requests %v", got)
	}
}

func TestPoolPreviewDistinguishesMissingNetworkOptionAndNoChange(t *testing.T) {
	path, calls := mockDHCPTargets(t, map[string]string{
		"GET /networks/61/deploymentOptions": resourcePage(scopedDNS, previewRouters),
	}, "")
	code, summary, stderr := invokeHuman(t, path, "dhcp-pool", "update", dhcpCIDR,
		"--dns", "192.0.2.53")
	if code != 0 || stderr != "" || !strings.Contains(summary, "网段未单独配置 → 192.0.2.53") ||
		strings.Contains(summary, "203.0.113.53") || strings.Contains(summary, "192.0.2.254") {
		t.Fatalf("network DNS override preview exit %d, stdout %q, stderr %q", code, summary, stderr)
	}
	args := []string{"dhcp-pool", "update", dhcpCIDR, "--start", "192.0.2.10", "--end", "192.0.2.20", "--deploy"}
	code, summary, stderr = invokeHuman(t, path, args...)
	if code != 0 || stderr != "" || !hasPoolPreviewHeader(summary) ||
		!strings.Contains(summary, "已一致") || strings.Contains(summary, "192.0.2.253") {
		t.Fatalf("no-change summary exit %d, stdout %q, stderr %q", code, summary, stderr)
	}
	code, detail, stderr := invokeHuman(t, path, append(args, "--detail")...)
	if code != 0 || stderr != "" || !strings.Contains(detail, "已一致") {
		t.Fatalf("no-change detail exit %d, stdout %q, stderr %q", code, detail, stderr)
	}
	for _, s := range []string{"ID 61", "ID 62", "192.0.2.254", "192.0.2.253", "网段未单独配置", "192.0.2.10-192.0.2.20"} {
		if !strings.Contains(detail, s) {
			t.Errorf("no-change detail missing %q: %s", s, detail)
		}
	}
	if got := calls(); len(got) != 9 || len(writeCalls(got)) > 0 || strings.Contains(strings.Join(got, " "), "deploymentRoles") {
		t.Errorf("unexpected requests for local-only or no-change preview %v", got)
	}
}
