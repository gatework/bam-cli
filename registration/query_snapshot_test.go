package registration_test

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gatework/bam-cli/registration"
	"github.com/gatework/netops/v2/store/environment"
)

func TestQuerySnapshotScopeAndPublicFields(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "lab.sqlite")
	q := registration.QueryScope{Server: "https://api.example", ConfigurationID: 1, ViewDigest: strings.Repeat("a", 64), Operation: "bam.dns.lookup", QueryDigest: strings.Repeat("b", 64)}
	items := []map[string]any{{"name": "app.example", "type": "A", "rdata": "192.0.2.2", "api_token": "sensitive-token"}, {"name": "app.example", "type": "TXT", "rdata": "sensitive-challenge", "_links": map[string]string{"url": "https://sensitive-query/"}}, {"type": "GenericRecord", "recordType": "TXT", "rdata": "192.0.2.241"}}
	if _, err := registration.SaveQuery(t.Context(), path, "lab", q, items); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "public.sqlite")
	if err := environment.Export(t.Context(), path, dest, false); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{path, dest} {
		shot, err := registration.ReadQuery(t.Context(), p, q)
		if err != nil || strings.Contains(string(shot.Data), "sensitive") || strings.Contains(string(shot.Data), "192.0.2.241") || !strings.Contains(string(shot.Data), "192.0.2.2") {
			t.Fatalf("saved fields %s: %v", shot.Data, err)
		}
		other := q
		other.ViewDigest = strings.Repeat("c", 64)
		if _, err := registration.ReadQuery(t.Context(), p, other); !errors.Is(err, registration.ErrNoSnapshot) {
			t.Fatalf("view crossed: %v", err)
		}
	}
}

func TestReadQueryRechecksOlderSnapshots(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "lab.sqlite")
	q := registration.QueryScope{Server: "https://example.test", ConfigurationID: 1, ViewDigest: strings.Repeat("a", 64), Operation: "bam.dns.lookup", QueryDigest: strings.Repeat("b", 64)}
	ctx := t.Context()
	full, err := registration.SaveQuery(ctx, path, "lab", q, []any{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registration.SaveQuery(ctx, path, "lab", q, nil); err == nil {
		t.Error("published null query")
	}
	db, err := environment.OpenDomainWriter(ctx, path, "lab")
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.ExecContext(ctx, `UPDATE bam_query_snapshots SET result_json=?`, `[{"id":7,"type":"TXT","value":"private","note":"private","name":"https://example.test/private"}]`)
	if err = errors.Join(err, db.Close()); err != nil {
		t.Fatal(err)
	}
	shot, err := registration.ReadQuery(ctx, path, q)
	if err != nil || shot.ID != full.ID || strings.Contains(string(shot.Data), "private") || !strings.Contains(string(shot.Data), `"id":7`) {
		t.Fatalf("replayed untrusted content %s: %v", shot.Data, err)
	}
}
