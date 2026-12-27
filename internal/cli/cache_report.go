package cli

import (
	"fmt"
	"io"
	"net"
	"strings"

	"github.com/gatework/bam-cli/internal/cache"
	"github.com/gatework/netops/v2/term"
)

var cacheStates = map[string]string{
	"flushed": "已刷新", "planned": "可刷新", "skipped": "已跳过",
	"failed": "失败", "unconfirmed": "结果未确认", "not_started": "未执行",
}

var cacheReasons = map[string]string{ //nolint:gosec // G101 flags translated authentication errors; the map contains no credentials.
	"ssh: unknown_host_key":            "指纹未登记，SSH 尚未校验账户密码",
	"ssh: changed_host_key":            "指纹与登记记录不符，SSH 尚未校验账户密码",
	"ssh: host_key":                    "SSH 主机密钥校验失败，请核对服务器指纹和 known_hosts",
	"ssh: handshake_failed":            "TCP 已连接，SSH 握手未完成，请核对代理转发",
	"ssh: unreachable":                 "SSH 网络不可达，请检查路由和目标 SSH 端口",
	"ssh: timeout":                     "SSH 连接超时",
	"ssh: auth_failed":                 "SSH 认证失败，请核对用户名和凭据",
	"ssh: no_credentials":              "SSH 凭据不可用，请检查密码或密钥配置",
	"ssh: session_closed":              "SSH 会话已关闭",
	"ssh: protocol":                    "SSH 协商或会话建立失败",
	"ssh: cancelled":                   "操作已取消",
	"ssh: locked":                      "SSH 账号已锁定",
	"context deadline exceeded":        "达到单台服务器的超时，未能确认操作结果",
	"context canceled":                 "操作已取消",
	"unknown or conflicting xHA state": "无法确认 HA 状态，或设备返回的状态互相冲突",
	"HA check failed or did not return an exit status": "HA 检查失败，或未收到其退出状态",
	"missing rndc exit status":                         "未收到 rndc 的退出状态，无法确认刷新结果",
	"SSH connection or authentication failed":          "SSH 连接或认证失败",
	"could not resolve the bam executable":             "无法定位 bam 可执行文件",
	"could not encode worker input":                    "无法生成 SSH 执行参数",
	"could not start SSH worker":                       "无法启动 SSH 执行进程",
	"SSH worker exited before returning a result":      "SSH 执行进程退出时未返回结果",
	"invalid SSH worker result":                        "SSH 执行进程返回的结果无效",
	"invalid host or DNS name":                         "服务器地址或域名无效",
	"invalid SSH settings":                             "SSH 配置无效",
	"could not open Expect session":                    "无法建立 SSH 命令会话",
}

type cacheCounts struct{ flushed, planned, skipped, failed, unconfirmed, notStarted int }

func countCacheResults(results []cache.Result) cacheCounts {
	var counts cacheCounts
	for _, row := range results {
		switch row.State {
		case "flushed":
			counts.flushed++
		case "planned":
			counts.planned++
		case "skipped":
			counts.skipped++
		case "unconfirmed":
			counts.unconfirmed++
		case "not_started":
			counts.notStarted++
		default:
			counts.failed++
		}
	}
	return counts
}

func (c cacheCounts) complete() bool {
	return c.flushed+c.planned > 0 && c.failed+c.unconfirmed+c.notStarted == 0
}

func (c cacheCounts) taskState() string {
	switch {
	case c.complete():
		if c.planned > 0 {
			return "planned"
		}
		return "complete"
	case c.flushed+c.planned > 0:
		return "partial"
	case c.unconfirmed > 0:
		return "unconfirmed"
	case c.notStarted > 0 && c.failed == 0:
		return "not_started"
	default:
		return "failed"
	}
}

func writeCacheReport(w io.Writer, request cache.Request, results []cache.Result, counts cacheCounts) error {
	var report strings.Builder
	action := "DNS 缓存刷新"
	success := "已刷新"
	if !request.Apply {
		action, success = "DNS 缓存刷新预检", "可刷新"
	}
	fmt.Fprintf(&report, "%s  %s\n", action, request.Name)
	if err := writeCacheRows(&report, results); err != nil {
		return err
	}
	fmt.Fprintf(&report, "\n共 %d 台 · %s %d · 跳过 %d · 失败 %d · 结果未确认 %d", len(results), success,
		counts.flushed+counts.planned, counts.skipped, counts.failed, counts.unconfirmed)
	if counts.notStarted > 0 {
		fmt.Fprintf(&report, " · 未执行 %d", counts.notStarted)
	}
	report.WriteByte('\n')
	_, err := io.WriteString(w, report.String())
	if err != nil {
		return fmt.Errorf("写入缓存操作结果失败：%w", err)
	}
	return nil
}

func writeCacheRows(w io.Writer, results []cache.Result) error {
	table := term.NewTable("设备", "连接地址", "状态", "原因 / HA 状态")
	for _, row := range results {
		status := cacheStates[row.State]
		if status == "" {
			status = "状态未知"
		}
		table.Add(consoleText(row.HostName), cacheConnectionAddress(row.Host), status, consoleText(cacheDetail(row)))
	}
	_, err := table.Render(w, 0)
	return err
}

func cacheDetail(result cache.Result) string {
	if detail, ok := cacheReasons[result.Reason]; ok {
		return detail
	}
	if status, ok := strings.CutPrefix(result.Reason, "rndc exited with status "); ok {
		return "rndc 执行失败，退出码 " + status
	}
	if result.Reason != "" {
		return result.Reason
	}
	switch result.HA {
	case "active":
		return "HA 主节点"
	case "no_resources":
		return "无 HA 资源"
	case "standby", "passive", "inactive":
		return "非活动节点"
	default:
		return ""
	}
}

func cacheHostName(names map[string]string, address string) string {
	if name := strings.TrimSpace(names[address]); name != "" {
		return name
	}
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		host = address
	}
	return strings.TrimSpace(names[host])
}

func cacheConnectionAddress(address string) string {
	host, port, err := net.SplitHostPort(address)
	if err == nil && port == "22" {
		return host
	}
	return address
}

func cacheHostLabel(address, name string) string {
	address = cacheConnectionAddress(address)
	if name == "" || strings.EqualFold(name, address) {
		return address
	}
	return fmt.Sprintf("%s（%s）", consoleText(name), address)
}
