package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"go.yaml.in/yaml/v3"

	"github.com/gatework/bam-cli/internal/cache"
	"github.com/gatework/bam-cli/internal/config"
	"github.com/gatework/bam/deployment"
	"github.com/gatework/netops/secret"
)

type domainTask struct {
	Action      string   `yaml:"action"`
	Name        string   `yaml:"name"`
	Profile     string   `yaml:"profile"`
	Kind        string   `yaml:"type"`
	Data        string   `yaml:"data"`
	View        int64    `yaml:"view"`
	Group       string   `yaml:"view_group"`
	Force       bool     `yaml:"force"`
	Servers     []string `yaml:"servers"`
	Addresses   []string `yaml:"addresses"`
	CNAME       string   `yaml:"cname"`
	Replace     bool     `yaml:"replace"`
	External    bool     `yaml:"external"`
	Override    bool     `yaml:"override"`
	TTL         *int64   `yaml:"ttl"`
	FollowCNAME *bool    `yaml:"follow_cname"`
	CNAMEGroup  bool     `yaml:"-"`
	CNAMEFrom   string   `yaml:"-"`
	invalid     error
	views       []int64
}

func (t *domainTask) scope() dnsScope {
	return dnsScope{view: t.View, group: t.Group}
}

func (t *domainTask) selectViews(settings config.DNS) {
	if t.invalid != nil || t.Action != "record" && t.Action != "forward" {
		return
	}
	views, err := t.scope().resolve(settings, productionViews)
	t.views, t.invalid = views.ids, err
}

type domainTaskResult struct {
	Task           int    `json:"task"`
	Action         string `json:"action"`
	Name           string `json:"name"`
	CNAMEFrom      string `json:"cname_from,omitempty"`
	State          string `json:"state"`
	Error          string `json:"error,omitempty"`
	Result         any    `json:"result,omitempty"`
	previewTargets []deploymentTarget
}

func domainInputs(args []string, file string) ([]string, error) {
	if file == "" {
		if len(args) == 0 {
			return nil, invalid("请指定至少一个完整域名，或使用 --file 读取域名清单")
		}
		return args, nil
	}
	if len(args) > 0 {
		return nil, invalid("请选择直接指定域名或使用 --file")
	}
	input, err := os.Open(file)
	if err != nil {
		return nil, fmt.Errorf("无法打开域名清单：%w", err)
	}
	defer input.Close()
	var names []string
	scan := bufio.NewScanner(input)
	for scan.Scan() {
		name, _, _ := strings.Cut(scan.Text(), "#")
		if name = strings.TrimSpace(name); name != "" {
			names = append(names, name)
		}
	}
	if err := scan.Err(); err != nil {
		return nil, fmt.Errorf("无法读取域名清单：%w", err)
	}
	if len(names) == 0 {
		return nil, invalid("域名清单为空")
	}
	return names, nil
}

func domainTasks(action string, names []string) []domainTask {
	tasks := make([]domainTask, 0, len(names))
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		if canonical, err := domain(name, false); err == nil {
			if seen[canonical] {
				continue
			}
			seen[canonical] = true
		}
		tasks = append(tasks, domainTask{Action: action, Name: name})
	}
	return tasks
}

func (o *options) runDomainBatch(cmd *cobra.Command, tasks []domainTask, connection *commandSession, run func(domainTask, *options) error) error {
	ctx := cmd.Context()
	results := make([]domainTaskResult, 0, len(tasks))
	var interrupted error
	var phase dnsBatchPhase
	var password secret.Secret
	for i, task := range tasks {
		row := domainTaskResult{Task: i + 1, Action: task.Action, Name: task.Name, CNAMEFrom: task.CNAMEFrom, State: "not_started"}
		if ctx.Err() != nil || interrupted != nil {
			results = append(results, row)
			continue
		}
		err := task.invalid
		if err == nil {
			task.Name, err = domain(task.Name, task.Action == "record")
		}
		if err != nil {
			row.State = "invalid"
			row.Error = displayError(err)
			results = append(results, row)
			continue
		}
		if task.Action == "flush" {
			phase.finish(cmd, o, connection, results, true)
			phase.start = i + 1
			if ctx.Err() != nil {
				results = append(results, row)
				continue
			}
			if phase.blocked {
				row.Error = "前序 DNS 变更尚未确认上线，缓存刷新未执行"
				results = append(results, row)
				continue
			}
		}
		row.Name = task.Name
		taskOpts := *o
		taskOpts.deferDeployment = connection != nil
		taskOpts.batchPassword = &password
		taskOpts.capture = func(value any) { row.Result = value }
		if o.forwardOutput == nil {
			o.progress(cmd, "任务 %d/%d · %s · %s", i+1, len(tasks), taskAction(task.Action), task.Name)
		}
		err = run(task, &taskOpts)
		row.State = taskState(row.Result, err)
		if err != nil {
			row.Error = displayError(err)
			phase.blocked = phase.blocked || task.CNAMEGroup
			if errors.Is(err, context.Canceled) {
				interrupted = err
				if row.Result == nil {
					row.State = "not_started"
				}
			}
		}
		results = append(results, row)
	}
	phase.finish(cmd, o, connection, results, false)
	return o.emitBatchResults(cmd, results, errors.Join(interrupted, ctx.Err()))
}

func (o *options) emitBatchResults(cmd *cobra.Command, results []domainTaskResult, err error) error {
	done, failed, pending := countBatchResults(results)
	if err == nil && (failed > 0 || pending > 0) {
		err = errors.New("有任务未完成，请查看逐项结果")
	}
	if o.forwardOutput != nil {
		o.forwardOutput.clear()
		if !o.json {
			return o.forwardOutput.report(cmd, results, o.detail, err)
		}
	}
	if o.json {
		return errors.Join(emit(cmd, o, results), err)
	}
	return errors.Join(o.writeBatchReport(cmd.OutOrStdout(), results, done, failed, pending), err)
}

func countBatchResults(results []domainTaskResult) (int, int, int) {
	done, failed, pending := 0, 0, 0
	for _, row := range results {
		switch {
		case row.State == "not_started":
			pending++
		case row.Error != "" || row.State == "partial":
			failed++
		default:
			done++
		}
	}
	return done, failed, pending
}

type dnsBatchPhase struct {
	start   int
	blocked bool
}

func (p *dnsBatchPhase) prepareDeployment(results []domainTaskResult) (changed []int, ordered []deploymentTarget, hasPreview bool) {
	targets := map[int64]deploymentTarget{}
	for i := p.start; i < len(results); i++ {
		result, ok := results[i].Result.(changeResult)
		if !ok {
			continue
		}
		switch result.State {
		case "partial", "unconfirmed", "pending":
			p.blocked = true
		case "complete", "planned":
			if len(result.Targets) == 0 {
				continue
			}
			changed = append(changed, i)
			hasPreview = hasPreview || result.preview != nil
			for _, target := range result.Targets {
				targets[target.ServerID] = target
			}
		}
	}
	ordered = make([]deploymentTarget, 0, len(targets))
	for _, id := range slices.Sorted(maps.Keys(targets)) {
		ordered = append(ordered, targets[id])
	}
	return changed, ordered, hasPreview
}

func (p *dnsBatchPhase) finish(cmd *cobra.Command, o *options, connection *commandSession, results []domainTaskResult, beforeFlush bool) {
	if connection == nil || o.noDeploy {
		return
	}
	changed, ordered, hasPreview := p.prepareDeployment(results)
	if len(changed) == 0 {
		return
	}
	blocked := p.blocked || cmd.Context().Err() != nil
	if hasPreview && !blocked {
		// Defer the shared targets until all tasks preceding the next flush have been shown.
		for _, i := range changed {
			results[i].previewTargets = []deploymentTarget{}
		}
		results[len(results)-1].previewTargets = ordered
	}
	wait := o.wait || beforeFlush
	var deployments []deploymentResult
	var err error
	if !blocked && !o.dryRun {
		o.deployProgress(cmd, len(changed), len(ordered))
		err = connection.run(cmd.Context(), func(api *session) error {
			var deployErr error
			deployments, deployErr = api.deploy(cmd.Context(), deployment.DNS, ordered, wait, o.writeOptions())
			return deployErr
		})
		p.blocked = err != nil
	}
	for _, i := range changed {
		row := &results[i]
		result, ok := row.Result.(changeResult)
		if !ok {
			continue
		}
		result.DeploymentGroup = p.start + 1
		result.DeploymentBlocked = blocked
		result.Deployments = deployments
		switch {
		case blocked:
			result.State = "partial"
			row.Error = "BAM 已写入，合并部署暂停，请核对前序变更"
		case err != nil:
			result.State = "partial"
			if len(deployments) == 0 {
				row.Error = "BAM 已写入，部署尚未提交：" + displayError(err)
			}
		case !o.dryRun && !wait:
			result.State = "submitted"
		}
		row.State = result.State
		row.Result = result
	}
}

func taskState(result any, err error) string {
	if change, ok := result.(changeResult); ok {
		if change.State == "complete" && err != nil {
			return "unconfirmed"
		}
		return change.State
	}
	if entries, ok := result.([]cache.Result); ok {
		if err == nil {
			for _, entry := range entries {
				if entry.State == "planned" {
					return "planned"
				}
			}
			return "complete"
		}
		unconfirmed := false
		for _, entry := range entries {
			if entry.State == "flushed" {
				return "partial"
			}
			unconfirmed = unconfirmed || entry.State == "unconfirmed"
		}
		if unconfirmed {
			return "unconfirmed"
		}
	}
	if err != nil {
		if _, ok := errors.AsType[usageError](err); ok {
			return "invalid"
		}
		return "failed"
	}
	return "complete"
}

func batchCommand(o *options) *cobra.Command {
	cmd := command("batch <任务文件>", "按清单批量配置转发、记录或刷新缓存", 1, func(cmd *cobra.Command, args []string) (err error) {
		tasks, err := readDomainTasks(args[0])
		if err != nil {
			return err
		}
		settings, _, err := load(cmd, o)
		if err != nil {
			return err
		}
		connection := commandSession{settings: settings}
		defer func() { err = errors.Join(err, connection.close(cmd.Context())) }()
		for i := range tasks {
			tasks[i].selectViews(settings.DNS)
		}
		tasks = expandManifestForwards(cmd, o, &connection, tasks)
		return o.runDomainBatch(cmd, tasks, &connection, func(task domainTask, taskOpts *options) error {
			return runDomainTask(cmd, &connection, task, taskOpts)
		})
	})
	cmd.Long = "按顺序执行 YAML 清单。一项失败后继续下一项。DNS 配置写入完成后合并提交部署。"
	cmd.Example = helpExamples(
		helpExample{"bam batch changes.yml --dry-run", "预检任务清单"},
		helpExample{"bam batch changes.yml", "执行任务清单"},
	)
	o.writeFlags(cmd)
	o.previewFlag(cmd)
	return cmd
}

func readDomainTasks(path string) ([]domainTask, error) {
	input, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("无法打开任务清单：%w", err)
	}
	defer input.Close()
	var list struct {
		Tasks []yaml.Node `yaml:"tasks"`
	}
	decoder := yaml.NewDecoder(input)
	decoder.KnownFields(true)
	if err := decoder.Decode(&list); err != nil {
		return nil, invalid("任务清单必须是包含 tasks 列表的 YAML 文件")
	}
	if !errors.Is(decoder.Decode(new(yaml.Node)), io.EOF) {
		return nil, invalid("任务清单只能包含一份 YAML 文档")
	}
	if len(list.Tasks) == 0 {
		return nil, invalid("任务清单的 tasks 列表为空")
	}
	tasks := make([]domainTask, 0, len(list.Tasks))
	for _, node := range list.Tasks {
		var task domainTask
		if err := node.Decode(&task); err != nil || node.Kind != yaml.MappingNode {
			task.invalid = invalid("任务字段有误，请检查字段名称和类型")
		} else if err := task.validateFields(node); err != nil {
			task.invalid = err
		}
		tasks = append(tasks, task)
	}
	return tasks, nil
}

func (t *domainTask) validateFields(node yaml.Node) error {
	var view, group *yaml.Node
	for i := 0; i < len(node.Content); i += 2 {
		key := node.Content[i].Value
		switch key {
		case "action", "name":
			continue
		case "servers":
			if t.Action == "flush" {
				continue
			}
		case "profile", "follow_cname":
			if t.Action == "forward" {
				continue
			}
		case "view", "view_group", "force":
			if t.Action == "forward" || t.Action == "record" {
				switch key {
				case "view":
					view = node.Content[i+1]
				case "view_group":
					group = node.Content[i+1]
				}
				continue
			}
		case "type", "data", "addresses", "cname", "replace", "external", "override", "ttl":
			if t.Action == "record" {
				continue
			}
		}
		return invalid(fmt.Sprintf("此任务不支持字段 %q", key))
	}
	if view != nil && view.ShortTag() != "!!int" {
		return invalid("清单中的 view 必须是正整数")
	}
	if group != nil && group.ShortTag() != "!!str" {
		return invalid("清单中的 view_group 必须是视图组名称")
	}
	return t.scope().validate(view != nil, group != nil)
}

func runDomainTask(cmd *cobra.Command, connection *commandSession, task domainTask, opts *options) error {
	switch task.Action {
	case "flush":
		run, err := opts.cacheOperation(cmd, connection.settings.SSH, task.Servers, opts.dryRun)
		if err != nil {
			return err
		}
		return run(task.Name, opts)
	case "forward", "record":
		if task.Action == "record" && (task.Addresses != nil || task.CNAME != "" || task.External || task.Replace || task.Override || task.TTL != nil) {
			if task.Kind != "" || task.Data != "" || task.Force {
				return invalid("addresses 或 cname 不能与 type、data 或 force 同时使用")
			}
			input := recordSet{cname: task.CNAME, replace: task.Replace, external: task.External, override: task.Override, ttl: task.TTL}
			return connection.run(cmd.Context(), func(api *session) error {
				return input.run(cmd, opts, api, task.views, task.Name, task.Addresses)
			})
		}
		p := preset{
			views:   task.views,
			forward: task.Action == "forward", replace: task.Force,
			profile: task.Profile, kind: task.Kind, data: task.Data,
		}
		if p.forward && p.profile == "" {
			p.profile = defaultForwardProfile
		}
		if p.kind == "" {
			p.kind = "A"
		}
		return connection.run(cmd.Context(), func(api *session) error {
			return p.set(cmd, opts, api, task.Name)
		})
	default:
		return invalid("action 必须是 forward、record 或 flush")
	}
}

func (o *options) deployProgress(cmd *cobra.Command, changes, servers int) {
	if o.forwardOutput != nil {
		o.forwardOutput.stage("提交 DNS 部署")
	} else {
		o.progress(cmd, "正在合并提交 DNS 部署 · %d 项 · %d 台", changes, servers)
	}
}
