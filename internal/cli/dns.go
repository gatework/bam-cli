package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/gatework/bam"
	"github.com/gatework/bam-cli/internal/workflow"
	"github.com/gatework/bam/dns"
	"github.com/gatework/bam/dns/responsepolicy"
)

func domain(raw string, underscores bool) (string, error) {
	name := strings.ToLower(strings.TrimSuffix(raw, "."))
	if len(name) > 253 || !strings.Contains(name, ".") {
		return "", invalid("请输入完整域名，例如 app.example.com")
	}
	for label := range strings.SplitSeq(name, ".") {
		if !validLabel(label, underscores) {
			return "", invalid("域名格式无效，请检查域名各段")
		}
	}
	return name, nil
}

func validLabel(label string, underscores bool) bool {
	if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
		return false
	}
	for _, c := range label {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || underscores && c == '_') {
			return false
		}
	}
	return true
}

// Query by exact name and view. BAM 9.6 rejects type filters on child zone collections.
func (api *session) lookupZone(ctx context.Context, view int64, name string) (dns.Zone, error) {
	options := bam.ListOptions{Where: bam.And(bam.MatchID("view.id", view), bam.Match("absoluteName", name))}
	zones, err := collect(bam.NewCollection[dns.Zone](api.client, "zones").All(ctx, options))
	if err != nil {
		return dns.Zone{}, err
	}
	zone, err := identify(zones, func(zone dns.Zone) bool {
		return zone.Type == "Zone" && zone.View.ID == view && sameName(zone.AbsoluteName, name)
	})
	if err != nil {
		return dns.Zone{}, err
	}
	if err := api.checkZoneScope(zone, view); err != nil {
		return dns.Zone{}, err
	}
	return zone, nil
}

// A child collection may omit the view, but supplied ownership fields must
// always agree. An inconsistent response must never look like a missing zone.
func (api *session) checkZoneScope(zone dns.Zone, view int64) error {
	if zone.ID <= 0 || zone.View.ID != 0 && zone.View.ID != view ||
		zone.Configuration.ID != 0 && zone.Configuration.ID != api.settings.BAM.ConfigurationID {
		return fmt.Errorf("区域 ID %d 与视图 %d 或当前 BAM 配置不符", zone.ID, view)
	}
	return nil
}

type zoneParent struct {
	zones dns.Zones
	id    int64 // Zero for zones directly under a view.
}

func (api *session) newZone(ctx context.Context, view int64, name string) (zoneParent, dns.ZoneSpec, error) {
	client := dns.New(api.client)
	children := zoneParent{zones: client.Zones(view)}
	for suffix := name; strings.Contains(suffix, "."); {
		_, suffix, _ = strings.Cut(suffix, ".")
		parent, err := api.lookupZone(ctx, view, suffix)
		if err == nil {
			children = zoneParent{zones: client.Subzones(parent.ID), id: parent.ID}
			break
		}
		if !errors.Is(err, bam.ErrNotFound) {
			return children, dns.ZoneSpec{}, err
		}
	}
	enabled := true
	return children, dns.ZoneSpec{AbsoluteName: name, DeploymentEnabled: &enabled}, nil
}

func (api *session) createZone(ctx context.Context, parent zoneParent, view int64, spec dns.ZoneSpec, options []bam.WriteOption) (dns.Zone, error) {
	zone, err := parent.zones.Create(ctx, spec, append(options, dns.WithMultiLabelZoneNames(true))...)
	if err != nil {
		return zone, err
	}
	wrongName := zone.Name == "" || !sameName(zone.AbsoluteName, spec.AbsoluteName)
	wrongConfig := zone.Configuration.ID != 0 && zone.Configuration.ID != api.settings.BAM.ConfigurationID
	if zone.View.ID != view || wrongConfig || wrongName {
		return zone, fmt.Errorf("BAM 返回的新建区域 %q（ID %d，视图 %d）与请求的 %q、视图 %d 或配置不符",
			zone.AbsoluteName, zone.ID, zone.View.ID, spec.AbsoluteName, view)
	}
	return zone, nil
}

func zones(o *options) *cobra.Command {
	var name string
	var deploymentEnabled bool
	root := &cobra.Command{Use: "zone", Short: "管理 DNS 区域"}
	o.dnsFlags(root, true, false)
	for _, action := range []string{"list", "get", "add", "update", "delete"} {
		use, argc := action+" <fqdn>", 1
		if action == "list" {
			use, argc = action, 0
		}
		cmd := command(use, "查询或变更 DNS 区域", argc, o.dnsOperation("", func(cmd *cobra.Command, args []string, api *session, views selectedViews) error {
			view := views.ids[0]
			if err := api.verifyView(cmd.Context(), view); err != nil {
				return err
			}
			client := dns.New(api.client)
			return o.zoneAction(cmd, api, client, view, action, args, name, deploymentEnabled)
		}))
		if action == "update" {
			cmd.Flags().StringVar(&name, "name", "", "新的相对区域名称")
			cmd.Flags().BoolVar(&deploymentEnabled, "deployment-enabled", false, "启用或停用该区域的部署")
			cmd.MarkFlagsOneRequired("name", "deployment-enabled")
		}
		if action == "add" || action == "update" || action == "delete" {
			o.writeFlags(cmd)
		}
		root.AddCommand(cmd)
	}
	return root
}

func (o *options) zoneAction(cmd *cobra.Command, api *session, client *dns.Client, view int64, action string, args []string, name string, enabled bool) error {
	ctx := cmd.Context()
	if action == "list" {
		data, err := collect(client.Zones(view).All(ctx, bam.ListOptions{}))
		if err != nil {
			return err
		}
		for _, zone := range data {
			if err := api.checkZoneScope(zone, view); err != nil {
				return err
			}
		}
		return emit(cmd, o, data)
	}
	fqdn, err := domain(args[0], false)
	if err != nil {
		return err
	}
	zone, err := api.lookupZone(ctx, view, fqdn)
	if action == "add" {
		if err == nil {
			return errors.New("DNS 区域已存在")
		}
		if !errors.Is(err, bam.ErrNotFound) {
			return err
		}
		children, spec, err := api.newZone(ctx, view, fqdn)
		if err != nil {
			return err
		}
		return o.applyDNS(cmd, api, step{Action: "create_zone", ParentZoneID: children.id, ViewID: view, Detail: fqdn, Apply: func(ctx context.Context) (any, error) {
			return api.createZone(ctx, children, view, spec, o.writeOptions())
		}})
	}
	if err != nil {
		return err
	}
	entry := step{ViewID: view, ObjectID: zone.ID, Detail: zone}
	switch action {
	case "get":
		return emit(cmd, o, zone)
	case "update":
		if cmd.Flags().Changed("name") && !validLabel(strings.ToLower(name), false) {
			return invalid("相对区域名称无效")
		}
		changes := dns.ZoneChanges{Name: changed(cmd, "name", name), DeploymentEnabled: changed(cmd, "deployment-enabled", enabled)}
		entry.Action = "update_zone"
		entry.Apply = func(ctx context.Context) (any, error) {
			return api.updateZone(ctx, zone, changes, o.writeOptions())
		}
	case "delete":
		entry.Action = "delete_zone"
		inspection, err := api.inspectZone(ctx, zone)
		if err != nil {
			return err
		}
		entry.Detail = inspection
		entry.Before = inspection
		entry.Apply = func(ctx context.Context) (any, error) {
			return nil, api.deleteZone(ctx, inspection, o.writeOptions())
		}
	}
	return o.applyDNS(cmd, api, entry)
}

func blacklist(o *options) *cobra.Command {
	var policyID int64
	var newName string
	root := &cobra.Command{Use: "blacklist", Short: "管理域名黑名单条目"}
	root.PersistentFlags().Int64Var(&policyID, "policy-id", 0, "响应策略 ID")
	for _, action := range []string{"list", "get", "add", "update", "delete"} {
		use, argc := action+" <fqdn>", 1
		if action == "list" {
			use, argc = action, 0
		}
		cmd := command(use, "查询或变更响应策略条目", argc, o.operation(func(cmd *cobra.Command, args []string, api *session) error {
			id := policyID
			if id == 0 {
				id = api.settings.DNS.ResponsePolicyID
			}
			if id <= 0 {
				return invalid("请指定响应策略 ID")
			}
			items, err := api.policy(cmd.Context(), id)
			if err != nil {
				return err
			}
			return o.blacklistAction(cmd, api, items, action, args, newName)
		}))
		if action == "update" {
			cmd.Flags().StringVar(&newName, "name", "", "替换后的域名")
			_ = cmd.MarkFlagRequired("name")
		}
		if action == "add" || action == "update" || action == "delete" {
			o.writeFlags(cmd)
		}
		root.AddCommand(cmd)
	}
	return root
}

func (o *options) blacklistAction(cmd *cobra.Command, api *session, items responsepolicy.Items, action string, args []string, newName string) error {
	ctx := cmd.Context()
	if action == "list" {
		entries, err := collect(items.All(ctx, bam.ListOptions{}))
		if err != nil {
			return err
		}
		return emit(cmd, o, entries)
	}
	name, err := domain(args[0], false)
	if err != nil {
		return err
	}
	entry, err := findPolicyItem(ctx, items, name)
	if action == "add" && errors.Is(err, bam.ErrNotFound) {
		return o.applyDNS(cmd, api, step{Action: "create_policy_item", Detail: name, Apply: func(ctx context.Context) (any, error) {
			return items.Create(ctx, responsepolicy.ItemSpec{Name: name}, o.writeOptions()...)
		}})
	}
	if err != nil {
		return err
	}
	switch action {
	case "get":
		return emit(cmd, o, entry)
	case "add":
		return o.applyDNS(cmd, api)
	case "update":
		replacement, err := domain(newName, false)
		if err != nil {
			return err
		}
		return o.applyDNS(cmd, api, step{Action: "update_policy_item", ObjectID: entry.ID, Detail: replacement, Apply: func(ctx context.Context) (any, error) {
			if err := verifyPolicyEntry(ctx, items, entry); err != nil {
				return nil, err
			}
			return responsepolicy.New(api.client).GlobalItems().Update(ctx, entry.ID, responsepolicy.ItemChanges{Name: bam.Set(replacement)}, o.writeOptions()...)
		}})
	case "delete":
		return o.applyDNS(cmd, api, deleteStep("delete_policy_item", entry.ID, entry, func(ctx context.Context) error {
			if err := verifyPolicyEntry(ctx, items, entry); err != nil {
				return err
			}
			return responsepolicy.New(api.client).GlobalItems().Delete(ctx, entry.ID, o.writeOptions()...)
		}))
	default:
		return fmt.Errorf("未知响应策略操作 %q", action)
	}
}

func findPolicyItem(ctx context.Context, items responsepolicy.Items, name string) (responsepolicy.Item, error) {
	var found responsepolicy.Item
	for item, err := range items.All(ctx, bam.ListOptions{Where: bam.Match("name", name)}) {
		if err != nil {
			return responsepolicy.Item{}, err
		}
		if !sameName(item.Name, name) {
			continue
		}
		if item.ID <= 0 || item.Type != "ResponsePolicyItem" {
			return responsepolicy.Item{}, errors.New("BAM 返回无效的响应策略条目")
		}
		if found.ID != 0 {
			return responsepolicy.Item{}, bam.ErrAmbiguous
		}
		found = item
	}
	if found.ID == 0 {
		return found, bam.ErrNotFound
	}
	return found, nil
}

func verifyPolicyEntry(ctx context.Context, items responsepolicy.Items, want responsepolicy.Item) error {
	got, err := findPolicyItem(ctx, items, want.Name)
	if err == nil && (got.ID != want.ID || got.Type != want.Type || !sameName(got.Name, want.Name)) {
		err = errors.New("黑名单条目归属或名称已变化，请重新预览")
	}
	if err != nil {
		return workflow.VerificationError{BeforeWrite: true, Err: err}
	}
	return nil
}
