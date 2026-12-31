package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"

	"github.com/spf13/cobra"
	"go.yaml.in/yaml/v3"

	"github.com/gatework/bam-cli/internal/cache"
	"github.com/gatework/bam-cli/internal/config"

	"github.com/gatework/netops/v2/secret"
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
	views, err := t.scope().resolve(settings, defaultViewGroup)
	t.views, t.invalid = views.ids, err
}

type domainTaskResult struct {
	ConflictsWith  int    `json:"conflicts_with,omitempty"`
	PlanDigest     string `json:"plan_digest,omitempty"`
	Task           int    `json:"task"`
	Action         string `json:"action"`
	Name           string `json:"name"`
	CNAMEFrom      string `json:"cname_from,omitempty"`
	State          string `json:"state"`
	Error          string `json:"error,omitempty"`
	Result         any    `json:"result,omitempty"`
	previewTargets []deploymentTarget
}

func (row domainTaskResult) fingerprint() string {
	plan, _ := row.Result.(changeResult)
	return plan.fingerprint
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

type recordScope struct {
	name string
	view int64
}

type plannedRecordWrites map[recordScope]int

// Each task reads BAM independently during dry-run. Identify the last earlier
// write that could change the before-values shown for this task.
func (writes plannedRecordWrites) previous(row domainTaskResult, result changeResult) int {
	var prior int
	for _, view := range result.Views {
		prior = max(prior, writes[recordScope{row.Name, view}])
	}
	for _, s := range result.Steps {
		writes[recordScope{row.Name, s.ViewID}] = row.Task
	}
	return prior
}

func checkBatchOverlap(rows []domainTaskResult, apply bool) error {
	writes := make(plannedRecordWrites)
	for i := range rows {
		row := &rows[i]
		if row.Action != "record" {
			continue
		}
		plan, ok := row.Result.(changeResult)
		if !ok {
			continue
		}
		row.ConflictsWith = writes.previous(*row, plan)
		if apply && row.ConflictsWith > 0 {
			return fmt.Errorf("第 %d 项与第 %d 项修改相同域名和视图，请合并为一项再执行", row.Task, row.ConflictsWith)
		}
	}
	return nil
}

func (o *options) runDomainBatch(cmd *cobra.Command, tasks []domainTask, connection *commandSession, run func(domainTask, *options) error) error {
	var password secret.Secret
	preview := *o
	preview.apply = false
	rows, err := preview.batchPass(cmd, tasks, connection, run, &password, nil)
	_, failed, pending := countBatchResults(rows)
	if failed != 0 || pending != 0 || err != nil {
		return preview.emitBatchResults(cmd, rows, err)
	}
	if err := checkBatchOverlap(rows, o.apply); err != nil {
		return err
	}
	digest, err := o.reviewBatch(cmd, tasks, rows)
	if err != nil {
		return err
	}
	if !o.apply {
		if err := o.emitBatchResults(cmd, rows, nil); err != nil {
			return err
		}
		if !o.deploy && !o.json && needsDeployment(tasks) {
			_, err := io.WriteString(cmd.OutOrStdout(), "清单包含变更后的缓存刷新。请加 --deploy 重新预览部署目标，或单独提交刷新任务。\n")
			return err
		}
		return o.batchPreviewHint(cmd, rows, digest)
	}
	results, err := o.batchPass(cmd, tasks, connection, run, &password, rows)
	return o.emitBatchResults(cmd, results, err)
}

func (o *options) batchPass(cmd *cobra.Command, tasks []domainTask, connection *commandSession, run func(domainTask, *options) error, password *secret.Secret, reviewed []domainTaskResult) ([]domainTaskResult, error) {
	ctx := cmd.Context()
	results := make([]domainTaskResult, 0, len(tasks))
	var interrupted error
	var phase dnsBatchPhase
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
			row.Error = phase.flushBlockReason(o)
			if ctx.Err() != nil || row.Error != "" {
				results = append(results, row)
				continue
			}
		}
		row.Name = task.Name
		taskOpts := *o
		taskOpts.deferDeployment = connection != nil
		taskOpts.batchPassword = password
		taskOpts.task = &row
		if reviewed != nil {
			taskOpts.expectedPlan = reviewed[i].fingerprint()
		}
		if o.forwardOutput == nil {
			o.progress(cmd, "任务 %d/%d · %s · %s", i+1, len(tasks), taskAction(task.Action), task.Name)
		}
		err = run(task, &taskOpts)
		row.State = taskState(row.Result, err)
		if err != nil {
			row.Error = displayError(err)
			phase.blocked = phase.blocked || task.CNAMEGroup || o.apply
			if errors.Is(err, errPlanChanged) {
				interrupted = err
			} else if errors.Is(err, context.Canceled) {
				interrupted = err
				if row.Result == nil {
					row.State = "not_started"
				}
			}
		}
		results = append(results, row)
	}
	phase.finish(cmd, o, connection, results, false)
	return results, errors.Join(interrupted, ctx.Err())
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
		case row.Error == "" && (row.State == "complete" || row.State == "submitted" || row.State == "planned" || row.State == "unchanged"):
			done++
		default:
			failed++
		}
	}
	return done, failed, pending
}

type dnsBatchPhase struct {
	start   int
	blocked bool
}

func (p *dnsBatchPhase) flushBlockReason(o *options) string {
	if !p.blocked || !o.deploy {
		return ""
	}
	if !o.apply {
		return "前序任务预检未完成，缓存预检未执行"
	}
	return "前序 DNS 变更尚未确认上线，缓存刷新未执行"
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
	if connection == nil || !o.deploy {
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
	if !blocked && o.apply {
		o.deployProgress(cmd, len(changed), len(ordered))
		err = connection.run(cmd.Context(), func(api *session) error {
			var deployErr error
			var journals []*viewJournal
			for _, i := range changed {
				if result, ok := results[i].Result.(changeResult); ok && result.journal != nil {
					journals = append(journals, result.journal)
				}
			}
			deployments, deployErr = api.deployViews(cmd.Context(), ordered, wait, o, journals)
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
		case blocked && !o.apply:
			row.Error = "前序任务预检未完成，合并部署已暂停。"
		case blocked:
			result.State = "partial"
			row.Error = "BAM 已写入，合并部署暂停，请核对前序变更"
		case err != nil:
			result.State = "partial"
			if len(deployments) == 0 {
				row.Error = "BAM 已写入，部署尚未提交：" + displayError(err)
			}
		case o.apply && !wait:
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
		return countCacheResults(entries).taskState()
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
	var file string
	cmd := command("batch", "按 YAML 清单预览或执行混合变更", 0, func(cmd *cobra.Command, _ []string) error {
		data, err := o.readInput(cmd, file)
		if err != nil {
			return err
		}
		tasks, err := readDomainTasks(bytes.NewReader(data))
		if err != nil {
			return err
		}
		return o.runManifest(cmd, tasks)
	})
	cmd.Flags().StringVarP(&file, "file", "f", "", "YAML 清单文件，- 表示标准输入")
	_ = cmd.MarkFlagRequired("file")
	cmd.Example = helpExamples(helpExample{"bam batch -f changes.yml", "预览任务清单"}, helpExample{"bam batch -f - --apply --deploy", "读取标准输入，保存并部署"})
	o.writeFlags(cmd)
	o.previewFlag(cmd)
	return cmd
}

func (o *options) runManifest(cmd *cobra.Command, tasks []domainTask) (err error) {
	settings, _, err := load(cmd, o)
	if err != nil {
		return err
	}
	connection := commandSession{settings: settings}
	defer func() { err = errors.Join(err, connection.close(cmd.Context())) }()
	if o.apply && !o.deploy && needsDeployment(tasks) {
		return invalid("清单中的 DNS 变更需要先部署再刷新缓存，请加 --deploy 或拆分清单")
	}
	for i := range tasks {
		tasks[i].selectViews(settings.DNS)
	}
	tasks = expandManifestForwards(cmd, &connection, tasks)
	return o.runDomainBatch(cmd, tasks, &connection, func(task domainTask, opts *options) error { return runDomainTask(cmd, &connection, task, opts) })
}

func needsDeployment(tasks []domainTask) bool {
	pending := false
	for _, task := range tasks {
		if task.Action != "flush" {
			pending = true
		} else if pending {
			return true
		}
	}
	return false
}

func readDomainTasks(input io.Reader) ([]domainTask, error) {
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

// Reject nulls, permissive YAML coercions and empty selectors before defaults
// can silently change a task's scope or select a different operation.
func checkTaskValue(key string, value *yaml.Node) error {
	switch key {
	case "addresses", "servers":
		if value.Kind != yaml.SequenceNode || len(value.Content) == 0 {
			return invalid(key + " 必须是非空列表")
		}
		for _, item := range value.Content {
			if item.ShortTag() != "!!str" || item.Value == "" {
				return invalid(key + " 中每一项必须是非空字符串")
			}
		}
	case "force", "follow_cname", "replace", "external", "override":
		if value.ShortTag() != "!!bool" {
			return invalid(key + " 必须是 true 或 false")
		}
	case "ttl", "view":
		if value.ShortTag() != "!!int" {
			return invalid(key + " 必须是整数")
		}
	default:
		if value.ShortTag() != "!!str" || value.Value == "" {
			return invalid("清单中的字段必须是非空字符串")
		}
	}
	return nil
}

func (t *domainTask) validateFields(node yaml.Node) error {
	var view, group bool
	for i := 0; i < len(node.Content); i += 2 {
		key, value := node.Content[i].Value, node.Content[i+1]
		if err := checkTaskValue(key, value); err != nil {
			return err
		}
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
					view = true
				case "view_group":
					group = true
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
	return t.scope().validate(view, group)
}

func runDomainTask(cmd *cobra.Command, connection *commandSession, task domainTask, opts *options) error {
	switch task.Action {
	case "flush":
		run, err := opts.cacheOperation(cmd, connection.settings.SSH, task.Servers)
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
