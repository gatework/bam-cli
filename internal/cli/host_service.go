package cli

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"strings"

	"github.com/gatework/bam"
	"github.com/gatework/bam-cli/internal/workflow"
	"github.com/gatework/bam/dns"
	"github.com/gatework/bam/ipam"
)

type hostService struct {
	api     *session
	network ipam.Network
}

func usableHost(req workflow.HostRequest, ip netip.Addr, gateway *netip.Addr) bool {
	return ip.Is4() && req.Network.Contains(ip) && ip != req.Network.Addr() && ip != lastIP(req.Network) && (gateway == nil || ip != *gateway)
}

func (s *hostService) Network(ctx context.Context, req workflow.HostRequest) (int64, error) {
	n, err := s.api.networkByCIDR(ctx, req.Network)
	if err != nil {
		return 0, err
	}
	if req.IP.IsValid() && !usableHost(req, req.IP, n.Gateway) {
		return 0, invalid("不能分配网关、网络或广播地址")
	}
	s.network = n
	return n.ID, nil
}

func (s *hostService) View(ctx context.Context, req workflow.HostRequest, view int64) (workflow.HostView, error) {
	v := workflow.HostView{ViewID: view, PTR: req.PTR}
	z, err := s.zone(ctx, req, view)
	if err != nil {
		return v, err
	}
	v.ZoneID = z.ID
	rows, err := s.hostRecords(ctx, z, req.Name)
	if err != nil {
		return v, err
	}
	_, host, err := aRecords(rows)
	if err != nil {
		return v, err
	}
	for _, row := range rows {
		switch d := row.Details.(type) {
		case *dns.GenericDetails:
			switch strings.ToUpper(d.RecordType) {
			case "A", "AAAA", "CNAME", "":
				return v, errors.New("同名 Generic 记录冲突")
			}
		case *dns.UnknownDetails:
			return v, errors.New("同名 DNS 记录类型未知")
		}
	}
	if host == nil {
		return v, nil
	}
	doc, err := dns.New(s.api.client).GlobalRecords().Document(ctx, host.ID)
	if err != nil {
		return v, err
	}
	var current zoneRecordDocument
	if err = doc.Decode(&current); err != nil {
		return v, err
	}
	if err = current.checkRecord(s.api, z, *host); err != nil {
		return v, err
	}
	if current.Dynamic {
		return v, errors.New("禁止修改动态 Host")
	}
	switch string(doc["reverseRecord"]) {
	case "true":
		v.PTR = true
	case "false":
		v.PTR = false
	default:
		return v, errors.New("无法核实原有 Host 的 PTR 设置")
	}
	v.RecordID = host.ID
	v.TTL = current.TTL
	v.Original, err = s.links(ctx, host.ID)
	return v, err
}

type hostAllocation struct {
	ipam.Address
	Links parentLinks `json:"_links"`
}

func (s *hostService) Address(ctx context.Context, req workflow.HostRequest, network int64, ip netip.Addr) (workflow.HostIP, error) {
	var result workflow.HostIP
	if network != s.network.ID || !usableHost(req, ip, s.network.Gateway) {
		return result, errors.New("无效的主机地址或网络")
	}
	items := bam.ChildCollection[hostAllocation](s.api.client, "networks", network, "addresses")
	for addr, err := range items.All(ctx, bam.ListOptions{Where: bam.Match("address", ip.String()), Limit: 2}) {
		if err != nil {
			return result, err
		}
		if result.ID != 0 {
			return workflow.HostIP{}, bam.ErrAmbiguous
		}
		if addr.ID <= 0 || addr.Type != "IPv4Address" || addr.Address.Address != ip || !s.api.belongsToParent(addr.Configuration.ID, addr.Links, "networks", network) {
			return workflow.HostIP{}, errors.New("IP 地址归属与网段不符")
		}
		if addr.State != ipam.StateStatic {
			return workflow.HostIP{}, errors.New("地址并非 STATIC，拒绝覆盖")
		}
		if err = s.ownership(ctx, req.Name, addr.Address); err != nil {
			return workflow.HostIP{}, err
		}
		result = workflow.HostIP{ID: addr.ID, IP: ip}
	}
	return result, nil
}

func (s *hostService) Allocate(ctx context.Context, req workflow.HostRequest, network int64) (workflow.HostIP, error) {
	if err := s.checkNetwork(ctx, req, network, req.IP); err != nil {
		return workflow.HostIP{}, err
	}
	items := ipam.New(s.api.client).Addresses(network)
	var addr ipam.Address
	var err error
	if req.IP.IsValid() {
		addr, err = items.AssignStatic(ctx, ipam.AddressSpec{Name: req.Name, Address: req.IP})
	} else {
		addr, err = items.AllocateNext(ctx, ipam.NextAddressSpec{Name: req.Name, State: ipam.StateStatic})
	}
	if err != nil {
		return workflow.HostIP{}, err
	}
	if addr.ID <= 0 || addr.Type != "IPv4Address" || addr.State != ipam.StateStatic || req.IP.IsValid() && addr.Address != req.IP ||
		!usableHost(req, addr.Address, s.network.Gateway) || addr.Configuration.ID != 0 && addr.Configuration.ID != s.api.settings.BAM.ConfigurationID {
		return workflow.HostIP{}, errors.New("分配回执与请求不符，请人工核实")
	}
	return workflow.HostIP{ID: addr.ID, IP: addr.Address}, nil
}

func (s *hostService) Attach(ctx context.Context, req workflow.HostRequest, v workflow.HostView, ip workflow.HostIP) (int64, error) {
	if err := s.checkNetwork(ctx, req, s.network.ID, ip.IP); err != nil {
		return 0, err
	}
	if v.RecordID > 0 {
		r, err := dns.New(s.api.client).RecordsForAddress(ip.ID).Link(ctx, dns.RecordTarget{ID: v.RecordID, Type: dns.Host})
		return r.ID, err
	}
	z, err := s.zone(ctx, req, v.ViewID)
	if err != nil || z.ID != v.ZoneID {
		return 0, workflow.VerificationError{BeforeWrite: true, Err: errors.Join(err, fmt.Errorf("无法确认 DNS 区域 %d", v.ZoneID))}
	}
	spec := dns.HostRecordSpec{Name: recordOwner(&z, req.Name), Addresses: []netip.Addr{ip.IP}, ReverseRecord: v.PTR}
	r, err := s.api.createDNSRecord(ctx, &options{}, z, req.Name, spec)
	return r.ID, err
}

// A view preflight can outlive a network reassignment. Check the actual
// parent before dispatch and distinguish that read from an uncertain write.
func (s *hostService) checkNetwork(ctx context.Context, req workflow.HostRequest, network int64, ip netip.Addr) error {
	n, err := bam.NewCollection[ipam.Network](s.api.client, "networks").Get(ctx, network)
	if err == nil {
		err = s.api.checkNetworkScope(n, s.network)
	}
	if err == nil && ip.IsValid() && !usableHost(req, ip, n.Gateway) {
		err = errors.New("网段网关或可用地址范围已变化，请重新核对主机地址")
	}
	if err != nil {
		return workflow.VerificationError{BeforeWrite: true, Err: err}
	}
	s.network = n
	return nil
}

func (s *hostService) zone(ctx context.Context, req workflow.HostRequest, view int64) (dns.Zone, error) {
	if err := s.api.verifyView(ctx, view); err != nil {
		return dns.Zone{}, err
	}
	z, err := s.api.containingZone(ctx, view, req.Name)
	if err != nil {
		return dns.Zone{}, err
	}
	if z.Configuration.ID != 0 && z.Configuration.ID != s.api.settings.BAM.ConfigurationID {
		return dns.Zone{}, errors.New("DNS 区域不属于指定配置")
	}
	return z, nil
}

func (s *hostService) links(ctx context.Context, id int64) ([]workflow.HostIP, error) {
	var links []workflow.HostIP
	ids := map[int64]bool{}
	ips := map[netip.Addr]bool{}
	for link, err := range dns.New(s.api.client).Addresses(id).All(ctx, bam.ListOptions{}) {
		if err != nil {
			return nil, err
		}
		if link.ID <= 0 || ids[link.ID] || ips[link.Address] || !(link.Type == "IPv4Address" && link.Address.Is4() || link.Type == "IPv6Address" && link.Address.Is6() && !link.Address.Is4In6() && link.Address.Zone() == "") {
			return nil, errors.New("无法核实原有 Host 地址关联")
		}
		ids[link.ID], ips[link.Address] = true, true
		links = append(links, workflow.HostIP{ID: link.ID, IP: link.Address})
	}
	return links, nil
}

func (s *hostService) ownership(ctx context.Context, name string, addr ipam.Address) error {
	owner := sameName(addr.Name, name)
	if addr.Name != "" && !owner {
		return errors.New("静态地址已归属其他主机")
	}
	for r, err := range dns.New(s.api.client).RecordsForAddress(addr.ID).All(ctx, bam.ListOptions{}) {
		if err != nil {
			return err
		}
		if r.ID <= 0 || r.Type != string(dns.Host) || !sameName(recordAbsoluteName(r), name) || r.Configuration.ID != 0 && r.Configuration.ID != s.api.settings.BAM.ConfigurationID {
			return errors.New("IP 已关联到其他名称或配置")
		}
		owner = true
	}
	if !owner {
		return errors.New("无法确认静态 IP 归属")
	}
	return nil
}

// A missing or foreign owner in a filtered page cannot establish that a name is free.
func (s *hostService) hostRecords(ctx context.Context, z dns.Zone, name string) ([]dns.Record, error) {
	var records []dns.Record
	items := bam.ChildCollection[zoneRecordDocument](s.api.client, "zones", z.ID, "resourceRecords")
	for item, err := range items.All(ctx, bam.ListOptions{Where: bam.Match("absoluteName", name)}) {
		if err != nil {
			return nil, err
		}
		if err = item.checkZone(s.api, z); err != nil {
			return nil, err
		}
		if !sameName(recordAbsoluteName(item.Record), name) {
			return nil, errors.New("返回的记录名称与查询不符")
		}
		records = append(records, item.Record)
	}
	return records, nil
}
