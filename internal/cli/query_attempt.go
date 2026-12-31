package cli

import (
	"context"
	"crypto/rand"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/gatework/bam-cli/registration"
	"github.com/gatework/netops/v2/bootstrap"
	"github.com/gatework/netops/v2/store"
)

func bamLayout() bootstrap.Env {
	home, _ := os.UserHomeDir()
	return bootstrap.Env{App: "bam", Home: home, Environ: bootstrap.Environ(os.Environ())}
}

// One small receipt per exact lookup. No DNS names, records, credentials or
// remote error strings. The immutable successful observations stay in SQLite.
type lookupAttempt struct {
	Scope    string    `json:"scope"`
	ID       string    `json:"id"`
	Started  time.Time `json:"started"`
	Finished time.Time `json:"finished,omitzero"`
	Snapshot string    `json:"snapshot,omitempty"`
}

func lookupStore(l bootstrap.Env, env string, write bool) (*store.Store, error) {
	l.App = "bam"
	root := l.ToolDir(env)
	if root == "" {
		return nil, bootstrap.ErrConfig
	}
	root = filepath.Join(root, "dns-attempts")
	if err := l.CheckPath(root); err != nil {
		return nil, err
	}
	if write {
		return store.Open(root)
	}
	return store.OpenExisting(root)
}

func startLookup(ctx context.Context, env string, q registration.QueryScope) (*store.Store, lookupAttempt, error) {
	st, err := lookupStore(bamLayout(), env, true)
	if err != nil {
		return nil, lookupAttempt{}, err
	}
	key, err := scopeFingerprint(q)
	if err != nil {
		return nil, lookupAttempt{}, err
	}
	lock, err := st.Lock(ctx, "lookup", time.Second*5)
	if err != nil {
		return nil, lookupAttempt{}, err
	}
	defer lock.Close()
	a := lookupAttempt{Scope: key, ID: rand.Text(), Started: time.Now().UTC()}
	_, err = st.WriteJSON(ctx, key+".json", a)
	return st, a, err
}

// A late completion cannot erase a newer attempt. A crash between writes
// leaves a pending receipt, never a fictitious success.
func (a lookupAttempt) finish(ctx context.Context, st *store.Store, id string) error {
	persist, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second*5)
	defer cancel()
	lock, err := st.Lock(persist, "lookup", time.Second*5)
	if err != nil {
		return err
	}
	defer lock.Close()
	var newest lookupAttempt
	if err := st.ReadJSON(persist, a.Scope+".json", 2048, &newest); err != nil {
		return err
	}
	if a.ID != newest.ID {
		return nil
	}
	a.Snapshot = id
	a.Finished = time.Now().UTC()
	_, err = st.WriteJSON(persist, a.Scope+".json", a)
	return err
}

func lookupGap(ctx context.Context, st *store.Store, scope registration.QueryScope, shots []registration.QuerySnapshot, now time.Time) (string, error) {
	if st == nil {
		return "latest_attempt_unknown", nil
	}
	key, err := scopeFingerprint(scope)
	if err != nil {
		return "", err
	}
	var a lookupAttempt
	err = st.ReadJSON(ctx, key+".json", 2048, &a)
	if errors.Is(err, store.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
		return "latest_attempt_unknown", nil
	}
	if err != nil {
		return "", err
	}
	if a.Scope != key || a.ID == "" || a.Started.IsZero() || a.Started.After(now) || a.Finished.After(now) {
		return "latest_attempt_unknown", nil
	}
	if a.Finished.IsZero() {
		return "latest_attempt_incomplete", nil
	}
	if a.Finished.Before(a.Started) {
		return "latest_attempt_unknown", nil
	}
	if a.Snapshot == "" {
		return "latest_attempt_failed", nil
	}
	if len(shots) == 0 || shots[0].ID != a.Snapshot || shots[0].At.Before(a.Started) || shots[0].At.After(a.Finished) {
		return "latest_attempt_unknown", nil
	}
	return "", nil
}
