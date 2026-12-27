package workflow

import (
	"context"
	"errors"
	"fmt"
	"net/netip"

	"github.com/gatework/bam/deployment"
)

// HostRequest fixes the environment, network and ordered views for one execution.
// A missing IP asks BAM to select a single IPv4 address for all views.
type HostRequest struct {
	Scope   string       `json:"scope"`
	Name    string       `json:"name"`
	Network netip.Prefix `json:"network"`
	IP      netip.Addr   `json:"ip,omitzero"`
	Views   []int64      `json:"views"`
	PTR     bool         `json:"ptr"`
}

// HostOptions separates authorization to write from submission and observation.
type HostOptions struct {
	Apply, Deploy, Wait bool
	// ConfirmedIP is a readback hint for a lost allocation receipt, never an allocation request.
	ConfirmedIP netip.Addr
}

// HostIP identifies one address association, including existing IPv6 addresses.
type HostIP struct {
	ID int64      `json:"id,omitempty"`
	IP netip.Addr `json:"ip,omitzero"`
}

// HostWrite records the last dispatch boundary, never a raw appliance payload.
type HostWrite struct {
	State      string `json:"state"`
	WorkflowID int64  `json:"workflow_id,omitempty"`
}

// HostView retains just enough of the original record to detect destructive changes.
type HostView struct {
	ViewID   int64     `json:"view_id"`
	ZoneID   int64     `json:"zone_id"`
	RecordID int64     `json:"record_id,omitempty"`
	TTL      *int64    `json:"ttl"`
	PTR      bool      `json:"ptr"`
	Original []HostIP  `json:"original,omitempty"`
	Action   string    `json:"action"`
	Write    HostWrite `json:"write"`
}

// HostRun is the resumable receipt. The address and each write are saved separately.
type HostRun struct {
	PlanDigest  string       `json:"plan_digest,omitempty"`
	ID          string       `json:"execution_id,omitempty"`
	Request     HostRequest  `json:"request"`
	NetworkID   int64        `json:"network_id"`
	Address     HostIP       `json:"address"`
	Allocation  HostWrite    `json:"allocation"`
	Records     []HostView   `json:"records"`
	Deployments []Deployment `json:"deployments,omitempty"`
	Verified    bool         `json:"verified"`
}

// HostService narrows the command adapter to authoritative reads and single writes.
type HostService interface {
	Network(ctx context.Context, req HostRequest) (int64, error)
	View(ctx context.Context, req HostRequest, view int64) (HostView, error)
	Address(ctx context.Context, req HostRequest, network int64, ip netip.Addr) (HostIP, error)
	Targets(ctx context.Context, run HostRun) ([]int64, error)
	Allocate(ctx context.Context, req HostRequest, network int64) (HostIP, error)
	Attach(ctx context.Context, req HostRequest, view HostView, ip HostIP) (int64, error)
}

type hostExecution struct {
	api     HostService
	tasks   *deployment.Client
	options HostOptions
	run     HostRun
	save    func(context.Context, HostRun) error
}

func (e *hostExecution) inspect(ctx context.Context, req HostRequest) error {
	e.run.Verified = false
	if len(req.Views) == 0 || req.Name == "" || req.Scope == "" || !req.Network.Addr().Is4() || req.Network.Masked() != req.Network || req.IP.IsValid() && !req.Network.Contains(req.IP) {
		return errors.New("bam: invalid host scope")
	}
	id, err := e.api.Network(ctx, req)
	if err != nil {
		return err
	}
	r := &e.run
	if r.ID != "" && (id != r.NetworkID || len(req.Views) != len(r.Records)) {
		return errors.New("bam: network or view set changed")
	}
	r.Request = req
	r.NetworkID = id
	views := make([]HostView, len(req.Views))
	seen := make(map[int64]bool)
	for i, v := range req.Views {
		if v <= 0 || seen[v] {
			return errors.New("bam: invalid or duplicate view")
		}
		seen[v] = true
		views[i], err = e.api.View(ctx, req, v)
		if err != nil {
			return fmt.Errorf("view %d: %w", v, err)
		}
	}
	if err = e.chooseAddress(ctx, views); err != nil {
		return err
	}
	if r.ID == "" {
		r.Records = views
	}
	unchanged := r.ID == "" && r.Address.ID > 0
	for i, v := range views {
		if err = r.Records[i].reconcile(v, r.Address); err != nil {
			return fmt.Errorf("view %d: %w", v.ViewID, err)
		}
		unchanged = unchanged && r.Records[i].Write.State == "verified"
	}
	// A new request with all associations in place must not replace an earlier
	// receipt or submit another full deployment. Resume owns any unfinished work.
	if unchanged {
		r.Verified = true
		return nil
	}
	if e.options.Deploy {
		return e.resolveTargets(ctx)
	}
	return nil
}

func (req HostRequest) candidate(views []HostView) (netip.Addr, error) {
	if req.IP.IsValid() {
		return req.IP, nil
	}
	var ip netip.Addr
	for _, v := range views {
		for _, a := range v.Original {
			if !req.Network.Contains(a.IP) {
				continue
			}
			if ip.IsValid() && ip != a.IP {
				return netip.Addr{}, errors.New("bam: multiple IPv4 candidates across views, specify the IPv4 address")
			}
			ip = a.IP
		}
	}
	return ip, nil
}

func (e *hostExecution) chooseAddress(ctx context.Context, views []HostView) error {
	r := &e.run
	if r.Address.ID > 0 {
		if r.Request.IP.IsValid() && r.Address.IP != r.Request.IP {
			return errors.New("bam: saved address conflicts with requested IP")
		}
		return e.checkAddress(ctx)
	}
	ip, err := r.Request.candidate(views)
	if err != nil {
		return err
	}
	if r.Allocation.uncertain() && !r.Request.IP.IsValid() {
		confirmed := e.options.ConfirmedIP
		if !confirmed.IsValid() {
			return errors.New("bam: automatic allocation blocked, verify the allocation manually before resuming with --confirmed-ip")
		}
		if ip.IsValid() && ip != confirmed {
			return errors.New("bam: confirmed address conflicts with the host's current address")
		}
		ip = confirmed
	}
	if ip.IsValid() {
		got, err := e.api.Address(ctx, r.Request, r.NetworkID, ip)
		if err != nil {
			return err
		}
		if got.ID > 0 {
			if got.IP != ip {
				return errors.New("bam: address identity changed")
			}
			if r.ID != "" && r.Allocation.State == "planned" {
				return errors.New("bam: allocation changed since preview")
			}
			r.Address = got
			r.Allocation.State = "reused"
			return nil
		}
		if r.Allocation.uncertain() {
			return errors.New("bam: allocation outcome unknown, verify before any further write")
		}
		if !r.Request.IP.IsValid() {
			return errors.New("bam: existing host address is not STATIC, specify the IPv4 address")
		}
	}
	r.Address.IP = ip
	r.Allocation.State = "planned"
	return nil
}

func (e *hostExecution) checkAddress(ctx context.Context) error {
	r := &e.run
	got, err := e.api.Address(ctx, r.Request, r.NetworkID, r.Address.IP)
	if err != nil {
		return err
	}
	if got.ID <= 0 || got != r.Address {
		return errors.New("bam: STATIC address readback mismatch")
	}
	return nil
}

func (w HostWrite) uncertain() bool {
	return w.State == "write_intent" || w.State == "unconfirmed" || w.State == "pending"
}

func (v *HostView) reconcile(now HostView, a HostIP) error {
	if v.ViewID != now.ViewID || v.ZoneID != now.ZoneID || v.PTR != now.PTR {
		return errors.New("bam: view, zone or PTR changed")
	}
	if v.RecordID != 0 && v.RecordID != now.RecordID {
		return errors.New("bam: host record identity changed")
	}
	if v.Action != "create" && !sameTTL(v.TTL, now.TTL) {
		return errors.New("bam: host TTL changed")
	}
	current := make(map[HostIP]bool, len(now.Original))
	for _, link := range now.Original {
		current[link] = true
	}
	for _, old := range v.Original {
		if !current[old] {
			return errors.New("bam: existing address association changed")
		}
	}
	linked := false
	for _, link := range now.Original {
		if link.IP == a.IP || link.ID == a.ID {
			if link != a {
				return errors.New("bam: conflicting address identity")
			}
			linked = true
		}
	}
	if linked {
		if v.RecordID == 0 && !v.Write.uncertain() {
			return errors.New("bam: unexpected host appeared")
		}
		v.RecordID = now.RecordID
		if v.Action == "" {
			v.Action = "reuse"
		}
		v.Write.State = "verified"
		return nil
	}
	if v.Write.uncertain() || v.Write.State == "submitted" || v.Write.State == "verified" {
		return errors.New("bam: host association unconfirmed, refusing to repeat write")
	}
	if v.RecordID != now.RecordID || len(v.Original) != len(now.Original) {
		return errors.New("bam: host changed before write")
	}
	v.Action = "link"
	if v.RecordID == 0 {
		v.Action = "create"
	}
	v.Write.State = "planned"
	return nil
}

func sameTTL(a, b *int64) bool { return a == b || a != nil && b != nil && *a == *b }

func (e *hostExecution) execute(ctx context.Context) error {
	r := &e.run
	if r.Address.ID == 0 {
		err := e.dispatch(ctx, &r.Allocation, func() error {
			addr, err := e.api.Allocate(ctx, r.Request, r.NetworkID)
			if err == nil {
				r.Address = addr
			}
			return err
		})
		if err != nil {
			return err
		}
	}
	if r.Address.ID <= 0 || !r.Request.Network.Contains(r.Address.IP) || r.Request.IP.IsValid() && r.Request.IP != r.Address.IP {
		return errors.New("bam: invalid allocation receipt")
	}
	for i := range r.Records {
		if i == 0 || r.Records[i].Write.State != "verified" {
			if err := e.checkAddress(ctx); err != nil {
				return err
			}
			r.Allocation.State = "verified"
		}
		if err := e.ensureView(ctx, &r.Records[i]); err != nil {
			return fmt.Errorf("view %d: %w", r.Records[i].ViewID, err)
		}
	}
	if err := e.inspect(ctx, r.Request); err != nil {
		return err
	}
	r.Verified = true
	if err := e.save(ctx, *r); err != nil {
		return err
	}
	if e.options.Deploy {
		return e.deploy(ctx)
	}
	return nil
}

func (e *hostExecution) ensureView(ctx context.Context, v *HostView) error {
	r := &e.run
	if v.Write.State == "verified" {
		return nil
	}
	read := func() error {
		now, err := e.api.View(ctx, r.Request, v.ViewID)
		if err != nil {
			return err
		}
		return v.reconcile(now, r.Address)
	}
	if err := read(); err != nil || v.Write.State == "verified" {
		return err
	}
	err := e.dispatch(ctx, &v.Write, func() error {
		id, err := e.api.Attach(ctx, r.Request, *v, r.Address)
		if err == nil {
			v.RecordID = id
		}
		return err
	})
	if err != nil {
		return err
	}
	if err := read(); err != nil {
		return err
	}
	return e.save(ctx, *r)
}

func (e *hostExecution) dispatch(ctx context.Context, w *HostWrite, send func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	*w = HostWrite{State: "write_intent"}
	if err := e.save(ctx, e.run); err != nil {
		return err
	}
	err := send()
	w.State = "submitted"
	if err != nil {
		*w = HostWrite{State: operationState(err), WorkflowID: workflowID(err)}
	}
	return errors.Join(err, e.save(ctx, e.run))
}
