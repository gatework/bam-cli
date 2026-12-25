package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/gatework/bam/deployment"
	"github.com/gatework/netops/evidence"
	"github.com/gatework/netops/store"
	"github.com/gatework/netops/store/journal"
)

// RunHost serializes one owner and subnet across view selections. Only an
// explicit resume can adopt the address from an interrupted execution.
func RunHost(ctx context.Context, root string, req HostRequest, resume string, opts HostOptions, api HostService, tasks *deployment.Client) (HostRun, error) {
	e := hostExecution{api: api, tasks: tasks, options: opts}
	if opts.Wait && !(opts.Apply && opts.Deploy) {
		return HostRun{}, errors.New("bam: --wait requires --apply --deploy")
	}
	if opts.ConfirmedIP.IsValid() && resume == "" {
		return HostRun{}, errors.New("bam: --confirmed-ip requires an execution ID")
	}
	if !opts.Apply && resume == "" {
		err := e.inspect(ctx, req)
		return e.run, err
	}
	open := store.Open
	if resume != "" {
		open = store.OpenExisting
	}
	st, err := open(root)
	if err != nil {
		return HostRun{}, err
	}
	if resume != "" {
		first, err := readHostRun(ctx, st, resume, req.Scope)
		if err != nil {
			return HostRun{}, err
		}
		req = first.Request
	}
	key := store.Name(req.Scope + "/" + req.Name + "/" + req.Network.String())
	lock, err := st.Lock(ctx, key, 3*time.Second)
	if err != nil {
		return HostRun{}, err
	}
	defer func() { _ = lock.Close() }()
	index := filepath.Join("owners", key+".json")
	if err = e.load(ctx, st, index, req, resume); err != nil {
		return e.run, err
	}
	if ip := opts.ConfirmedIP; ip.IsValid() {
		if req.IP.IsValid() || e.run.Address.ID != 0 || !e.run.Allocation.uncertain() {
			return e.run, errors.New("bam: --confirmed-ip only applies to an unknown --next allocation")
		}
		if !ip.Is4() || !req.Network.Contains(ip) {
			return e.run, errors.New("bam: confirmed IPv4 address outside the original network")
		}
	}
	if err = e.inspect(ctx, req); err != nil || !opts.Apply {
		return e.run, err
	}
	e.save = func(ctx context.Context, r HostRun) error {
		persist, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_, err := st.WriteJSON(persist, hostPath(r.ID), r)
		return err
	}
	if resume == "" {
		if err = e.start(ctx, st, index); err != nil {
			return e.run, err
		}
	}
	err = e.execute(ctx)
	return e.run, err
}

// Publish the owner index only after the initial receipt is readable. Both
// writes must complete under the same lock before any BAM mutation is sent.
func (e *hostExecution) start(ctx context.Context, st *store.Store, index string) error {
	attempt, err := journal.StartAttempt(ctx, st.Root(), hostDigest(e.run.Request))
	if err != nil {
		return err
	}
	e.run.ID = attempt.ID
	if err = e.save(ctx, e.run); err != nil {
		return err
	}
	_, err = st.WriteJSON(ctx, index, e.run.ID)
	return err
}

func (e *hostExecution) load(ctx context.Context, st *store.Store, index string, req HostRequest, resume string) error {
	var id string
	err := st.ReadJSON(ctx, index, 1024, &id)
	if errors.Is(err, store.ErrNotFound) && resume == "" {
		return nil
	}
	if err != nil {
		return err
	}
	prior, err := readHostRun(ctx, st, id, req.Scope)
	if err != nil {
		return err
	}
	if resume == "" {
		if !prior.Verified || prior.unresolvedDeployment() {
			e.run = prior
			return fmt.Errorf("bam: unfinished host execution, use bam host resume %s", id)
		}
		return nil
	}
	if id != resume || hostDigest(req) != hostDigest(prior.Request) {
		return errors.New("bam: execution was superseded")
	}
	e.run = prior
	return nil
}

func readHostRun(ctx context.Context, st *store.Store, id, scope string) (HostRun, error) {
	a, err := journal.OpenAttempt(ctx, st.Root(), id)
	if err != nil {
		return HostRun{}, err
	}
	var r HostRun
	if err = st.ReadJSON(ctx, hostPath(id), 4<<20, &r); err != nil {
		return HostRun{}, err
	}
	if r.ID != id || r.Request.Scope != scope || a.Plan != hostDigest(r.Request) || len(r.Request.Views) == 0 || len(r.Request.Views) != len(r.Records) {
		return HostRun{}, errors.New("bam: execution does not match the selected environment or configuration")
	}
	return r, nil
}

func hostPath(id string) string { return filepath.Join("attempts", id, "host.json") }

func hostDigest(req HostRequest) string {
	body, _ := json.Marshal(req)
	return string(evidence.DigestOf(body))
}
