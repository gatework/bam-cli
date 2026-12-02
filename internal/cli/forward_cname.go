package cli

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"sync"
	"time"

	wire "github.com/miekg/dns"
	"github.com/spf13/cobra"

	"github.com/gatework/bam/deployment"
)

const maxForwardNames = 64

type cnameLookup func(context.Context, string) ([]string, error)

func (api *session) globalCNAMELookup(ctx context.Context) (cnameLookup, error) {
	profile, ok := api.settings.DNS.ForwardProfiles["global"]
	if !ok {
		return nil, invalid("请配置 dns.forward_profiles.global")
	}
	var resolvers []string
	for _, id := range append([]int64{profile.Primary}, profile.Secondaries...) {
		iface, err := api.interfaceByID(ctx, id)
		if err != nil {
			return nil, err
		}
		address := forwardDNSAddress(iface)
		if !address.IsValid() {
			return nil, fmt.Errorf("国际转发接口 %d 缺少 DNS 服务地址", id)
		}
		endpoint := netip.AddrPortFrom(address, 53).String()
		if !slices.Contains(resolvers, endpoint) {
			resolvers = append(resolvers, endpoint)
		}
	}
	return func(ctx context.Context, name string) ([]string, error) {
		return lookupCNAMEAcrossResolvers(ctx, name, resolvers, resolveCNAME)
	}, nil
}

func lookupCNAMEAcrossResolvers(ctx context.Context, name string, resolvers []string,
	query func(context.Context, string, string) ([]string, error),
) ([]string, error) {
	var targets []string
	var failures []error
	succeeded := false
	for _, resolver := range resolvers {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		values, err := query(ctx, name, resolver)
		if err != nil {
			failures = append(failures, fmt.Errorf("国际 DNS %s：%w", resolver, err))
			continue
		}
		succeeded = true
		targets = append(targets, values...)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !succeeded {
		return nil, fmt.Errorf("查询 %s 的 CNAME 失败：%w", name, errors.Join(failures...))
	}
	slices.Sort(targets)
	return slices.Compact(targets), nil
}

func resolveCNAME(ctx context.Context, name, resolver string) ([]string, error) {
	request := new(wire.Msg).SetQuestion(wire.Fqdn(name), wire.TypeCNAME)
	udp := wire.Client{Timeout: 3 * time.Second}
	response, _, err := udp.ExchangeContext(ctx, request, resolver)
	if err != nil {
		return nil, err
	}
	if response.Truncated {
		tcp := wire.Client{Net: "tcp", Timeout: 3 * time.Second}
		response, _, err = tcp.ExchangeContext(ctx, request, resolver)
		if err != nil {
			return nil, err
		}
	}
	if response.Truncated || response.Rcode != wire.RcodeSuccess {
		return nil, fmt.Errorf("DNS 响应状态 %s", wire.RcodeToString[response.Rcode])
	}
	var targets []string
	for _, answer := range response.Answer {
		alias, ok := answer.(*wire.CNAME)
		if !ok || !sameName(alias.Hdr.Name, name) || alias.Hdr.Class != wire.ClassINET {
			continue
		}
		target, err := domain(alias.Target, false)
		if err != nil {
			return nil, fmt.Errorf("CNAME 目标域名无效：%w", err)
		}
		targets = append(targets, target)
	}
	return targets, nil
}

func expandForwardCNAME(ctx context.Context, roots []domainTask, lookup cnameLookup) ([]domainTask, error) {
	tasks := slices.Clone(roots)
	seen := make(map[string]bool, len(tasks))
	graph := make(map[string][]string, len(tasks))
	for i := range tasks {
		name, err := domain(tasks[i].Name, false)
		if err != nil {
			return nil, err
		}
		tasks[i].Name = name
		seen[name] = true
	}
	for first := 0; first < len(tasks); {
		if len(tasks) > maxForwardNames {
			return nil, fmt.Errorf("CNAME 追踪超过 %d 个域名", maxForwardNames)
		}
		last := min(first+5, len(tasks))
		edges, err := lookupCNAMEBatch(ctx, tasks[first:last], lookup)
		if err != nil {
			return nil, err
		}
		for i, targets := range edges {
			if len(targets) == 0 {
				continue
			}
			parent := tasks[first+i]
			graph[parent.Name] = targets
			for _, target := range targets {
				if !seen[target] {
					seen[target] = true
					child := parent
					child.Name, child.CNAMEFrom, child.Force = target, parent.Name, false
					tasks = append(tasks, child)
				}
			}
		}
		first = last
	}
	if cycle := findCNAMECycle(tasks, graph); cycle != "" {
		return nil, fmt.Errorf("CNAME 链存在循环，涉及 %s", cycle)
	}
	for i := range tasks {
		tasks[i].CNAMEGroup = len(graph) != 0
	}
	return tasks, nil
}

func lookupCNAMEBatch(ctx context.Context, tasks []domainTask, lookup cnameLookup) ([][]string, error) {
	edges := make([][]string, len(tasks))
	failures := make([]error, len(tasks))
	var workers sync.WaitGroup
	for i, task := range tasks {
		workers.Go(func() {
			edges[i], failures[i] = lookup(ctx, task.Name)
		})
	}
	workers.Wait()
	return edges, errors.Join(failures...)
}

func findCNAMECycle(tasks []domainTask, graph map[string][]string) string {
	state := make(map[string]uint8, len(graph))
	var visit func(string) bool
	visit = func(name string) bool {
		switch state[name] {
		case 1:
			return true
		case 2:
			return false
		}
		state[name] = 1
		if slices.ContainsFunc(graph[name], visit) {
			return true
		}
		state[name] = 2
		return false
	}
	for _, task := range tasks {
		if visit(task.Name) {
			return task.Name
		}
	}
	return ""
}

func discoverForwardTasks(cmd *cobra.Command, connection *commandSession, tasks []domainTask) ([]domainTask, error) {
	var expanded []domainTask
	err := connection.run(cmd.Context(), func(api *session) error {
		ctx, cancel := context.WithTimeout(cmd.Context(), 20*time.Second)
		defer cancel()
		lookup, err := api.globalCNAMELookup(ctx)
		if err != nil {
			return err
		}
		expanded, err = expandForwardCNAME(ctx, tasks, lookup)
		return err
	})
	return expanded, err
}

func expandManifestForwards(cmd *cobra.Command, o *options, connection *commandSession, tasks []domainTask) []domainTask {
	var expanded []domainTask
	for _, task := range tasks {
		if task.invalid != nil || task.Action != "forward" || task.Profile != "global" ||
			(task.FollowCNAME != nil && !*task.FollowCNAME) {
			expanded = append(expanded, task)
			continue
		}
		if _, err := domain(task.Name, false); err != nil {
			task.invalid = err
		} else {
			rows, err := discoverForwardTasks(cmd, connection, []domainTask{task})
			if err == nil {
				err = preflightCNAMEGroup(o, rows, func(task domainTask, opts *options) error { return runDomainTask(cmd, connection, task, opts) })
			}
			if err == nil {
				expanded = append(expanded, rows...)
				continue
			}
			task.invalid = err
		}
		expanded = append(expanded, task)
	}
	return expanded
}

func preflightCNAMEGroup(o *options, tasks []domainTask, run func(domainTask, *options) error) error {
	if o.dryRun || len(tasks) == 0 || !tasks[0].CNAMEGroup {
		return nil
	}
	preview := *o
	preview.dryRun = true
	preview.capture = func(any) {}
	for _, task := range tasks {
		if err := run(task, &preview); err != nil {
			return fmt.Errorf("CNAME 域名 %s 的变更预检失败：%w", task.Name, err)
		}
	}
	return nil
}

func forwardDNSAddress(iface deployment.Interface) netip.Addr {
	var address netip.Addr
	for _, candidate := range []netip.Addr{iface.PrimaryAddress, iface.ServicesIPv4Address, iface.ServicesIPv6Address, iface.ManagementAddress} {
		if candidate.IsValid() && !candidate.IsUnspecified() {
			address = candidate
			break
		}
	}
	return address
}
