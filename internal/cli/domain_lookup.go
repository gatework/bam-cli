package cli

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/spf13/cobra"

	"github.com/gatework/bam"
	"github.com/gatework/bam/dns"
)

type domainLookup struct {
	zoneForwarding         bool
	recordRows             []recordRow
	Name                   string             `json:"name"`
	Kind                   string             `json:"configuration,omitempty"`
	ViewName               string             `json:"view_name,omitempty"`
	ViewID                 int64              `json:"view_id,omitempty"`
	Zone                   string             `json:"zone,omitempty"`
	ZoneID                 int64              `json:"zone_id,omitempty"`
	ForwardingOptions      []forwardingOption `json:"forwarding_options,omitempty"`
	ZoneDeploymentDisabled bool               `json:"zone_deployment_disabled,omitempty"`
	Forwarders             []netip.Addr       `json:"forwarders,omitempty"`
	Records                []domainRecord     `json:"records,omitempty"`
	Error                  string             `json:"error,omitempty"`
	ClientMatches          []clientMatch      `json:"client_matches,omitempty"`
	ClientMatchError       string             `json:"client_match_error,omitempty"`
}

type zoneKey struct {
	view int64
	name string
}

type recordRead struct {
	rows []recordRow
	errs []error
}

type zoneRecords struct {
	names         []string
	owners        map[string]recordRead
	forwarding    forwardingSummary
	forwardingErr error
}

type domainQuery struct {
	api     *session
	zones   map[zoneKey][]dns.Zone
	records map[int64]*zoneRecords
	options map[forwardingScope]optionRead
}

type domainRecord struct {
	ID    int64  `json:"id"`
	Kind  string `json:"type"`
	Value string `json:"value"`
	TTL   *int64 `json:"ttl"`
}

func (o *options) lookupDomains(cmd *cobra.Command, api *session, views []int64, names []string) error {
	ctx := cmd.Context()
	results := queryDomainViews(ctx, api, names, views)
	var report strings.Builder
	var failures []error
	for i, name := range names {
		rows := results[i*len(views) : (i+1)*len(views)]
		for _, row := range rows {
			if row.Error != "" || row.ClientMatchError != "" {
				failures = append(failures, fmt.Errorf("域名 %s 的查询未全部完成", consoleText(name)))
				break
			}
		}
		if !o.json {
			o.appendDomainViews(&report, rows)
		}
	}
	failure := errors.Join(append(failures, ctx.Err())...)
	if !o.json && o.observe != nil {
		if o.recordLookupJSON {
			o.observe(results[0].recordRows)
		} else {
			o.observe(results)
		}
	}
	if o.json {
		if o.recordLookupJSON {
			row := results[0]
			// The legacy record array has no fields for lookup diagnostics.
			for _, message := range []string{row.Error, row.ClientMatchError} {
				if message != "" {
					failure = errors.Join(failure, errors.New(message))
				}
			}
			return errors.Join(emit(cmd, o, row.recordRows), failure)
		}
		return errors.Join(emit(cmd, o, results), failure)
	}
	return errors.Join(writeReport(cmd.OutOrStdout(), &report), failure)
}

func queryDomainViews(ctx context.Context, api *session, names []string, views []int64) []domainLookup {
	const maxConcurrentViews = 5
	results := make([]domainLookup, len(names)*len(views))
	for first := 0; first < len(views); first += maxConcurrentViews {
		var workers sync.WaitGroup
		for i := first; i < min(first+maxConcurrentViews, len(views)); i++ {
			workers.Go(func() {
				viewID := views[i]
				view, viewErr := api.viewByID(ctx, viewID)
				query := domainQuery{api: api, zones: map[zoneKey][]dns.Zone{}, records: map[int64]*zoneRecords{}, options: map[forwardingScope]optionRead{}}
				var located []locatedDomain
				var matches []clientMatch
				var matchErr error
				if viewErr == nil {
					matches, matchErr = query.viewClientMatches(ctx, viewID)
					located = query.locateDomains(ctx, viewID, names)
				}
				for n, name := range names {
					row := domainLookup{Name: name}
					err := viewErr
					if err == nil {
						row, err = query.lookupDomain(ctx, viewID, located[n], len(views) > 1)
					}
					row.ViewID, row.ViewName, row.ClientMatches = viewID, view.Name, matches
					if matchErr != nil {
						row.ClientMatchError = displayError(matchErr)
					}
					if err != nil {
						row.Error = displayError(err)
					}
					results[n*len(views)+i] = row
				}
			})
		}
		workers.Wait()
	}
	return results
}

func (o *options) appendDomainViews(report *strings.Builder, rows []domainLookup) {
	type viewGroup struct {
		text  string
		views []string
		rows  []domainLookup
	}
	var groups []viewGroup
	preferDirect := !o.detail && !o.clientMatches && slices.ContainsFunc(rows, domainLookup.hasDirectConfiguration)
	positions := make(map[string]int, len(rows))
	for _, row := range rows {
		if preferDirect && !row.hasDirectConfiguration() && row.Error == "" && row.ClientMatchError == "" {
			continue
		}
		var rendered strings.Builder
		row.appendReport(&rendered, o.detail)
		text := rendered.String()
		label := row.viewLabel()
		if !o.clientMatches && len(row.ClientMatches) > 0 {
			label += "［客户端匹配］"
		}
		if i, found := positions[text]; found && !o.detail {
			groups[i].views = append(groups[i].views, label)
			groups[i].rows = append(groups[i].rows, row)
		} else {
			positions[text] = len(groups)
			groups = append(groups, viewGroup{text: text, views: []string{label}, rows: []domainLookup{row}})
		}
	}
	for _, group := range groups {
		if report.Len() != 0 {
			report.WriteByte('\n')
		}
		title, body, _ := strings.Cut(group.text, "\n")
		fmt.Fprintf(report, "%s\n  视图  %s\n%s", title, strings.Join(group.views, "、"), body)
		for _, row := range group.rows {
			row.appendClientMatches(report, o.clientMatches)
		}
	}
}

func (r domainLookup) hasDirectConfiguration() bool {
	if len(r.Records) > 0 {
		return true
	}
	if r.ZoneID == 0 || !sameName(r.Name, r.Zone) {
		return false
	}
	return r.zoneForwarding || slices.ContainsFunc(r.ForwardingOptions, func(option forwardingOption) bool {
		return option.Source == (forwardingScope{Kind: "zones", ID: r.ZoneID})
	})
}

func (r domainLookup) viewLabel() string {
	return dnsViewLabel(r.ViewID, r.ViewName)
}

func dnsViewLabel(view int64, name string) string {
	id := strconv.FormatInt(view, 10)
	if strings.TrimSpace(name) == "" {
		return "ID " + id
	}
	return fmt.Sprintf("%s（ID %s）", consoleText(name), id)
}

type locatedDomain struct {
	name string
	zone dns.Zone
	err  error
}

// Resolve ownership first so parent-zone reads only include names served by that zone.
func (q *domainQuery) locateDomains(ctx context.Context, view int64, names []string) []locatedDomain {
	located := make([]locatedDomain, len(names))
	for i, raw := range names {
		name := strings.ToLower(strings.TrimSuffix(raw, "."))
		zone, err := q.containingZone(ctx, view, name)
		located[i] = locatedDomain{name: name, zone: zone, err: err}
		if err != nil {
			continue
		}
		if q.records[zone.ID] == nil {
			q.records[zone.ID] = &zoneRecords{}
		}
		q.records[zone.ID].names = append(q.records[zone.ID].names, name)
	}
	return located
}

func (q *domainQuery) lookupDomain(ctx context.Context, view int64, located locatedDomain, allowMissing bool) (domainLookup, error) {
	owner, zone, err := located.name, located.zone, located.err
	result := domainLookup{Name: owner}
	if errors.Is(err, bam.ErrNotFound) {
		result.Kind = "未找到该域名的配置"
		result, optionErr := q.withForwardingOptions(ctx, result, zone, view)
		if optionErr != nil || allowMissing || len(result.ForwardingOptions) > 0 {
			return result, optionErr
		}
		return result, err
	}
	if err != nil {
		return result, err
	}
	data := q.records[zone.ID]
	if data.owners == nil {
		data.owners = q.lookupZoneRecords(ctx, zone, data.names)
		data.forwarding, data.forwardingErr = q.api.zoneForwarding(ctx, zone)
	}
	read := data.owners[owner]
	result, err = q.api.readDomainRecords(ctx, zone, owner, read.rows, data.forwarding, data.forwardingErr)
	if len(read.errs) > 0 {
		result.Kind = "记录未查全"
		return result, errors.Join(errors.Join(read.errs...), err)
	}
	if err != nil || data.forwarding.configured || len(result.Records) > 0 {
		return result, err
	}
	return q.withForwardingOptions(ctx, result, zone, view)
}

func (q *domainQuery) withForwardingOptions(ctx context.Context, result domainLookup, zone dns.Zone, view int64) (domainLookup, error) {
	options, err := q.lookupForwardingOptions(ctx, zone, view)
	if err != nil {
		result.Kind = "无直接记录 · 继承配置未查全"
		return result, err
	}
	if len(options) > 0 {
		result.Kind = "无直接记录 · 继承转发选项"
		if options[0].Source == (forwardingScope{Kind: "zones", ID: zone.ID}) {
			result.Kind = "无直接记录 · 区域转发选项"
		}
		result.ForwardingOptions = options
		result.ZoneDeploymentDisabled = zone.ID != 0 && !zone.DeploymentEnabled
	}
	return result, nil
}

func (q *domainQuery) lookupZoneRecords(ctx context.Context, zone dns.Zone, names []string) map[string]recordRead {
	owners := make(map[string]recordRead, len(names))
	records := bam.ChildCollection[zoneRecordDocument](q.api.client, "zones", zone.ID, "resourceRecords")
	slices.Sort(names)
	for names := range slices.Chunk(slices.Compact(names), 8) {
		filters := make([]bam.Filter, 0, len(names))
		for _, name := range names {
			filters = append(filters, bam.Match("absoluteName", name))
		}
		for record, err := range records.All(ctx, bam.ListOptions{Where: bam.Or(filters...)}) {
			if err != nil {
				for _, name := range names {
					read := owners[name]
					read.errs = append(read.errs, err)
					owners[name] = read
				}
				break
			}
			name := strings.ToLower(strings.TrimSuffix(record.AbsoluteName, "."))
			if !slices.Contains(names, name) {
				continue
			}
			read := owners[name]
			if err := record.checkZone(q.api, zone); err != nil {
				read.errs = append(read.errs, err)
			} else {
				read.rows = append(read.rows, recordRow{Record: record.Record, Details: record.Details})
			}
			owners[name] = read
		}
	}
	return owners
}

func (q *domainQuery) containingZone(ctx context.Context, view int64, name string) (dns.Zone, error) {
	var keys []zoneKey
	for suffix := name; suffix != ""; {
		key := zoneKey{view: view, name: suffix}
		matches, cached := q.zones[key]
		if len(matches) > 0 {
			break
		}
		if !cached {
			keys = append(keys, key)
		}
		_, suffix, _ = strings.Cut(suffix, ".")
	}
	for batch := range slices.Chunk(keys, 8) {
		if err := q.loadZoneCandidates(ctx, view, batch); err != nil {
			return dns.Zone{}, err
		}
		if slices.ContainsFunc(batch, func(key zoneKey) bool { return len(q.zones[key]) > 0 }) {
			break
		}
	}
	return findContainingZone(name, func(suffix string) (dns.Zone, error) {
		return identify(q.zones[zoneKey{view: view, name: suffix}], func(dns.Zone) bool { return true })
	})
}

func (q *domainQuery) loadZoneCandidates(ctx context.Context, view int64, keys []zoneKey) error {
	filters := make([]bam.Filter, 0, len(keys))
	matches := make(map[zoneKey][]dns.Zone, len(keys))
	for _, key := range keys {
		filters = append(filters, bam.Match("absoluteName", key.name))
		matches[key] = nil
	}
	options := bam.ListOptions{Where: bam.And(bam.MatchID("view.id", view), bam.Or(filters...))}
	for zone, err := range bam.NewCollection[dns.Zone](q.api.client, "zones").All(ctx, options) {
		if err != nil {
			return err
		}
		key := zoneKey{view: zone.View.ID, name: strings.ToLower(strings.TrimSuffix(zone.AbsoluteName, "."))}
		if _, selected := matches[key]; selected && zone.ID > 0 && zone.Type == "Zone" {
			matches[key] = append(matches[key], zone)
		}
	}
	maps.Copy(q.zones, matches)
	return nil
}

func (api *session) readDomain(ctx context.Context, zone dns.Zone, name string, rows []recordRow) (domainLookup, error) {
	forwarding, err := api.zoneForwarding(ctx, zone)
	return api.readDomainRecords(ctx, zone, name, rows, forwarding, err)
}

func (api *session) readDomainRecords(ctx context.Context, zone dns.Zone, name string, rows []recordRow, forwarding forwardingSummary, err error) (domainLookup, error) {
	result := domainLookup{
		Name: name, zoneForwarding: forwarding.configured, recordRows: rows, Kind: domainKind(forwarding, api.settings.DNS.ForwarderGroups, len(rows) > 0, err),
		ViewID: zone.View.ID, Zone: zone.AbsoluteName, ZoneID: zone.ID, Forwarders: forwarding.addresses,
	}
	if err != nil {
		err = fmt.Errorf("读取转发配置失败：%w", err)
	}
	for i := range result.recordRows {
		row := &result.recordRows[i]
		var value, kind string
		if host, ok := row.Details.(*dns.HostDetails); ok {
			addresses, addressErr := api.lookupHostAddresses(ctx, row.ID, host.Addresses)
			row.Addresses = addresses
			value, kind = recordAddresses(addresses), "Host"
			if addressErr != nil {
				err = errors.Join(err, fmt.Errorf("读取记录 %d 的关联地址失败：%w", row.ID, addressErr))
			}
		} else {
			value, kind = recordValue(row.Record)
		}
		result.Records = append(result.Records, domainRecord{ID: row.ID, Kind: kind, Value: value, TTL: row.TTL})
	}
	return result, err
}

func (api *session) lookupHostAddresses(ctx context.Context, id int64, embedded []dns.Address) ([]dns.Address, error) {
	var addresses []dns.Address
	for address, err := range dns.New(api.client).Addresses(id).All(ctx, bam.ListOptions{}) {
		if err != nil {
			if len(addresses) == 0 {
				return embedded, err
			}
			return addresses, err
		}
		addresses = append(addresses, address)
	}
	return addresses, nil
}

func (r domainLookup) appendReport(report *strings.Builder, detail bool) {
	kind := r.Kind
	if kind == "" {
		kind = "查询未完成"
	}
	fmt.Fprintf(report, "%s · %s\n", consoleText(r.Name), kind)
	if detail && r.ZoneID != 0 {
		label := fmt.Sprintf("  区域  %s（ID %d）", consoleText(r.Zone), r.ZoneID)
		if r.ZoneDeploymentDisabled {
			label += " · 未启用部署"
		}
		fmt.Fprintln(report, label)
	} else if len(r.Forwarders) > 0 && !sameName(r.Name, r.Zone) {
		fmt.Fprintf(report, "  转发区域    %s\n", consoleText(r.Zone))
	}
	if r.ZoneDeploymentDisabled && !detail {
		fmt.Fprintf(report, "  所属区域  %s（未启用部署）\n", consoleText(r.Zone))
	}
	r.appendForwardingOptions(report)
	forwardingSummary{addresses: r.Forwarders}.appendAddresses(report)
	for _, record := range r.Records {
		fmt.Fprintf(report, "  %s  %s\n", record.Kind, record.Value)
		if detail {
			appendRecordMetadata(report, record.ID, record.TTL)
		}
	}
	if r.Error != "" {
		fmt.Fprintln(report, "  "+strings.ReplaceAll(r.Error, "\n", "\n  "))
	}
}
