package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"text/template"

	"github.com/spf13/cobra"

	ncli "github.com/gatework/netops/v2/cli"
)

const chineseUsage = `{{if .HasParent}}用法
  {{.UseLine}}{{if .HasAvailableFlags}} [选项]{{end}}{{if .HasAvailableSubCommands}}
  {{.CommandPath}} <子命令> [选项]

可用命令{{range .Commands}}{{if .IsAvailableCommand}}
  {{rpad .Name .NamePadding}} {{.Short}}{{end}}{{end}}{{end}}{{if .HasExample}}

示例
{{.Example}}{{end}}{{else}}用法
  bam <命令> [参数] [选项]{{range $group := .Groups}}

{{$group.Title}}{{range $.Commands}}{{if and .IsAvailableCommand (eq .GroupID $group.ID)}}
  {{rpad .Name .NamePadding}} {{.Short}}{{end}}{{end}}{{if eq $group.ID "daily"}}

示例
{{$.Example}}

变更默认仅预览。加 --apply 保存到 BAM，加 --apply --deploy 保存并部署。
删除或替换需二次确认。脚本请用 --confirm 传入预览摘要。{{end}}{{end}}

运行 bam help <命令> 查看参数和示例。{{end}}{{if .HasAvailableLocalFlags}}

选项
{{.LocalFlags.FlagUsages | options}}{{end}}{{if .HasAvailableInheritedFlags}}

全局选项
{{.InheritedFlags.FlagUsages | options}}{{end}}{{if and .HasParent .HasAvailableSubCommands}}

运行 {{.CommandPath}} <子命令> --help 查看详细用法。{{end}}

命令目录  {{.Root.Name}} commands --json
项目主页  ` + ncli.ProjectURL + `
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

// A local template keeps help formatting isolated from other embedded CLIs.
var usage = template.Must(template.New("bam").Funcs(template.FuncMap{
	"rpad": func(name string, width int) string { return fmt.Sprintf("%-*s", width, name) },
	"options": func(text string) string {
		// Leave value-bearing flags intact. A boolean needs only its name.
		const suffix = "[=true|false]"
		text = strings.ReplaceAll(text, suffix, strings.Repeat(" ", len(suffix)))
		return strings.TrimRight(strings.ReplaceAll(text, "(default true)", "（默认开启）"), " \n")
	},
}).Parse(chineseUsage))

// Cobra handles -h before argument validation and pre-run hooks. Keep the
// localized template for people while sharing the machine help document.
func executeCLI(ctx context.Context, root *cobra.Command) (*cobra.Command, error) {
	configureChineseHelp(root)
	human := root.HelpFunc()
	var helpErr error
	root.SetHelpFunc(func(cmd *cobra.Command, args []string) {
		if handled, err := ncli.WriteMachineHelp(cmd); handled {
			helpErr = err
			return
		}
		human(cmd, args)
	})
	cmd, err := root.ExecuteContextC(ctx)
	return cmd, errors.Join(err, helpErr)
}

func configureChineseHelp(root *cobra.Command) {
	root.SetUsageFunc(func(cmd *cobra.Command) error {
		return usage.Execute(cmd.OutOrStderr(), cmd)
	})
	root.InitDefaultHelpCmd()
	root.InitDefaultCompletionCmd()
	_ = root.RegisterFlagCompletionFunc("format", cobra.FixedCompletions(
		[]cobra.Completion{"text", "json"}, cobra.ShellCompDirectiveNoFileComp,
	))
	_ = root.MarkPersistentFlagFilename("config", "yaml", "yml")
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
	if cmd.ValidArgsFunction == nil {
		cmd.ValidArgsFunction = cobra.NoFileCompletions
	}
	if cmd.Flags().Lookup("file") != nil {
		_ = cmd.MarkFlagFilename("file")
	}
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
			_, remaining, err := cmd.Root().Find(args)
			if err != nil || len(remaining) > 0 {
				return invalid("未知帮助主题。运行 bam help 查看命令列表")
			}
			return ncli.ShowHelp(cmd, args)
		}
	case "completion":
		cmd.Args = argsCount(0)
		cmd.RunE = groupHelp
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
			return invalid(fmt.Sprintf("未知子命令。运行 %s --help 查看可用命令", cmd.CommandPath()))
		}
		return invalid(fmt.Sprintf("需要 %d 个参数，收到 %d 个。用法：%s", count, len(args), cmd.UseLine()))
	}
}
