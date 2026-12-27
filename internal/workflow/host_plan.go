package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"

	"github.com/gatework/netops/v2/bootstrap"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/store"
)

const hostDocumentLimit = 4 << 20

// hostPlan captures the preflight before any allocation, association or
// deployment. The content digest binds that exact document to the journal.
type hostPlan struct {
	Version     int          `json:"version"`
	Request     HostRequest  `json:"request"`
	NetworkID   int64        `json:"network_id"`
	Address     HostIP       `json:"address"`
	Records     []HostView   `json:"records"`
	Deployments []Deployment `json:"deployments,omitempty"`
}

func hostPlanPath(st *store.Store, digest string) (string, error) {
	if !evidence.Digest(digest).Valid() {
		return "", errors.New("bam: invalid host plan digest")
	}
	name := filepath.Join("plans", digest+".json")
	return name, bootstrap.CheckManagedPath(st.Root(), filepath.Join(st.Root(), name))
}

// The caller holds the owner lock. Never replace a damaged plan under a
// previously published digest, including when repeating a preview.
func saveHostPlan(ctx context.Context, st *store.Store, r HostRun) (string, error) {
	body, err := json.Marshal(hostPlan{
		Version: 1, Request: r.Request, NetworkID: r.NetworkID, Address: r.Address,
		Records: r.Records, Deployments: r.Deployments,
	})
	if err != nil {
		return "", err
	}
	if len(body) > hostDocumentLimit {
		return "", errors.New("bam: host plan exceeds size limit")
	}
	digest := string(evidence.DigestOf(body))
	name, err := hostPlanPath(st, digest)
	if err != nil {
		return "", err
	}
	before, err := st.Read(ctx, name, hostDocumentLimit)
	switch {
	case errors.Is(err, store.ErrNotFound):
		_, err = st.Write(ctx, name, body)
	case err == nil && !bytes.Equal(before, body):
		err = errors.New("bam: stored host plan is inconsistent")
	}
	if err != nil {
		return "", err
	}
	return digest, nil
}

func sameRequest(a, b HostRequest) bool {
	return a.Scope == b.Scope && a.Name == b.Name && a.Network == b.Network &&
		a.IP == b.IP && a.PTR == b.PTR && slices.Equal(a.Views, b.Views)
}

func checkHostPlan(ctx context.Context, st *store.Store, r HostRun) error {
	name, err := hostPlanPath(st, r.PlanDigest)
	if err != nil {
		return err
	}
	body, err := st.Read(ctx, name, hostDocumentLimit)
	if err != nil {
		return err
	}
	var p hostPlan
	if string(evidence.DigestOf(body)) != r.PlanDigest || json.Unmarshal(body, &p) != nil || !p.matches(r) {
		return errors.New("bam: receipt does not match the original host plan")
	}
	return nil
}

// Successful writes can add a newly allocated address or record ID. Existing
// associations, selected views and any original DNS targets remain fixed.
func (p hostPlan) matches(r HostRun) bool {
	if p.Version != 1 || p.NetworkID != r.NetworkID || !sameRequest(p.Request, r.Request) ||
		p.Address.ID != 0 && p.Address != r.Address || len(p.Records) != len(r.Records) {
		return false
	}
	for i, before := range p.Records {
		v := r.Records[i]
		if before.ViewID != v.ViewID || before.ZoneID != v.ZoneID || before.PTR != v.PTR ||
			before.RecordID != 0 && before.RecordID != v.RecordID || before.Action != v.Action ||
			!sameTTL(before.TTL, v.TTL) || !slices.Equal(before.Original, v.Original) {
			return false
		}
	}
	if len(p.Deployments) != 0 && len(p.Deployments) != len(r.Deployments) {
		return false
	}
	for i, d := range p.Deployments {
		if d.ServerID != r.Deployments[i].ServerID {
			return false
		}
	}
	return true
}
