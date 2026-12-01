package cli

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gatework/bam"
	"github.com/gatework/bam/deployment"
	"github.com/gatework/bam/dns"
	"github.com/gatework/bam/dns/responsepolicy"
	"github.com/gatework/bam/ipam"
)

type deploymentTarget struct {
	ServerID   int64  `json:"server_id"`
	ServerName string `json:"server_name,omitempty"`
	ServerIP   string `json:"server_ip,omitempty"`
}

func (target deploymentTarget) label() string {
	if target.ServerName != "" {
		return consoleText(target.ServerName)
	}
	if target.ServerIP != "" {
		return target.ServerIP
	}
	return fmt.Sprintf("BAM 目标 ID %d", target.ServerID)
}

func (target deploymentTarget) result(state string) deploymentResult {
	return deploymentResult{ServerID: target.ServerID, ServerName: target.ServerName, ServerIP: target.ServerIP, State: state}
}

type deploymentResult struct {
	ServerID        int64  `json:"server_id"`
	WorkflowID      int64  `json:"workflow_id,omitempty"`
	TaskID          int64  `json:"task_id,omitempty"`
	State           string `json:"state"`
	Message         string `json:"message,omitempty"`
	ServerName      string `json:"server_name,omitempty"`
	ServerIP        string `json:"server_ip,omitempty"`
	HTTPStatus      int    `json:"http_status,omitempty"`
	WaitUnconfirmed bool   `json:"wait_unconfirmed,omitempty"`
}

func (api *session) interfaceByID(ctx context.Context, id int64) (deployment.Interface, error) {
	if api.forward != nil {
		if v, ok := api.forward.interfaces[id]; ok {
			return v, nil
		}
	}
	v, err := api.readInterfaceByID(ctx, id)
	if api.forward != nil && err == nil {
		api.forward.interfaces[id] = v
	}
	return v, err
}

func (api *session) readInterfaceByID(ctx context.Context, id int64) (deployment.Interface, error) {
	entry, err := deployment.New(api.client).GlobalInterfaces().Get(ctx, id)
	if err != nil {
		return entry, err
	}
	if entry.ID != id || entry.Server.ID <= 0 || entry.Configuration.ID != 0 && entry.Configuration.ID != api.settings.BAM.ConfigurationID {
		return entry, errors.New("接口不属于配置指定的 BAM Configuration")
	}
	if entry.Configuration.ID == 0 {
		// Some interface payloads identify scope only through the owning server.
		owner, err := bam.NewCollection[deployment.Server](api.client, "servers").Get(ctx, entry.Server.ID)
		if err != nil {
			return entry, err
		}
		if owner.ID != entry.Server.ID || owner.Configuration.ID != api.settings.BAM.ConfigurationID {
			return entry, errors.New("接口所属服务器不在配置指定的 BAM Configuration 中")
		}
	}
	return entry, nil
}

func (api *session) resolverInterfaces(ctx context.Context) ([]deployment.Interface, error) {
	if api.forward != nil {
		if v := api.forward.resolvers; v != nil {
			return v, nil
		}
	}
	v, err := api.readResolverInterfaces(ctx)
	if api.forward != nil && err == nil {
		api.forward.resolvers = v
	}
	return v, err
}

func (api *session) readResolverInterfaces(ctx context.Context) ([]deployment.Interface, error) {
	view := api.settings.DNS.DefaultView
	if view <= 0 {
		return nil, invalid("请设置 dns.default_view 以发现部署服务器")
	}
	if err := api.verifyView(ctx, view); err != nil {
		return nil, err
	}
	client := dns.New(api.client)
	seen := map[int64]bool{}
	var result []deployment.Interface
	roles, err := dnsRoles(ctx, api.client, "views", view)
	if err != nil {
		return nil, err
	}
	for _, role := range roles {
		if role.RoleType != dns.RoleForwarding {
			continue
		}
		for entry, err := range client.RoleInterfaces(role.ID).All(ctx, bam.ListOptions{}) {
			if err != nil {
				return nil, err
			}
			if entry.Role == "" || entry.Role == "SERVICE" {
				if !seen[entry.ID] {
					item, err := api.interfaceByID(ctx, entry.ID)
					if err != nil {
						return nil, err
					}
					seen[entry.ID] = true
					result = append(result, item)
				}
			}
		}
	}
	if len(result) == 0 {
		return nil, errors.New("默认视图中没有托管的 DNS 解析接口")
	}
	return result, nil
}

func (api *session) deploymentTargets(ctx context.Context, selected []int64, interfaces []deployment.Interface) ([]deploymentTarget, error) {
	client := deployment.New(api.client)
	if len(selected) == 0 {
		return nil, errors.New("没有选定部署服务器")
	}
	ids := slices.Clone(selected)
	slices.Sort(ids)
	ids = slices.Compact(ids)
	targets := make([]deploymentTarget, 0, len(ids))
	for _, id := range ids {
		if id <= 0 {
			return nil, invalid("部署服务器 ID 必须是正整数")
		}
		server, err := client.GlobalServers().Get(ctx, id)
		if err != nil {
			return nil, err
		}
		if server.ID != id || server.Configuration.ID != api.settings.BAM.ConfigurationID {
			return nil, errors.New("部署服务器不属于配置指定的 BAM Configuration")
		}
		targets = append(targets, targetForServer(server, interfaces))
	}
	return targets, nil
}

func targetForServer(server deployment.Server, interfaces []deployment.Interface) deploymentTarget {
	target := deploymentTarget{ServerID: server.ID, ServerName: strings.TrimSpace(server.Name)}
	var management []netip.Addr
	for _, entry := range interfaces {
		address := entry.ManagementAddress.Unmap()
		if entry.Server.ID == server.ID && address.IsValid() && !address.IsUnspecified() && !slices.Contains(management, address) {
			management = append(management, address)
		}
	}
	if len(management) == 1 {
		target.ServerIP = management[0].String()
	}
	return target
}

func (api *session) dnsDeploymentTargets(ctx context.Context) ([]deploymentTarget, error) {
	if api.forward != nil && api.forward.targets != nil {
		return api.forward.targets, nil
	}
	interfaces, err := api.resolverInterfaces(ctx)
	if err != nil {
		return nil, err
	}
	targets, err := api.interfaceDeploymentTargets(ctx, interfaces)
	if err == nil && api.forward != nil {
		api.forward.targets = targets
	}
	return targets, err
}

func (api *session) interfaceDeploymentTargets(ctx context.Context, interfaces []deployment.Interface) ([]deploymentTarget, error) {
	ids := make([]int64, 0, len(interfaces))
	for _, entry := range interfaces {
		ids = append(ids, entry.Server.ID)
	}
	return api.deploymentTargets(ctx, ids, interfaces)
}

func (api *session) deploy(ctx context.Context, service deployment.Service, servers []deploymentTarget, wait bool, options []bam.WriteOption) ([]deploymentResult, error) {
	client := deployment.New(api.client)
	results, failure := submitDeployments(ctx, client, service, servers, wait, options)
	if wait {
		deadline, cancel := context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()
		for i, result := range results {
			if result.TaskID <= 0 {
				continue
			}
			task, err := client.Tasks().Wait(deadline, result.TaskID, deployment.WaitOptions{})
			if task.State != "" {
				results[i].State = string(task.State)
				results[i].Message = task.Message
			}
			if err != nil {
				_, terminal := errors.AsType[*deployment.FailureError](err)
				results[i].WaitUnconfirmed = !terminal
				failure = errors.Join(failure, fmt.Errorf("部署任务 %d：%w", result.TaskID, err))
			}
		}
	}
	return results, failure
}

func submitDeployments(ctx context.Context, client *deployment.Client, service deployment.Service, servers []deploymentTarget, wait bool, options []bam.WriteOption) ([]deploymentResult, error) {
	maxConcurrentDeployments := 1
	if service == deployment.DNS {
		maxConcurrentDeployments = 5
	}
	results := make([]deploymentResult, len(servers))
	failures := make([]error, len(servers))
	for first := 0; first < len(servers); first += maxConcurrentDeployments {
		var workers sync.WaitGroup
		for i := first; i < min(first+maxConcurrentDeployments, len(servers)); i++ {
			workers.Go(func() {
				results[i], failures[i] = submitDeployment(ctx, client, service, servers[i], wait, options)
			})
		}
		workers.Wait()
	}
	return results, errors.Join(failures...)
}

func submitDeployment(ctx context.Context, client *deployment.Client, service deployment.Service, target deploymentTarget, wait bool, options []bam.WriteOption) (deploymentResult, error) {
	result := target.result("not_started")
	if err := ctx.Err(); err != nil {
		return result, err
	}
	task, err := client.ForServer(target.ServerID).Full(ctx, service, options...)
	result.TaskID, result.State, result.Message = task.ID, string(task.State), task.Message
	if err != nil {
		result.State = operationState(err)
		result.WorkflowID = workflowID(err)
		if apiErr, ok := errors.AsType[*bam.APIError](err); ok {
			result.HTTPStatus = apiErr.StatusCode
		}
		return result, err
	}
	err = checkDeploymentSubmission(&result, wait)
	return result, err
}

func checkDeploymentSubmission(result *deploymentResult, wait bool) error {
	if result.TaskID > 0 {
		switch deployment.State(result.State) { //nolint:exhaustive // Other states require verification.
		case deployment.StateCompleted, deployment.StateCompletedWithWarnings, deployment.StateQueued,
			deployment.StatePending, deployment.StateRunning, deployment.StateCancelling:
			return nil
		case deployment.StateFailed, deployment.StateCancelled:
			return fmt.Errorf("部署任务 %d %s", result.TaskID, deploymentState(result.State))
		}
		if wait {
			return nil
		}
	}
	result.State = "unconfirmed"
	return errors.New("BAM 未返回可确认的部署任务状态")
}

func (api *session) checkReferences(ctx context.Context) error {
	d := api.settings.DNS
	if len(d.PrimaryInterfaces) > 0 {
		resolvers, err := api.resolverInterfaces(ctx)
		if err != nil {
			return err
		}
		for _, id := range d.PrimaryInterfaces {
			if !slices.ContainsFunc(resolvers, func(entry deployment.Interface) bool { return entry.ID == id }) {
				return errors.New("所配主接口不在托管的 DNS 解析接口列表中")
			}
		}
	}
	for _, p := range d.ForwardProfiles {
		for _, id := range append([]int64{p.Primary}, p.Secondaries...) {
			if _, err := api.interfaceByID(ctx, id); err != nil {
				return err
			}
		}
	}
	if d.ResponsePolicyID > 0 {
		if _, err := api.policy(ctx, d.ResponsePolicyID); err != nil {
			return err
		}
	}
	for _, id := range api.settings.IPAM.ProtectedNetworkIDs {
		network, err := ipam.New(api.client).GlobalNetworks().Get(ctx, id)
		if err != nil {
			return err
		}
		if network.ID != id || network.Configuration.ID != api.settings.BAM.ConfigurationID {
			return errors.New("受保护网段不属于配置指定的 BAM Configuration")
		}
	}
	return nil
}

func (api *session) policy(ctx context.Context, id int64) (responsepolicy.Items, error) {
	client := responsepolicy.New(api.client)
	policy, err := client.GlobalPolicies().Get(ctx, id)
	if err != nil {
		return responsepolicy.Items{}, err
	}
	if policy.ID != id || policy.Configuration.ID != api.settings.BAM.ConfigurationID {
		return responsepolicy.Items{}, errors.New("响应策略不属于配置指定的 BAM Configuration")
	}
	if policy.Action != responsepolicy.Blocklist && policy.Action != responsepolicy.Blackhole {
		return responsepolicy.Items{}, errors.New("黑名单需要 BLOCKLIST 或 BLACKHOLE 响应策略")
	}
	return client.Items(id), nil
}
