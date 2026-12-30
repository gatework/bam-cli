package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/gatework/bam-cli/internal/config"
	"github.com/gatework/bam-cli/registration"
	"github.com/gatework/netops/v2/assess"
	"github.com/gatework/netops/v2/bootstrap"
	op "github.com/gatework/netops/v2/operator"
	"github.com/gatework/netops/v2/patrol"
	"github.com/gatework/netops/v2/term"
)

// One record set in one declared view. Only types preserved by the public
// registration projection can be compared with an expected value.
type dnsWatch struct {
	Name     string   `yaml:"name"`
	Domain   string   `yaml:"domain"`
	View     int64    `yaml:"view"`
	Type     string   `yaml:"type"`
	Expected []string `yaml:"expected"`
	Severity string   `yaml:"severity"`
}

func (t *dnsWatch) normalize() error {
	name, err := domain(t.Domain, true)
	t.Severity = cmp.Or(t.Severity, "high")
	_, sevErr := assess.ParseSeverity(t.Severity)
	if err != nil || sevErr != nil || t.View <= 0 || len(t.Expected) == 0 || len(t.Expected) > 128 || strings.TrimSpace(t.Name) == "" || len(t.Name) > 128 || term.SingleLine(t.Name) != t.Name {
		return bootstrap.FieldError("bam.patrol.targets")
	}
	t.Domain = name
	t.Type = strings.ToUpper(cmp.Or(t.Type, "A"))
	for i, s := range t.Expected {
		value, ok := dnsValue(t.Type, s)
		if !ok {
			return bootstrap.FieldError("bam.patrol.expected")
		}
		t.Expected[i] = value
	}
	slices.Sort(t.Expected)
	t.Expected = slices.Compact(t.Expected)
	if t.Type == "CNAME" && len(t.Expected) != 1 {
		return bootstrap.FieldError("bam.patrol.expected")
	}
	return nil
}

func dnsValue(kind, value string) (string, bool) {
	if kind == "CNAME" {
		n, err := domain(value, true)
		return n, err == nil
	}
	ip, err := netip.ParseAddr(value)
	if err != nil || ip.Zone() != "" || ip.Is4In6() {
		return "", false
	}
	return ip.String(), kind == "A" && ip.Is4() || kind == "AAAA" && ip.Is6()
}

// The registration key includes even default flag values. Construct it from
// the actual command definition to stay in sync with DNS lookup.
func (t *dnsWatch) scope(s config.Settings) (registration.QueryScope, error) {
	cmd := &cobra.Command{}
	(&options{}).lookupFlags(cmd)
	selected := map[string]string{}
	for name := range strings.FieldsSeq(dnsLookupRoute().Flags) {
		if flag := cmd.Flag(name); flag != nil {
			selected[name] = flag.DefValue
		}
	}
	selected["view"] = strconv.FormatInt(t.View, 10)
	return savedScope(s, []string{t.Domain}, "dns.lookup", selected)
}

func (t *dnsWatch) hostValues(value string) ([]string, bool) {
	if t.Type == "CNAME" {
		return nil, true
	}
	var ips []string
	for ip := range strings.SplitSeq(value, "、") {
		addr, err := netip.ParseAddr(ip)
		if err != nil || addr.Is4In6() || addr.Zone() != "" {
			return nil, false
		}
		if (t.Type == "A") == addr.Is4() {
			ips = append(ips, addr.String())
		}
	}
	return ips, true
}

func (t *dnsWatch) values(data json.RawMessage) ([]string, bool) {
	var rows []domainLookup
	if json.Unmarshal(data, &rows) != nil || len(rows) != 1 || rows[0].ViewID != t.View || !sameName(rows[0].Name, t.Domain) {
		return nil, false
	}
	if rows[0].Error != "" || rows[0].ClientMatchError != "" || strings.Contains(rows[0].Kind, "未查全") {
		return nil, false
	}
	// No owner row is different from an explicitly observed empty record set.
	var values []string
	for _, record := range rows[0].Records {
		kind := strings.ToUpper(record.Kind)
		if kind == "HOST" || kind == "HOSTRECORD" {
			hosts, ok := t.hostValues(record.Value)
			if !ok {
				return nil, false
			}
			values = append(values, hosts...)
			continue
		}
		if kind == "" {
			return nil, false
		}
		if kind != t.Type && !(kind == "ALIASRECORD" && t.Type == "CNAME") {
			continue
		}
		value, ok := dnsValue(t.Type, record.Value)
		if !ok {
			return nil, false
		}
		values = append(values, value)
	}
	slices.Sort(values)
	return slices.Compact(values), true
}

func (t *dnsWatch) inspect(shots []registration.QuerySnapshot, now time.Time, ttl time.Duration) patrol.Item {
	item := patrol.Item{Subject: t.Name, Rule: "dns." + strings.ToLower(t.Type), Status: "unknown", Severity: t.Severity, Change: "incomparable", Summary: "缺少同视图、同查询的完整 DNS 记录快照", Next: "bam.dns.lookup"}
	if len(shots) == 0 {
		return item
	}
	newest := shots[0]
	item.Evidence = []string{newest.ID}
	if newest.At.IsZero() || newest.At.After(now) || now.Sub(newest.At) > ttl {
		item.Summary = "最近完整查询已过期或观测时钟异常"
		return item
	}
	values, ok := t.values(newest.Data)
	if !ok {
		return item
	}
	right := slices.Equal(values, t.Expected)
	if right {
		item.Status = "pass"
		item.Summary = "最近完整查询符合该视图预期"
	} else {
		item.Status = "fail"
		item.Summary = "最近完整查询的记录集与该视图预期不符"
		item.Impact = 1
		item.Unit = "个视图记录集"
	}
	if len(shots) < 2 || !newest.At.After(shots[1].At) || shots[1].At.IsZero() {
		return item
	}
	old, ok := t.values(shots[1].Data)
	if !ok {
		return item
	}
	item.Evidence = []string{shots[1].ID, newest.ID}
	switch left := slices.Equal(old, t.Expected); {
	case left && right:
		item.Change = "unchanged"
	case left:
		item.Change = "new"
	case right:
		item.Change = "resolved"
	default:
		item.Change = "persistent"
		if !slices.Equal(values, old) {
			item.Summary = "记录集已变化，仍与该视图预期不符"
		}
	}
	return item
}

func prepareDNS(watches []dnsWatch, assistant bool) error {
	type target struct {
		domain, kind string
		view         int64
	}
	seen := map[target]bool{}
	for i := range watches {
		watch := &watches[i]
		if err := watch.normalize(); err != nil {
			return err
		}
		key := target{watch.Domain, watch.Type, watch.View}
		if seen[key] {
			return bootstrap.FieldError("bam.patrol.targets")
		}
		seen[key] = true
		if assistant {
			watch.Name = fmt.Sprintf("DNS-%d", i+1)
		}
	}
	return nil
}

// ReadPatrol checks only successful local observations. A failed live query
// leaves no observation, so a matching snapshot cannot certify current health.
func ReadPatrol(ctx context.Context, q patrol.Query) (patrol.Report, error) {
	out := patrol.Report{Module: "bam", Source: "saved_dns_queries", Gaps: []string{"latest_attempt_unknown"}}
	if op.DeviceAuthorization(ctx) != nil {
		return out, op.ErrDenied
	}
	watches, err := patrol.LoadTargets[dnsWatch](ctx, q)
	if err != nil {
		return out, err
	}
	if err := prepareDNS(watches, q.Assistant); err != nil {
		return out, err
	}
	var path string
	if q.Layout.Managed() {
		path = q.Layout.Paths(q.Environment).ConfigFile()
	}
	settings, _, err := config.LoadEnvironment(ctx, path, q.Environment)
	if errors.Is(err, fs.ErrNotExist) || err == nil && (settings.BAM.URL == "" || settings.BAM.ConfigurationID <= 0) {
		out.Gaps = append(out.Gaps, "bam_settings_missing")
		return out, nil
	}
	if err != nil {
		return out, bootstrap.FieldError("bam.settings")
	}
	r := registration.Reader{Path: q.Path, Environment: q.Environment}
	if len(watches) == 0 {
		out.Gaps = append(out.Gaps, "targets_not_configured")
		if q.After != "" {
			out.Gaps = append(out.Gaps, "snapshot_unavailable")
			return out, nil
		}
		scope, err := savedScope(settings, nil, "dns.lookup", nil)
		if err != nil {
			return out, err
		}
		out.ObservedAt, err = r.LatestQueryTime(ctx, scope)
		if errors.Is(err, registration.ErrNoSnapshot) {
			out.Gaps = append(out.Gaps, "dns_not_observed")
			return out, nil
		}
		return out, err
	}
	return inspectDNS(ctx, q, settings, r, watches, out)
}

func inspectDNS(ctx context.Context, q patrol.Query, settings config.Settings, r registration.Reader, watches []dnsWatch, out patrol.Report) (patrol.Report, error) {
	ttl := bootstrap.DefaultRuntimeTTL
	if q.Profile != nil && q.Profile.RuntimeTTL > 0 {
		ttl = q.Profile.RuntimeTTL
	}
	partial := false
	for _, watch := range watches {
		scope, err := watch.scope(settings)
		if err != nil {
			return out, err
		}
		shots, err := r.QuerySnapshots(ctx, scope, q.Before, q.After)
		if err != nil && !errors.Is(err, registration.ErrNoSnapshot) {
			return out, err
		}
		if len(shots) == 0 && q.After != "" {
			continue
		}
		item := watch.inspect(shots, q.Now, ttl)
		if item.Change == "incomparable" && (q.After != "" || item.Status == "unknown") {
			partial = true
		} else if item.Change != "incomparable" {
			out.Comparable = true
		}
		if len(shots) > 0 && (out.ObservedAt.IsZero() || shots[0].At.Before(out.ObservedAt)) {
			out.ObservedAt = shots[0].At
		}
		if len(watches) == 1 && len(shots) > 0 {
			out.After = shots[0].ID
		}
		out.Items = append(out.Items, item)
	}
	out.Checked = len(out.Items)
	if out.Checked == 0 {
		out.Comparable = false
		out.Gaps = append(out.Gaps, "snapshot_unavailable")
	} else if q.After != "" {
		out.Before = q.Before
		out.After = q.After
	}
	if partial || (q.After != "" && !out.Comparable) {
		out.Gaps = append(out.Gaps, "query_history_incomplete")
	}
	return out, nil
}
