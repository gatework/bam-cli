package cli

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"strings"

	"github.com/gatework/bam-cli/internal/workflow"

	"github.com/gatework/bam"
	"github.com/gatework/bam/deployment"
)

type reportedResultError struct{ error }

func (e reportedResultError) Unwrap() error { return e.error }

func deploymentOutcome(outputErr, deployErr error, json bool) error {
	if deployErr == nil {
		return outputErr
	}
	if outputErr != nil {
		return errors.Join(outputErr, deployErr)
	}
	if json {
		return fmt.Errorf("部署未全部完成，请核对 JSON 结果：%w", reportedResultError{deployErr})
	}
	return reportedResultError{deployErr}
}

func displayError(err error) string {
	switch cause := err.(type) { //nolint:errorlint // Unwrap below to preserve each operation's context.
	case reportedResultError:
		return ""
	case dhcpTargetError:
		return cause.Error()
	case *workflow.StepError:
		return fmt.Sprintf("%s失败：%s", actionLabel(cause.Action), displayError(cause.Err))
	case *bam.APIError:
		return apiErrorText(cause)
	case *bam.AcceptedError:
		return "BAM 已受理请求，操作尚未完成（HTTP 202）"
	case *bam.ProtocolError:
		return fmt.Sprintf("BAM 响应不符合接口约定（%s %s）", cause.Method, cause.Path)
	case *deployment.FailureError:
		return fmt.Sprintf("部署任务 %d %s", cause.Task.ID, deploymentState(string(cause.Task.State)))
	case *deployment.StateError:
		return fmt.Sprintf("部署任务 %d 返回了未知状态", cause.Task.ID)
	case *fs.PathError:
		return displayError(cause.Err)
	case interface{ Unwrap() []error }:
		parts := make([]string, 0, len(cause.Unwrap()))
		for _, item := range cause.Unwrap() {
			if message := displayError(item); message != "" {
				parts = append(parts, message)
			}
		}
		return strings.Join(parts, "\n")
	case usageError:
		if localized := flagErrorText(cause.Error()); localized != cause.Error() {
			return localized
		}
		return displayError(cause.error)
	}
	if text, known := commonErrorText(err); known {
		return text
	}
	if cause := errors.Unwrap(err); cause != nil {
		if prefix, found := strings.CutSuffix(err.Error(), cause.Error()); found {
			return prefix + displayError(cause)
		}
	}
	return err.Error()
}

func commonErrorText(err error) (string, bool) {
	switch {
	case errors.Is(err, context.Canceled):
		return "操作已取消", true
	case errors.Is(err, context.DeadlineExceeded):
		return "操作超时", true
	case errors.Is(err, bam.ErrNotFound):
		return "未找到匹配的 BAM 资源", true
	case errors.Is(err, bam.ErrAmbiguous):
		return "匹配到多项资源，请缩小查询范围", true
	case errors.Is(err, fs.ErrNotExist):
		return "文件不存在", true
	case errors.Is(err, fs.ErrPermission):
		return "权限不足", true
	}
	// Older BAM clients include the request URL in the transport error.
	// Keep useful TLS diagnostics without repeating filters in the query.
	if _, ok := errors.AsType[*tls.CertificateVerificationError](err); ok {
		return "BAM HTTPS 证书校验失败，请核对 CA 和访问地址", true
	}
	if _, ok := errors.AsType[*url.Error](err); ok {
		return "BAM 网络请求失败", true
	}
	return "", false
}

func apiErrorText(err *bam.APIError) string {
	description := map[int]string{
		400: "请求参数无效", 401: "认证失败，请核对 BAM 用户名和凭据", 403: "当前账号无权执行此操作",
		404: "接口或资源不存在", 409: "请求与当前资源状态冲突", 429: "请求过多，请稍后查询状态",
	}[err.StatusCode]
	if description == "" {
		description = "BAM 请求失败"
	}
	return fmt.Sprintf("%s（HTTP %d，%s %s）", description, err.StatusCode, err.Method, err.Path)
}

func flagErrorText(text string) string {
	switch {
	case strings.HasPrefix(text, "required flag(s) "):
		return "缺少必填选项 " + strings.TrimSuffix(strings.TrimPrefix(text, "required flag(s) "), " not set")
	case strings.HasPrefix(text, "unknown flag: "):
		return "未知选项 " + strings.TrimPrefix(text, "unknown flag: ")
	case strings.HasPrefix(text, "unknown shorthand flag: "):
		return "未知短选项 " + strings.TrimPrefix(text, "unknown shorthand flag: ")
	case strings.HasPrefix(text, "flag needs an argument: "):
		return "选项需要提供值 " + strings.TrimPrefix(text, "flag needs an argument: ")
	case strings.HasPrefix(text, "at least one of the flags in the group "):
		return "至少需要指定一个选项 " + strings.TrimSuffix(strings.TrimPrefix(text, "at least one of the flags in the group "), " is required")
	case strings.HasPrefix(text, "if any flags in the group "):
		return flagGroupError(text)
	case strings.HasPrefix(text, "invalid argument "):
		return "选项值无效 " + strings.TrimPrefix(text, "invalid argument ")
	default:
		return text
	}
}

func flagGroupError(text string) string {
	group := strings.TrimPrefix(text, "if any flags in the group ")
	if selected, missing, found := strings.Cut(group, " are set they must all be set; missing "); found {
		return fmt.Sprintf("这些选项必须同时指定 %s，缺少 %s", selected, missing)
	}
	if selected, _, found := strings.Cut(group, " are set none of the others can be; "); found {
		return "这些选项只能选择一项 " + selected
	}
	return text
}

var actionLabels = map[string]string{
	"create_dhcp_role": "新建网段 DHCP 主角色",
	"create_range":     "新建 DHCP 地址池", "create_dhcp_option": "新增 DHCP 选项", "update_dhcp_option": "修改 DHCP 选项", "create_external_host": "新建外部 Host", "update_range": "修改 DHCP 地址池", "delete_range": "删除 DHCP 地址池",
	"create_policy_item": "添加黑名单条目", "update_policy_item": "修改黑名单条目", "delete_policy_item": "删除黑名单条目",
	"create_zone": "新建 DNS 区域", "update_zone": "修改 DNS 区域", "delete_zone": "删除 DNS 区域",
	"create_block": "新建地址块", "create_network": "新建网段", "update_network": "修改网段", "delete_network": "删除网段",
	"create_apex_record": "新建区域顶点记录", "update_apex_record": "修改区域顶点记录",
	"create_record": "新建 DNS 记录", "update_record": "修改 DNS 记录", "delete_record": "删除 DNS 记录",
	"create_reservation": "新建 DHCP 固定地址", "fix_reservation": "转换为 DHCP 固定地址",
	"update_reservation": "修改 DHCP 固定地址", "delete_reservation": "删除 DHCP 固定地址",
	"create_zone_role": "新建区域角色", "update_zone_primary": "修改区域主角色", "delete_zone_role": "删除区域角色",
}

func actionLabel(action string) string {
	if label := actionLabels[action]; label != "" {
		return label
	}
	return action
}

func deploymentState(state string) string {
	label := map[string]string{
		"PENDING": "等待处理", "QUEUED": "已排队", "RUNNING": "执行中",
		"COMPLETED": "已完成", "COMPLETED_WITH_WARNINGS": "已完成，存在告警",
		"FAILED": "失败", "CANCELLED": "已取消", "CANCELLING": "正在取消",
		"planned": "拟部署", "not_started": "未提交", "rejected": "已拒绝", "pending": "待处理", "unconfirmed": "结果未确认",
	}[state]
	if label == "" {
		return "状态未知"
	}
	return label
}
