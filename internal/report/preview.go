// Package report formats operator-facing summaries without command or transport dependencies.
package report

import (
	"fmt"
	"strings"
)

// Preview describes the next action without executing or authorizing it.
func Preview(digest string, deploy bool) string {
	flags := "--apply"
	if deploy {
		flags += " --deploy"
	}
	var b strings.Builder
	if deploy {
		b.WriteString("完整部署可能同时发布其他待部署变更。\n")
	}
	if digest != "" {
		fmt.Fprintf(&b, "包含删除或替换操作。预览摘要  %s\n", digest)
		flags += " --confirm " + digest
	}
	fmt.Fprintf(&b, "尚未写入。确认后使用 %s。\n", flags)
	return b.String()
}
