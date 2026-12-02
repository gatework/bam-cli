package cli

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"
)

const chineseUsage = `用法
  {{.UseLine}}{{if .HasAvailableFlags}} [选项]{{end}}{{if not .HasParent}}
  {{.CommandPath}} <IP地址> [选项]{{end}}{{if .HasAvailableSubCommands}}
  {{.CommandPath}} <子命令> [选项]{{end}}{{if .HasAvailableSubCommands}}{{if not .Groups}}

可用命令{{range .Commands}}{{if (or .IsAvailableCommand (eq .Name "help"))}}
  {{rpad .Name .NamePadding}} {{.Short}}{{end}}{{end}}{{end}}{{range $group := .Groups}}

{{$group.Title}}{{range $.Commands}}{{if and .IsAvailableCommand (eq .GroupID $group.ID)}}
  {{rpad .Name .NamePadding}} {{.Short}}{{end}}{{end}}{{end}}{{end}}{{if .HasAvailableLocalFlags}}

选项
{{.LocalFlags.FlagUsages | trimTrailingWhitespaces}}{{end}}{{if .HasAvailableInheritedFlags}}

全局选项
{{.InheritedFlags.FlagUsages | trimTrailingWhitespaces}}{{end}}{{if .HasAvailableSubCommands}}

运行 {{.CommandPath}} <子命令> --help 查看详细用法。{{end}}{{if not .HasParent}}
运行 bam --example 查看常用命令示例。{{else if .HasExample}}

示例
{{.Example}}{{end}}
`

type helpExample struct {
	command     string
	description string
}

func helpExamples(examples ...helpExample) string {
	width := 0
	for _, row := range examples {
		width = max(width, len(row.command))
	}
	var output strings.Builder
	for _, row := range examples {
		fmt.Fprintf(&output, "  %-*s  %s\n", width, row.command, row.description)
	}
	return strings.TrimSuffix(output.String(), "\n")
}

var placeholders = strings.NewReplacer(
	"<fqdn>", "<域名>", "<ip>", "<IP地址>", "<record-id>", "<记录ID>", "<range-id>", "<地址池ID>",
	"<task-id>", "<任务ID>", "<cidr>", "<网段CIDR>", "<cidr-or-ip>", "<网段CIDR或IP>",
)

func configureChineseHelp(root *cobra.Command) {
	root.SetUsageTemplate(chineseUsage)
	root.SetVersionTemplate("{{.Name}} 版本 {{.Version}}\n")
	root.InitDefaultVersionFlag()
	if flag := root.Flags().Lookup("version"); flag != nil {
		flag.Usage = "显示版本"
	}
	root.InitDefaultHelpCmd()
	root.InitDefaultCompletionCmd()
	for _, cmd := range root.Commands() {
		if cmd.Name() == "help" || cmd.Name() == "completion" {
			cmd.GroupID = "tools"
		}
	}
	localizeHelp(root)
}

func localizeHelp(cmd *cobra.Command) {
	cmd.Use = placeholders.Replace(cmd.Use)
	cmd.DisableFlagsInUseLine = true
	cmd.InitDefaultHelpFlag()
	if flag := cmd.Flags().Lookup("help"); flag != nil {
		flag.Usage = "显示帮助"
	}

	switch cmd.Name() {
	case "help":
		cmd.Short = "查看指定命令的帮助"
		cmd.Long = "通过命令路径查看用法和选项。"
		cmd.Use = "help [命令]"
		cmd.RunE = func(cmd *cobra.Command, args []string) error {
			target, remaining, err := cmd.Root().Find(args)
			if err != nil || len(remaining) > 0 {
				return invalid(fmt.Sprintf("未知帮助主题 %q", strings.Join(args, " ")))
			}
			return target.Help()
		}
	case "completion":
		cmd.Args = argsCount(0)
		cmd.RunE = func(cmd *cobra.Command, _ []string) error { return cmd.Help() }
		cmd.Short = "生成 Shell 补全脚本"
		cmd.Long = "选择 Shell 并生成命令补全脚本。可用 Shell 包括 bash、zsh、fish 和 powershell。"
	case "bash", "zsh", "fish", "powershell":
		if cmd.Parent() != nil && cmd.Parent().Name() == "completion" {
			cmd.Args = argsCount(0)
			cmd.Short = fmt.Sprintf("生成 %s 补全脚本", cmd.Name())
			cmd.Long = fmt.Sprintf("将 bam completion %s 的输出加载到当前 Shell，或写入该 Shell 的补全目录。", cmd.Name())
			if flag := cmd.Flags().Lookup("no-descriptions"); flag != nil {
				flag.Usage = "省略补全条目的说明"
			}
		}
	}
	for _, child := range cmd.Commands() {
		localizeHelp(child)
	}
}

func argsCount(count int) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if len(args) == count {
			return nil
		}
		if count == 0 && cmd.HasSubCommands() {
			return invalid(fmt.Sprintf("未知子命令 %q，请运行 %s --help 查看可用命令", args[0], cmd.CommandPath()))
		}
		return invalid(fmt.Sprintf("需要 %d 个位置参数，收到 %d 个。请运行 %s --help 查看用法", count, len(args), cmd.CommandPath()))
	}
}
