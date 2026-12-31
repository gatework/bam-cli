package cli

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/gatework/bam-cli/internal/workflow"
	"github.com/gatework/bam/deployment"
	ncli "github.com/gatework/netops/v2/cli"
	"github.com/gatework/netops/v2/store"
	"github.com/gatework/netops/v2/term"
)

const viewReceiptLimit = 2 << 20

// Persist only identifiers and outcomes. No request bodies, credentials,
// comments, view details, raw replies or error messages belong in a receipt.
type viewReceipt struct {
	ID          string           `json:"execution_id"`
	Scope       string           `json:"scope"`
	Plan        string           `json:"plan_digest"`
	Started     time.Time        `json:"started_at"`
	Updated     time.Time        `json:"updated_at"`
	Views       []int64          `json:"view_ids"`
	Steps       []viewStep       `json:"steps"`
	Deployments []viewDeployment `json:"deployments,omitempty"`
}

type viewStep struct {
	View     int64  `json:"view_id"`
	Action   string `json:"action"`
	Zone     int64  `json:"zone_id,omitempty"`
	Object   int64  `json:"object_id,omitempty"`
	Workflow int64  `json:"workflow_id,omitempty"`
	State    string `json:"state"`
}

type viewDeployment struct {
	Server   int64  `json:"server_id"`
	Task     int64  `json:"task_id,omitempty"`
	Workflow int64  `json:"workflow_id,omitempty"`
	State    string `json:"state"`
}

type viewJournal struct {
	mu      sync.Mutex
	st      *store.Store
	index   map[*step]int
	receipt viewReceipt
	failed  error
}

func viewScope(env, endpoint string, configuration int64) (string, string, error) {
	root, err := changeDirectory(bamLayout(), env, false)
	if err != nil {
		return "", "", err
	}
	scope, err := scopeFingerprint([]any{env, endpoint, configuration})
	if err != nil {
		return "", "", err
	}
	path := filepath.Join(root, "multi-view", scope)
	return path, scope, bamLayout().CheckPath(path)
}

func startViews(ctx context.Context, result *changeResult) (*viewJournal, error) {
	dir, scope, err := viewScope(result.Environment, result.Server, result.Configuration)
	if err != nil {
		return nil, err
	}
	st, err := store.Open(dir)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	var raw [16]byte
	binary.BigEndian.PutUint64(raw[:8], uint64(now.UnixNano()))
	rand.Read(raw[8:])
	id := hex.EncodeToString(raw[:])
	j := &viewJournal{st: st, index: make(map[*step]int), receipt: viewReceipt{ID: id, Scope: scope, Plan: result.fingerprint, Views: result.Views, Started: now}}
	for i, s := range result.Steps {
		if s.ViewID <= 0 || !slices.Contains(result.Views, s.ViewID) {
			return nil, errors.New("缺少已核实的 BAM 视图编号")
		}
		j.index[&result.Steps[i]] = i
		j.receipt.Steps = append(j.receipt.Steps, viewStep{View: s.ViewID, Action: s.Action, Zone: s.ZoneID, Object: s.ObjectID, State: "not_started"})
	}
	for _, target := range result.Targets {
		j.receipt.Deployments = append(j.receipt.Deployments, viewDeployment{Server: target.ServerID, State: "not_started"})
	}
	if err := j.persist(ctx); err != nil {
		return nil, err
	}
	result.ExecutionID = id
	result.journal = j
	return j, nil
}

// Hold the mutex only while updating the local receipt. No BAM round trip
// is serialized. After an I/O failure stop admitting new writes, while
// allowing other already-dispatched steps to preserve their outcomes.
func (j *viewJournal) persist(ctx context.Context) error {
	j.receipt.Updated = time.Now().UTC()
	_, err := j.st.WriteJSONLimit(ctx, j.receipt.ID+".json", j.receipt, viewReceiptLimit)
	if err != nil {
		j.failed = err
	}
	return err
}

func (j *viewJournal) record(ctx context.Context, s *step, starting bool) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	index, ok := j.index[s]
	if !ok {
		return errors.New("未知 BAM 变更步骤")
	}
	r := &j.receipt.Steps[index]
	if starting {
		if j.failed != nil {
			return j.failed
		}
		r.State = "write_intent"
		return j.persist(ctx)
	}
	r.State, r.Workflow = s.State, s.WorkflowID
	if s.State == "complete" && s.Result != nil {
		var created struct {
			ID int64 `json:"id"`
		}
		if b, err := json.Marshal(s.Result); err == nil && json.Unmarshal(b, &created) == nil && created.ID > 0 {
			r.Object = created.ID
		}
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return j.persist(cleanup)
}

func (j *viewJournal) apply(ctx context.Context, steps []step, progress func(step)) error {
	if j == nil {
		return workflow.ApplySteps(ctx, steps, progress)
	}
	for i := range steps {
		if err := j.record(ctx, &steps[i], true); err != nil {
			return err
		}
		err := workflow.ApplySteps(ctx, steps[i:i+1], progress)
		if e := errors.Join(err, j.record(ctx, &steps[i], false)); e != nil {
			return e
		}
	}
	return nil
}

func (j *viewJournal) deployment(ctx context.Context, d workflow.Deployment) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	for i, old := range j.receipt.Deployments {
		if old.Server != d.ServerID {
			continue
		}
		if d.State == "write_intent" && j.failed != nil {
			return j.failed
		}
		state := d.State
		switch state {
		case "write_intent", "not_started", "rejected", "pending", "PENDING", "QUEUED", "RUNNING", "COMPLETED", "COMPLETED_WITH_WARNINGS", "FAILED", "CANCELLED", "CANCELLING":
		default:
			state = "unconfirmed"
		}
		if d.WaitUnconfirmed {
			state = "unconfirmed"
		}
		next := viewDeployment{Server: d.ServerID, Task: d.TaskID, Workflow: d.WorkflowID, State: state}
		if old == next {
			return nil
		}
		j.receipt.Deployments[i] = next
		return j.persist(ctx)
	}
	// A merged deployment can include servers belonging only to another task.
	return nil
}

func (api *session) deployViews(ctx context.Context, targets []deploymentTarget, wait bool, o *options, journals []*viewJournal) ([]deploymentResult, error) {
	if len(journals) == 0 {
		return api.deploy(ctx, deployment.DNS, targets, wait, o.writeOptions())
	}
	record := func(d workflow.Deployment) error {
		persist, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		var failure error
		for _, j := range journals {
			failure = errors.Join(failure, j.deployment(persist, d))
		}
		return failure
	}
	return workflow.DeployRecorded(ctx, deployment.New(api.client), deployment.DNS, targets, wait, o.writeOptions(), record)
}

func receiptCommand(o *options) *cobra.Command {
	cmd := &cobra.Command{Use: "receipt [执行ID]", Short: "离线核对多视图变更及部署回执，省略 ID 列出最近 20 次执行", Args: cobra.MaximumNArgs(1)}
	ncli.SetCommandScope(cmd, "offline_read", "sensitive")
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		ncli.SetResultSchema(cmd, "bam.receipt.v1")
		if len(args) > 0 && !executionReference.MatchString(args[0]) {
			return invalid("请指定完整的 32 位小写十六进制执行 ID")
		}
		settings, _, err := load(cmd, o)
		if err != nil {
			return err
		}
		path, scope, err := viewScope(settings.Environment, settings.BAM.URL, settings.BAM.ConfigurationID)
		if err != nil {
			return err
		}
		st, err := store.OpenExisting(path)
		if errors.Is(err, fs.ErrNotExist) && len(args) == 0 {
			return renderReceipts(cmd, o, nil)
		}
		if err != nil {
			return err
		}
		ids, err := viewReceiptIDs(st, args)
		if err != nil {
			return err
		}
		rows := make([]viewReceipt, 0, len(ids))
		for _, id := range ids {
			var r viewReceipt
			if err := st.ReadJSON(cmd.Context(), id+".json", viewReceiptLimit, &r); err != nil {
				return err
			}
			if err := r.reconcile(id, scope); err != nil {
				return err
			}
			rows = append(rows, r)
		}
		return renderReceipts(cmd, o, rows)
	}
	return cmd
}

// An intent is not an acknowledgement. Do not update the frozen receipt or
// attempt a network read when presenting an interrupted execution.
func (r *viewReceipt) reconcile(id, scope string) error {
	invalid := errors.New("多视图执行回执不完整或范围不符")
	if r.ID != id || r.Scope != scope || r.Started.IsZero() || r.Updated.Before(r.Started) || len(r.Steps) == 0 || len(r.Views) < 2 || len(r.Plan) != 64 {
		return invalid
	}
	for i, s := range r.Steps {
		if !slices.Contains(r.Views, s.View) || s.View <= 0 || s.Action == "" || term.SingleLine(s.Action) != s.Action {
			return invalid
		}
		switch s.State {
		case "write_intent":
			r.Steps[i].State = "unconfirmed"
		case "not_started", "complete", "rejected", "pending", "unconfirmed":
		default:
			return invalid
		}
	}
	tasks := make(map[int64]int)
	for _, d := range r.Deployments {
		if d.Task > 0 {
			tasks[d.Task]++
		}
	}
	for i, d := range r.Deployments {
		if d.Server <= 0 || term.SingleLine(d.State) != d.State || d.State == "" {
			return invalid
		}
		if d.State == "write_intent" || tasks[d.Task] > 1 {
			r.Deployments[i].State = "unconfirmed"
		}
	}
	return nil
}

func renderReceipts(cmd *cobra.Command, o *options, rows []viewReceipt) error {
	if o.json {
		if rows == nil {
			rows = []viewReceipt{}
		}
		return emit(cmd, o, rows)
	}
	var b strings.Builder
	if len(rows) == 0 {
		b.WriteString("尚无多视图执行回执\n")
	}
	for _, r := range rows {
		fmt.Fprintf(&b, "%s  %s\n", r.ID, r.Started.Format(time.RFC3339))
		for _, s := range r.Steps {
			fmt.Fprintf(&b, "  视图 %d  %s  %s", s.View, actionLabel(s.Action), changeStepLabel(s.State))
			if s.Object > 0 {
				fmt.Fprintf(&b, "  对象 %d", s.Object)
			}
			if s.Workflow > 0 {
				fmt.Fprintf(&b, "  工作流 %d", s.Workflow)
			}
			b.WriteByte('\n')
		}
		for _, d := range r.Deployments {
			fmt.Fprintf(&b, "  部署服务器 %d  %s", d.Server, deploymentState(d.State))
			if d.Task > 0 {
				fmt.Fprintf(&b, "  任务 %d", d.Task)
			}
			if d.Workflow > 0 {
				fmt.Fprintf(&b, "  工作流 %d", d.Workflow)
			}
			b.WriteByte('\n')
		}
	}
	if len(rows) > 0 {
		b.WriteString("仅列本地回执，未确认项请核对 BAM 历史，切勿直接重放。\n")
	}
	return term.Printf(cmd.OutOrStdout(), "%s", b.String())
}

func viewReceiptIDs(st *store.Store, args []string) ([]string, error) {
	if len(args) > 0 {
		return args, nil
	}
	files, err := st.List("")
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, file := range slices.Backward(files) {
		if name, ok := strings.CutSuffix(file, ".json"); ok && executionReference.MatchString(name) {
			ids = append(ids, name)
			if len(ids) == 20 {
				break
			}
		}
	}
	return ids, nil
}
