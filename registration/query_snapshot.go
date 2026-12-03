package registration

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/gatework/netops/evidence"
	"github.com/gatework/netops/store/environment"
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
var ErrNoSnapshot = errors.New("尚未采集此查询，请加 --live 读取 BAM 并保存")
var fingerprint = regexp.MustCompile(`^[0-9a-f]{64}$`)
var operation = regexp.MustCompile(`^bam([.][a-z][a-z0-9-]*)+$`)
var label = regexp.MustCompile(`^[[:alnum:]_*][[:alnum:]._:/ *+-]{0,252}$`)

// PublicQueryResult projects supported resource properties. Opaque TXT data, notes,
// HTTP links, token-bearing record types and unrecognized attributes are omitted.
func PublicQueryResult(v any) (json.RawMessage, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("bam: encode query: %w", err)
	}
	var doc any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err = dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("bam: decode query: %w", err)
	}
	data, err := json.Marshal(projectValue(doc, "", ""))
	if err != nil {
		return nil, fmt.Errorf("bam: encode snapshot: %w", err)
	}
	return data, nil
}

func projectValue(v any, field, rr string) any {
	switch val := v.(type) {
	case []any:
		out := make([]any, 0, len(val))
		for _, child := range val {
			if item := projectValue(child, field, rr); item != nil {
				out = append(out, item)
			}
		}
		return out
	case map[string]any:
		out := map[string]any{}
		for _, name := range []string{"recordType", "record_type", "type"} {
			if typ, ok := val[name].(string); ok && typ != "" {
				rr = strings.ToUpper(typ)
				break
			}
		}
		for k, item := range val {
			key := strings.ToLower(strings.ReplaceAll(k, "_", ""))
			if publicField(key) {
				if value := projectValue(item, key, rr); value != nil {
					out[k] = value
				}
			}
		}
		return out
	case string:
		return publicString(val, field, rr)
	case json.Number, bool:
		return val
	}
	return nil
}

func publicString(val, field, rr string) any {
	if field == "rdata" || field == "data" || field == "value" || field == "values" {
		switch rr {
		case "A", "AAAA", "HOSTRECORD", "HOST":
			if ip, err := netip.ParseAddr(val); err == nil {
				return ip.String()
			}
			return nil
		case "CNAME", "NS", "PTR", "ALIASRECORD":
		default:
			return nil
		}
	}
	if ip, err := netip.ParseAddr(val); err == nil {
		return ip.String()
	}
	if prefix, err := netip.ParsePrefix(val); err == nil {
		return prefix.String()
	}
	if label.MatchString(val) {
		return val
	}
	return nil
}

func publicField(key string) bool {
	switch key {
	case "id", "name", "type", "state", "status", "address", "addresses", "mac", "macaddress", "range", "ranges", "start", "end", "startaddress", "endaddress", "gateway", "network", "networkcidr", "configuration", "configurationid", "resource", "records", "details", "forwarders", "absolutename", "fqdn", "recordtype", "rdata", "data", "value", "values", "ttl", "zone", "zoneid", "view", "viewid", "viewname", "viewgroup", "enabled", "servers", "serverid", "members", "interfaces", "interfaceid", "managementip", "serviceips", "publishedips", "deploymentstatus", "options", "optiontype", "assigned", "unassigned", "usage", "total", "count", "taskid", "configurationtype", "priority", "roles", "role", "roletype", "profile", "kind", "source", "forwardingoptions", "disableforchildzones", "zonedeploymentdisabled", "readonly", "optionid", "clientmatches", "entries", "parent", "interfaceref", "deploymentenabled", "primary", "secondaries":
		return true
	default:
		return false
	}
}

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
	var shot QuerySnapshot
	err := environment.Read(ctx, path, func(db *sql.DB) error {
		var exists bool
		if err := db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE name=?)", queryView).Scan(&exists); err != nil {
			return fmt.Errorf("bam: inspect saved queries: %w", err)
		}
		if !exists {
			return ErrNoSnapshot
		}
		var at, data string
		err := db.QueryRowContext(ctx, `SELECT snapshot_id,observed_at,result_json FROM v1_bam_query_snapshots WHERE server=? AND configuration_id=? AND view_sha256=? AND operation=? AND query_sha256=? ORDER BY observed_at DESC,snapshot_id DESC LIMIT 1`, q.Server, q.ConfigurationID, q.ViewDigest, q.Operation, q.QueryDigest).Scan(&shot.ID, &at, &data)
		if err != nil {
			return fmt.Errorf("bam: saved query: %w", err)
		}
		shot.At, err = time.Parse(time.RFC3339Nano, at)
		shot.Data = json.RawMessage(data)
		if err != nil {
			return fmt.Errorf("bam: query timestamp: %w", err)
		}
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, sql.ErrNoRows) {
		return shot, ErrNoSnapshot
	}
	return shot, err
}
