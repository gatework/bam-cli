package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/gatework/bam"
	"github.com/gatework/bam/dns"
	"github.com/gatework/netops/bootstrap"
	"github.com/gatework/netops/device"
	"github.com/gatework/netops/evidence"
	"github.com/gatework/netops/inventory"
)

// A staged edit updates one existing object. A separate deployment would apply
// every pending change for the service, so it cannot be part of this approval.
type objectEdit struct {
	Object string `json:"object"`
	ID     int64  `json:"object_id"`
	Scope  string `json:"scope"`
	View   int64  `json:"view,omitempty"`
	Value  string `json:"value"`
}

type stagedPlan struct {
	Edit              objectEdit         `json:"edit"`
	Environment       string             `json:"environment"`
	Endpoint          string             `json:"endpoint"`
	Configuration     int64              `json:"configuration"`
	Parent            int64              `json:"parent_id"`
	Field             string             `json:"field"`
	Before            json.RawMessage    `json:"before"`
	After             json.RawMessage    `json:"after"`
	Baseline          evidence.Digest    `json:"baseline"`
	Expected          evidence.Digest    `json:"expected"`
	Version           string             `json:"entity_tag"`
	ServiceDeployment string             `json:"service_deployment"`
	Targets           []deploymentTarget `json:"server_scope"`
	Devices           []device.Device    `json:"inventory_targets"`
}

func (p *stagedPlan) currentDevices(ctx context.Context, profile *bootstrap.Environment) ([]device.Device, error) {
	if profile == nil || profile.Name != p.Environment {
		return nil, errors.New("bam: inventory environment changed")
	}
	inv, err := inventory.ReadFile(ctx, profile.Inventory)
	if err != nil {
		return nil, err
	}
	u, err := url.Parse(p.Endpoint)
	if err != nil || u.User != nil || u.Scheme != "https" || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("bam: invalid managed endpoint")
	}
	var ds []device.Device
	for _, s := range append([]deploymentTarget{{ServerIP: u.Hostname()}}, p.Targets...) {
		ip, err := netip.ParseAddr(s.ServerIP)
		if err != nil {
			return nil, errors.New("bam: target needs a fixed inventory address")
		}
		d, ok := inv.ByAddr(ip.Unmap())
		if !ok {
			return nil, errors.New("bam: managed server outside inventory")
		}
		ds = append(ds, d)
	}
	if p.Devices != nil && !reflect.DeepEqual(p.Devices, ds) {
		return nil, errors.New("bam: managed server inventory changed")
	}
	return ds, nil
}

func (e objectEdit) collection() (string, error) {
	if e.ID <= 0 || len(e.Value) > 250 || e.Value == "" || strings.ContainsFunc(e.Value, unicode.IsControl) {
		return "", errors.New("bam: invalid managed edit")
	}
	switch e.Object {
	case "dns-txt-ttl":
		if e.View <= 0 {
			return "", errors.New("bam: DNS view required")
		}
		return "resourceRecords", nil
	case "dhcp-range-name", "ipam-network-name":
		p, err := netip.ParsePrefix(e.Scope)
		if err != nil || !p.Addr().Is4() || p.Masked().String() != e.Scope || e.View != 0 {
			return "", errors.New("bam: expected canonical IPv4 network scope")
		}
		if e.Object == "dhcp-range-name" {
			return "ranges", nil
		}
		return "networks", nil
	default:
		return "", errors.New("bam: unsupported managed object")
	}
}

func (e objectEdit) inspect(ctx context.Context, api *session, profile *bootstrap.Environment) (stagedPlan, error) {
	p := stagedPlan{Environment: profile.Name, Endpoint: api.settings.BAM.URL, Configuration: api.settings.BAM.ConfigurationID, Edit: e, Field: "name", ServiceDeployment: "requires_operator"}
	coll, err := e.collection()
	if err != nil {
		return p, err
	}
	var etag string
	read := context.WithValue(ctx, stagedTagKey{}, &etag)
	doc, err := bam.NewCollection[bam.Document](api.client, coll).Document(read, e.ID)
	if err != nil {
		return p, err
	}
	if !strongTag(etag) {
		return p, errors.New("bam: server did not provide a strong object version")
	}
	p.Version = etag
	var obj struct {
		bam.Resource
		Configuration bam.Reference
	}
	if err := doc.Decode(&obj); err != nil {
		return p, err
	}
	if obj.ID != e.ID || obj.Configuration.ID != p.Configuration {
		return p, errors.New("bam: object configuration changed")
	}
	if coll == "resourceRecords" {
		err = p.inspectDNS(ctx, api, doc)
	} else {
		err = p.inspectNetwork(ctx, api, doc)
	}
	if err != nil {
		return p, err
	}
	slices.SortFunc(p.Targets, func(a, b deploymentTarget) int { return cmp.Compare(a.ServerID, b.ServerID) })
	if len(p.Targets) == 0 {
		return p, errors.New("bam: unknown server scope")
	}
	p.Devices, err = p.currentDevices(ctx, profile)
	if err != nil {
		return p, err
	}
	p.Before = doc[p.Field]
	p.Baseline, err = docDigest(doc)
	if err != nil {
		return p, err
	}
	doc[p.Field] = p.After
	p.Expected, err = docDigest(doc)
	return p, err
}

func (p *stagedPlan) inspectDNS(ctx context.Context, api *session, doc bam.Document) error {
	e := p.Edit
	if err := api.verifyView(ctx, e.View); err != nil {
		return err
	}
	zone, err := lookupZone(ctx, api.client, e.View, e.Scope)
	if err != nil {
		return err
	}
	var record zoneRecordDocument
	if err := doc.Decode(&record); err != nil {
		return err
	}
	if record.Type != string(dns.TXT) || record.Links.Up == nil || record.checkZone(api, zone) != nil {
		return errors.New("bam: record membership mismatch")
	}
	ttl, err := strconv.ParseInt(e.Value, 10, 32)
	if err != nil || ttl < 0 || strconv.FormatInt(ttl, 10) != e.Value {
		return errors.New("bam: invalid TTL")
	}
	p.Parent, p.Field, p.After = zone.ID, "ttl", json.RawMessage(e.Value)
	// The default view's forwarding roles omit authoritative servers. Cover the
	// configuration's BDDS inventory, including every physical HA member.
	p.Targets, err = api.stagedServers(ctx, nil)
	return err
}

// DNS scope covers the full configuration. A DHCP role may identify an HA
// server, whose physical members must also be in the authorization and lease.
func (api *session) stagedServers(ctx context.Context, selected []deploymentTarget) ([]deploymentTarget, error) {
	devices, err := api.serverInventory(ctx, true, true)
	if err != nil {
		return nil, err
	}
	var targets []deploymentTarget
	var matched int
	for _, d := range devices {
		addr := managementAddresses(d.Embedded.Interfaces, 1)[d.ID]
		target := targetForServer(d.Server, addr)
		if selected != nil && !slices.Contains(selected, target) {
			continue
		}
		matched++
		targets = append(targets, target)
		if d.Type == "HAServer" && len(d.Embedded.Members) == 0 {
			return nil, errors.New("bam: missing HA members")
		}
		for _, m := range d.Embedded.Members {
			ip := managementAddresses(m.Embedded.Interfaces, 1)[m.ID]
			targets = append(targets, targetForServer(m.Server, ip))
		}
	}
	if selected != nil && matched != len(selected) {
		return nil, errors.New("bam: DHCP roles differ from server inventory")
	}
	return targets, nil
}

func (p *stagedPlan) inspectNetwork(ctx context.Context, api *session, doc bam.Document) error {
	e := p.Edit
	network, err := api.networkByCIDR(ctx, netip.MustParsePrefix(e.Scope))
	if err != nil {
		return err
	}
	if e.Object == "dhcp-range-name" {
		var r rangeDocument
		if err := doc.Decode(&r); err != nil {
			return err
		}
		if r.Links.Up == nil || r.checkNetwork(api, network) != nil {
			return errors.New("bam: range membership mismatch")
		}
	} else if network.ID != e.ID || string(doc["range"]) != strconv.Quote(e.Scope) || string(doc["type"]) != `"IPv4Network"` {
		return errors.New("bam: network membership mismatch")
	}
	p.Parent = network.ID
	p.After, err = json.Marshal(e.Value)
	if err != nil {
		return err
	}
	nodes, err := api.dhcpDeploymentTargets(ctx, networkScope(network))
	if err != nil {
		return err
	}
	p.Targets, err = api.stagedServers(ctx, nodes)
	return err
}

func docDigest(doc any) (evidence.Digest, error) {
	b, err := json.Marshal(doc)
	if err != nil {
		return "", err
	}
	return evidence.DigestOf(b), nil
}
