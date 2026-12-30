package registration

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/store/environment"
)

// QueryScope names a BAM endpoint, effective configuration/view, operation and normalized query.
// The caller supplies SHA-256 fingerprints of the query and configured view scope.
type QueryScope struct {
	Server, ViewDigest, Operation, QueryDigest string
	ConfigurationID                            int64
}

// QuerySnapshot contains the allowlisted public fields of a successful BAM read.
type QuerySnapshot struct {
	ID   string          `json:"snapshot_id"`
	At   time.Time       `json:"observed_at"`
	Data json.RawMessage `json:"result"`
}

// ErrNoSnapshot means the selected BAM query has no successful saved observation.
var ErrNoSnapshot = errors.New("尚未采集此查询，请去掉 --offline 读取 BAM 并保存")
var fingerprint = regexp.MustCompile(`^[0-9a-f]{64}$`)
var operation = regexp.MustCompile(`^bam([.][a-z][a-z0-9-]*)+$`)

const queryView = "v1_bam_query_snapshots"
const querySchema = `CREATE TABLE IF NOT EXISTS bam_query_snapshots(snapshot_id TEXT PRIMARY KEY, server TEXT NOT NULL, configuration_id INTEGER NOT NULL, view_sha256 TEXT NOT NULL, operation TEXT NOT NULL, query_sha256 TEXT NOT NULL, observed_at TEXT NOT NULL, result_json TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS bam_query_latest ON bam_query_snapshots(server,configuration_id,view_sha256,operation,query_sha256,observed_at);
CREATE VIEW IF NOT EXISTS v1_bam_query_snapshots AS SELECT snapshot_id,server,configuration_id,view_sha256,operation,query_sha256,observed_at,result_json FROM bam_query_snapshots;`

// A managed service identity can be a hostname or an HTTP origin.
func validServer(server string) bool {
	if !strings.Contains(server, "://") {
		server = "//" + server
	}
	u, err := url.Parse(server)
	return err == nil && (u.Scheme == "" || u.Scheme == "https" || u.Scheme == "http") && u.Hostname() != "" && u.User == nil && u.Path == "" && u.RawQuery == "" && !u.ForceQuery && u.Fragment == ""
}

// SaveQuery records a sanitized result and its precise scope in a transaction.
func SaveQuery(ctx context.Context, path, name string, q QueryScope, value any) (QuerySnapshot, error) {
	if !validServer(q.Server) || q.ConfigurationID <= 0 || !operation.MatchString(q.Operation) || !fingerprint.MatchString(q.QueryDigest) || !fingerprint.MatchString(q.ViewDigest) {
		return QuerySnapshot{}, errors.New("bam: invalid saved query scope")
	}
	data, err := PublicQueryResult(value)
	if err != nil {
		return QuerySnapshot{}, err
	}
	shot := QuerySnapshot{ID: rand.Text(), At: time.Now().UTC(), Data: data}
	db, err := environment.OpenWriter(ctx, path, name)
	if err != nil {
		return QuerySnapshot{}, err
	}
	err = db.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, querySchema); err != nil {
			return fmt.Errorf("bam: initialize queries: %w", err)
		}
		if err := environment.RegisterProjection(ctx, tx, queryView, "snapshot_id TEXT", "server TEXT", "configuration_id INTEGER", "view_sha256 TEXT", "operation TEXT", "query_sha256 TEXT", "observed_at TEXT", "result_json TEXT"); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "INSERT INTO bam_query_snapshots VALUES(?,?,?,?,?,?,?,?)", shot.ID, q.Server, q.ConfigurationID, q.ViewDigest, q.Operation, q.QueryDigest, shot.At.Format("2006-01-02T15:04:05.000000000Z"), string(data))
		if err != nil {
			return fmt.Errorf("bam: save query: %w", err)
		}
		return nil
	})
	if err == nil {
		evidence.Published(ctx, "bam", "snapshot_id", shot.ID)
	}
	return shot, errors.Join(err, db.Close())
}

// ReadQuery returns the newest completed response within the same view and query.
func ReadQuery(ctx context.Context, path string, q QueryScope) (QuerySnapshot, error) {
	return Reader{Path: path}.ReadQuery(ctx, q)
}

// ReadQuery checks the database identity before selecting a snapshot by scope.
func (r Reader) ReadQuery(ctx context.Context, q QueryScope) (QuerySnapshot, error) {
	shots, err := r.QuerySnapshots(ctx, q, "", "")
	if err != nil {
		return QuerySnapshot{}, err
	}
	return shots[0], nil
}

// QuerySnapshots returns only the latest successful query unless the caller
// explicitly pins a chronological pair. A missing reference never falls back
// to an unrelated observation. The newest result comes first.
func (r Reader) QuerySnapshots(ctx context.Context, q QueryScope, before, after string) ([]QuerySnapshot, error) {
	if (before == "") != (after == "") || before != "" && before == after {
		return nil, ErrNoSnapshot
	}
	var shots []QuerySnapshot
	err := r.read(ctx, func(db *sql.DB) error {
		if err := requireQueryView(ctx, db); err != nil {
			return err
		}
		const selectSnapshot = `SELECT snapshot_id,observed_at,result_json FROM v1_bam_query_snapshots
 WHERE server=? AND configuration_id=? AND view_sha256=? AND operation=? AND query_sha256=?`
		stmt := selectSnapshot + ` ORDER BY observed_at DESC,snapshot_id DESC LIMIT 1`
		args := []any{q.Server, q.ConfigurationID, q.ViewDigest, q.Operation, q.QueryDigest}
		if after != "" {
			stmt = selectSnapshot + ` AND snapshot_id IN (?,?) ORDER BY observed_at DESC,snapshot_id DESC LIMIT 2`
			args = append(args, before, after)
		}
		rows, err := db.QueryContext(ctx, stmt, args...)
		if err != nil {
			return fmt.Errorf("bam: saved query: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var shot QuerySnapshot
			var at, data string
			if err := rows.Scan(&shot.ID, &at, &data); err != nil {
				return err
			}
			shot.At, err = time.Parse(time.RFC3339Nano, at)
			if err != nil {
				return fmt.Errorf("bam: query timestamp: %w", err)
			}
			// Older snapshots may have used a broader list of public fields.
			shot.Data, err = PublicQueryResult(json.RawMessage(data))
			if err != nil {
				return err
			}
			shots = append(shots, shot)
		}
		return rows.Err()
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNoSnapshot
	}
	if err != nil {
		return nil, err
	}
	if len(shots) == 0 || after != "" && (len(shots) != 2 || shots[0].ID != after || shots[1].ID != before || !shots[0].At.After(shots[1].At)) {
		return nil, ErrNoSnapshot
	}
	return shots, nil
}

func requireQueryView(ctx context.Context, db *sql.DB) error {
	var exists bool
	if err := db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE name=?)", queryView).Scan(&exists); err != nil {
		return fmt.Errorf("bam: inspect saved queries: %w", err)
	}
	if !exists {
		return ErrNoSnapshot
	}
	return nil
}

// LatestQueryTime reports only the latest successful observation time in this
// service, configuration, operation and view. It cannot establish DNS health.
func (r Reader) LatestQueryTime(ctx context.Context, q QueryScope) (time.Time, error) {
	var at string
	err := r.read(ctx, func(db *sql.DB) error {
		if err := requireQueryView(ctx, db); err != nil {
			return err
		}
		return db.QueryRowContext(ctx, `SELECT observed_at FROM v1_bam_query_snapshots
 WHERE server=? AND configuration_id=? AND view_sha256=? AND operation=? ORDER BY observed_at DESC LIMIT 1`,
			q.Server, q.ConfigurationID, q.ViewDigest, q.Operation).Scan(&at)
	})
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, ErrNoSnapshot
	}
	if err != nil {
		return time.Time{}, err
	}
	return time.Parse(time.RFC3339Nano, at)
}
