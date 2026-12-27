// Package registration stores and reads time-stamped BAM address registrations.
package registration

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"time"

	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/store/environment"
)

// ErrNoEvidence means this environment has no completed lookup of the subject.
var ErrNoEvidence = errors.New("缺少地址登记资料，请运行 bam ip <地址或MAC> 联机采集")

// Address describes one validated allocation in a BAM configuration.
type Address struct {
	Address string `json:"address"`
	MAC     string `json:"mac,omitempty"`
	Name    string `json:"name,omitempty"`
	State   string `json:"state"`
}

// Lookup describes an observation, including a completed lookup with no allocation.
type Lookup struct {
	ID              string    `json:"lookup_id"`
	Subject         string    `json:"subject"`
	Server          string    `json:"server"`
	ConfigurationID int64     `json:"configuration_id"`
	ObservedAt      time.Time `json:"observed_at"`
	Network         string    `json:"network_cidr,omitempty"`
	Addresses       []Address `json:"addresses"`
}

const schema = `
CREATE TABLE IF NOT EXISTS bam_lookups(lookup_id TEXT PRIMARY KEY, subject TEXT NOT NULL, observed_at TEXT NOT NULL, server TEXT NOT NULL, configuration_id INTEGER NOT NULL, network_cidr TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS bam_subject_time ON bam_lookups(subject,observed_at);
CREATE TABLE IF NOT EXISTS bam_addresses(lookup_id TEXT NOT NULL REFERENCES bam_lookups(lookup_id),address TEXT NOT NULL,mac TEXT NOT NULL,name TEXT NOT NULL,state TEXT NOT NULL,PRIMARY KEY(lookup_id,address));
CREATE VIEW IF NOT EXISTS v1_bam_registrations AS SELECT l.lookup_id,l.subject,l.observed_at,l.server,l.configuration_id,a.address,a.mac,a.name,a.state,l.network_cidr FROM bam_lookups l LEFT JOIN bam_addresses a ON a.lookup_id=l.lookup_id;`

// Save publishes a lookup and every allocation in a single transaction.
func Save(ctx context.Context, path, name string, l Lookup) (Lookup, error) {
	l.Addresses = slices.Clone(l.Addresses)
	if err := l.validateAndRedact(); err != nil {
		return Lookup{}, err
	}
	db, err := environment.OpenWriter(ctx, path, name)
	if err != nil {
		return Lookup{}, err
	}
	l.ID = rand.Text()
	err = db.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, schema); err != nil {
			return fmt.Errorf("bam: initialize registrations: %w", err)
		}
		if err := environment.RegisterProjection(ctx, tx, "v1_bam_registrations", "lookup_id TEXT", "subject TEXT", "observed_at TEXT", "server TEXT", "configuration_id INTEGER", "address TEXT", "mac TEXT", "name TEXT", "state TEXT", "network_cidr TEXT"); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO bam_lookups VALUES(?,?,?,?,?,?)", l.ID, l.Subject, l.ObservedAt.UTC().Format("2006-01-02T15:04:05.000000000Z"), l.Server, l.ConfigurationID, l.Network); err != nil {
			return fmt.Errorf("bam: record lookup: %w", err)
		}
		for _, a := range l.Addresses {
			if _, err := tx.ExecContext(ctx, "INSERT INTO bam_addresses VALUES(?,?,?,?,?)", l.ID, a.Address, a.MAC, a.Name, a.State); err != nil {
				return fmt.Errorf("bam: record addresses: %w", err)
			}
		}
		return nil
	})
	if err == nil {
		evidence.Published(ctx, "bam", "lookup_id", l.ID)
	}
	return l, errors.Join(err, db.Close())
}

// Read returns the latest exact-subject lookup for each server and configuration.
// It also works on the public analytical export of an environment.
func Read(ctx context.Context, path, subject string) ([]Lookup, error) {
	return Reader{Path: path}.Read(ctx, subject)
}

// Read returns the latest registrations for the subject in this reader's environment.
func (r Reader) Read(ctx context.Context, subject string) ([]Lookup, error) {
	var lookups []Lookup
	err := r.read(ctx, func(db *sql.DB) error {
		var err error
		lookups, err = Query(ctx, db, subject)
		return err
	})
	if errors.Is(err, fs.ErrNotExist) || err == nil && len(lookups) == 0 {
		return nil, ErrNoEvidence
	}
	if err != nil {
		return nil, err
	}
	return lookups, nil
}

// Query returns the latest exact-subject registrations in an existing read transaction.
// Missing evidence is distinct from a completed lookup with an empty Addresses list.
func Query(ctx context.Context, db *sql.DB, subject string) ([]Lookup, error) {
	var lookups []Lookup
	var exists bool
	if err := db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE name='v1_bam_registrations')").Scan(&exists); err != nil {
		return nil, fmt.Errorf("bam: inspect registrations: %w", err)
	}
	if !exists {
		return nil, ErrNoEvidence
	}
	rows, err := db.QueryContext(ctx, `WITH r AS (SELECT *, DENSE_RANK() OVER (PARTITION BY server,configuration_id ORDER BY observed_at DESC,lookup_id DESC) AS rank FROM v1_bam_registrations WHERE subject=?) SELECT lookup_id,server,configuration_id,observed_at,network_cidr,COALESCE(address,''),COALESCE(mac,''),COALESCE(name,''),COALESCE(state,'') FROM r WHERE rank=1 ORDER BY server,configuration_id,address`, subject)
	if err != nil {
		return nil, fmt.Errorf("bam: query registrations: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		l := Lookup{Subject: subject, Addresses: []Address{}}
		var at string
		var a Address
		if err = rows.Scan(&l.ID, &l.Server, &l.ConfigurationID, &at, &l.Network, &a.Address, &a.MAC, &a.Name, &a.State); err != nil {
			return nil, fmt.Errorf("bam: registration row: %w", err)
		}
		if len(lookups) == 0 || lookups[len(lookups)-1].ID != l.ID {
			l.ObservedAt, err = time.Parse(time.RFC3339Nano, at)
			if err != nil {
				return nil, fmt.Errorf("bam: observation time: %w", err)
			}
			lookups = append(lookups, l)
		}
		if a.Address != "" {
			idx := len(lookups) - 1
			lookups[idx].Addresses = append(lookups[idx].Addresses, a)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("bam: read registrations: %w", err)
	}
	if len(lookups) == 0 {
		return nil, ErrNoEvidence
	}
	for i := range lookups {
		if err := lookups[i].validateAndRedact(); err != nil {
			return nil, err
		}
	}
	return lookups, nil
}
