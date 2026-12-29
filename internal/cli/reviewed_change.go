package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"time"

	"github.com/spf13/cobra"

	"github.com/gatework/bam"
	"github.com/gatework/netops/v2/apply"
	"github.com/gatework/netops/v2/bootstrap"
	ncli "github.com/gatework/netops/v2/cli"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/lease"
	"github.com/gatework/netops/v2/operator"
	"github.com/gatework/netops/v2/store"
	"github.com/gatework/netops/v2/store/journal"
	fileseal "github.com/gatework/netops/v2/store/lease"
)

type stagedCommand struct {
	noDeploy                     bool
	edit                         objectEdit
	plan                         bool
	show, apply, confirm, verify string
}

func reviewedChangeCommand(o *options) *cobra.Command {
	var a stagedCommand
	cmd := &cobra.Command{Use: "change", Short: "按计划摘要保存并回读单项 BAM 对象变更，服务部署另行审批", Args: func(cmd *cobra.Command, args []string) error {
		if err := cobra.NoArgs(cmd, args); err != nil {
			return usageError{err}
		}
		return nil
	}}
	f := cmd.Flags()
	f.BoolVar(&a.noDeploy, "no-deploy", true, "只保存到 BAM，服务部署需要单独授权")
	f.BoolVar(&a.plan, "plan", false, "生成原生只保存计划")
	f.StringVar(&a.show, "show", "", "查看计划摘要")
	f.StringVar(&a.apply, "apply", "", "保存已确认的计划")
	f.StringVar(&a.confirm, "confirm", "", "确认完整计划摘要")
	f.StringVar(&a.verify, "verify", "", "按执行 ID 回读 BAM 对象")
	f.StringVar(&a.edit.Object, "object", "", "dns-txt-ttl、dhcp-range-name 或 ipam-network-name")
	f.Int64Var(&a.edit.ID, "object-id", 0, "已有对象 ID")
	f.StringVar(&a.edit.Scope, "scope", "", "DNS 区域名或精确 IPv4 网段")
	o.dnsFlags(cmd, false, false)
	f.StringVar(&a.edit.Value, "value", "", "目标 TTL 或名称")
	cmd.MarkFlagsOneRequired("plan", "show", "apply", "verify")
	cmd.MarkFlagsMutuallyExclusive("plan", "show", "apply", "verify")
	ncli.DescribeChangeActions(cmd, []string{"object", "object-id", "scope", "value"}, []string{"confirm"})
	ncli.SetChoices(f.Lookup("object"), "dns-txt-ttl", "dhcp-range-name", "ipam-network-name")
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		if err := a.validateAction(cmd); err != nil {
			return err
		}
		a.edit.View = o.scope.view
		return a.run(cmd, o)
	}
	return cmd
}

var executionReference = regexp.MustCompile(`^[a-f0-9]{32}$`)

func (a stagedCommand) validateAction(cmd *cobra.Command) error {
	flags := cmd.Flags()
	switch {
	case flags.Changed("plan"):
		ncli.SetResultSchema(cmd, "bam.change.plan.v1")
		if !a.plan {
			return ncli.WithIssue(invalid("--plan 需要启用规划"), "plan", "invalid_value")
		}
	case flags.Changed("apply"):
		ncli.SetResultSchema(cmd, "bam.change.apply.v1")
		if !evidence.Digest(a.apply).Valid() {
			return ncli.WithIssue(invalid("--apply 需要完整计划摘要"), "apply", "invalid_value")
		}
		if err := ncli.ConfirmDigest(evidence.Digest(a.apply), a.confirm); err != nil {
			return ncli.WithIssue(err, "confirm", "invalid_value")
		}
	case flags.Changed("show"):
		ncli.SetResultSchema(cmd, "bam.change.show.v1")
		if !evidence.Digest(a.show).Valid() {
			return ncli.WithIssue(invalid("--show 需要完整计划摘要"), "reference", "invalid_value")
		}
	case flags.Changed("verify"):
		ncli.SetResultSchema(cmd, "bam.change.verify.v1")
		if !executionReference.MatchString(a.verify) {
			return ncli.WithIssue(invalid("--verify 需要 32 位小写十六进制执行 ID"), "reference", "invalid_value")
		}
	}
	if a.apply == "" && flags.Changed("confirm") {
		return ncli.WithIssue(invalid("--confirm 需要 --apply"), "confirm", "unsupported")
	}
	if a.plan {
		return nil
	}
	for _, name := range []string{"view", "object", "object-id", "scope", "value"} {
		if flags.Changed(name) {
			return ncli.WithIssue(invalid("复核应遵守原计划的对象范围"), name, "unsupported")
		}
	}
	return nil
}

func (a stagedCommand) run(cmd *cobra.Command, o *options) error {
	if !a.noDeploy {
		return invalid("审批变更仅允许保存，请保留 --no-deploy")
	}
	ctx := cmd.Context()
	envName, _ := cmd.Flags().GetString("environment")
	home, _ := os.UserHomeDir()
	layout := bootstrap.Env{App: "bam", Home: home, Environ: bootstrap.Environ(os.Environ())}
	profile, err := layout.ReadEnvironment(ctx, envName, "")
	if err != nil {
		return err
	}
	if profile == nil {
		return errors.New("bam: configured environment required")
	}
	dir, err := changeDirectory(layout, profile.Name, false)
	if err != nil {
		return err
	}
	if a.plan {
		st, err := store.Open(dir)
		if err != nil {
			return err
		}
		return o.operation(func(c *cobra.Command, _ []string, api *session) error {
			p, err := a.edit.inspect(ctx, api, profile)
			if err != nil {
				return err
			}
			return p.issue(ctx, c, o, st)
		})(cmd, nil)
	}
	st, err := store.OpenExisting(dir)
	if err != nil {
		return err
	}
	ref, err := a.reference(ctx, st)
	if err != nil {
		return err
	}
	p, err := loadStaged(ctx, st, profile.Name, ref)
	if err != nil {
		return err
	}
	ds, err := p.currentDevices(ctx, profile)
	if err != nil {
		return err
	}
	if a.show != "" {
		if operator.ReviewingChange(ctx) {
			return operator.ReviewChange(ctx, ref, ds, "deploy", p)
		}
		return emit(cmd, o, p.result(ref))
	}
	if a.verify != "" {
		if err := p.checkReceipt(ctx, st, a.verify, ref); err != nil {
			return err
		}
	}
	return o.operation(func(c *cobra.Command, _ []string, api *session) error {
		if api.settings.BAM.URL != p.Endpoint || api.settings.BAM.ConfigurationID != p.Configuration {
			return errors.New("bam: service binding changed")
		}
		if a.verify != "" {
			if err := p.verify(ctx, api, profile); err != nil {
				return err
			}
			return emit(c, o, map[string]string{"execution_id": a.verify, "reference": ref, "object": "verified", "service_deployment": p.ServiceDeployment})
		}
		id, err := applyStaged(ctx, api, st, layout, profile, p, ref, ds)
		return errors.Join(err, emit(c, o, map[string]string{"execution_id": id, "reference": ref, "service_deployment": p.ServiceDeployment}))
	})(cmd, nil)
}

func (p *stagedPlan) result(ref string) map[string]any {
	return map[string]any{"reference": ref, "plan": p, "service_deployment": p.ServiceDeployment}
}

func (p *stagedPlan) issue(ctx context.Context, cmd *cobra.Command, o *options, st *store.Store) error {
	if p.Expected == p.Baseline {
		return errors.New("bam: requested value already present")
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	ref := string(evidence.DigestOf(raw))
	if _, err := st.Write(ctx, "plans/"+ref+".json", raw); err != nil {
		return err
	}
	return emit(cmd, o, p.result(ref))
}

type objectReceipt struct {
	Plan     string `json:"plan"`
	ObjectID int64  `json:"object_id"`
	State    string `json:"state"`
}

func (a stagedCommand) reference(ctx context.Context, st *store.Store) (string, error) {
	if a.apply != "" && a.confirm != a.apply {
		return "", errors.New("bam: plan digest confirmation required")
	}
	if a.verify == "" {
		return cmp.Or(a.show, a.apply), nil
	}
	attempt, err := journal.OpenAttempt(ctx, st.Root(), a.verify)
	if err != nil {
		return "", err
	}
	defer attempt.Close()
	return attempt.Plan, nil
}

func (p *stagedPlan) checkReceipt(ctx context.Context, st *store.Store, id, ref string) error {
	var receipt objectReceipt
	if err := st.ReadJSON(ctx, filepath.Join("attempts", id, "object.json"), 4096, &receipt); err != nil {
		return err
	}
	if receipt.Plan != ref || receipt.ObjectID != p.Edit.ID || !slices.Contains([]string{"write_intent", "object_verified", "unconfirmed"}, receipt.State) {
		return errors.New("bam: invalid object receipt")
	}
	return nil
}

func loadStaged(ctx context.Context, st *store.Store, env, ref string) (stagedPlan, error) {
	var p stagedPlan
	if !evidence.Digest(ref).Valid() {
		return p, errors.New("bam: invalid plan digest")
	}
	raw, err := st.Read(ctx, "plans/"+ref+".json", 1<<20)
	if err != nil {
		return p, err
	}
	if string(evidence.DigestOf(raw)) != ref || json.Unmarshal(raw, &p) != nil || p.Environment != env || len(p.Devices) == 0 || p.ServiceDeployment != "requires_operator" || !bam.IsStrongETag(p.Version) {
		return p, errors.New("bam: plan identity mismatch")
	}
	return p, nil
}

func (p *stagedPlan) verify(ctx context.Context, api *session, profile *bootstrap.Environment) error {
	current, err := p.Edit.inspect(ctx, api, profile)
	if err != nil {
		return err
	}
	if current.Baseline != p.Expected || !slices.Equal(current.Targets, p.Targets) || current.Parent != p.Parent || !reflect.DeepEqual(current.Devices, p.Devices) {
		return errors.New("bam: object readback unconfirmed")
	}
	return nil
}

func applyStaged(ctx context.Context, api *session, st *store.Store, layout bootstrap.Env, profile *bootstrap.Environment, p stagedPlan, ref string, ds []device.Device) (id string, err error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	filestore, err := fileseal.Open(layout.SharedDir(bootstrap.LeaseArea))
	if err != nil {
		return "", err
	}
	a, err := journal.StartAttempt(ctx, st.Root(), ref)
	if err != nil {
		return "", err
	}
	defer a.Close()
	keys := make([]string, len(ds))
	for i, d := range ds {
		keys[i] = lease.Key(d)
	}
	manager := lease.NewManager(filestore, nil)
	locked, err := manager.Acquire(ctx, keys, lease.Holder{Tool: "bam", Actor: operator.ManagedActor(ctx), Purpose: a.ID}, 3*time.Minute)
	if err != nil {
		return a.ID, err
	}
	defer releaseStaged(ctx, manager, locked, &err)
	current, err := p.Edit.inspect(ctx, api, profile)
	if err != nil {
		return a.ID, err
	}
	d, err := docDigest(current)
	if err != nil || string(d) != ref {
		return a.ID, errors.New("bam: reviewed baseline changed")
	}
	receiptPath := filepath.Join("attempts", a.ID, "object.json")
	receipt := objectReceipt{Plan: ref, ObjectID: p.Edit.ID, State: "write_intent"}
	if _, err = st.WriteJSON(ctx, receiptPath, receipt); err != nil {
		return a.ID, err
	}
	err = p.save(ctx, api, ref)
	receipt.State = "unconfirmed"
	if err == nil {
		err = p.verify(ctx, api, profile)
		if err == nil {
			receipt.State = "object_verified"
		}
	}
	persist, cancelPersist := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancelPersist()
	_, saveErr := st.WriteJSON(persist, receiptPath, receipt)
	return a.ID, errors.Join(err, saveErr)
}

// Start the release timeout on return, even if the operation was canceled.
// A release failure leaves the recorded outcome intact.
func releaseStaged(ctx context.Context, manager *lease.Manager, locked lease.Set, result *error) {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), apply.DefaultPersistTimeout)
	defer cancel()
	if err := manager.Release(cleanup, locked); err != nil {
		*result = errors.Join(*result, err)
	}
}

func (p *stagedPlan) save(ctx context.Context, api *session, ref string) error {
	coll, err := p.Edit.collection()
	if err != nil {
		return err
	}
	// Prove that the endpoint evaluates preconditions before disclosing state.
	// A resource that ignores If-Match cannot accept an automated edit.
	path := coll + "/" + strconv.FormatInt(p.Edit.ID, 10)
	probe := bam.Request{Method: http.MethodGet, Path: path, Header: http.Header{"If-Match": {`"net-mcp-invalid-` + ref + `"`}}}
	err = api.client.Do(ctx, probe, nil)
	apiErr, ok := errors.AsType[*bam.APIError](err)
	if !ok || apiErr.StatusCode != http.StatusPreconditionFailed {
		return errors.New("bam: conditional request support unconfirmed")
	}
	_, err = bam.NewCollection[bam.Document](api.client, coll).Update(ctx, p.Edit.ID, func(doc bam.Document) error {
		got, err := docDigest(doc)
		if err != nil || got != p.Baseline {
			return errors.New("bam: object changed before save")
		}
		doc[p.Field] = p.After
		return nil
	}, bam.WithChangeControlComment("net-mcp review "+ref), bam.WithIfMatch(p.Version))
	return err
}
