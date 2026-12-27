package registration_test

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gatework/bam-cli/registration"
	"github.com/gatework/netops/v2/evidence"
)

func TestPublicationsIdentifyCommittedRows(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "lab.sqlite")
	const subject = "192.0.2.17"
	q := registration.QueryScope{
		Server: "https://bam.example", ConfigurationID: 1,
		ViewDigest: strings.Repeat("a", 64), Operation: "bam.dns.lookup", QueryDigest: strings.Repeat("b", 64),
	}
	var observed []string
	ctx = evidence.ObservePublications(ctx, func(module, field, id string) {
		if module != "bam" || id == "" {
			t.Fatalf("unexpected publication: %q %q %q", module, field, id)
		}
		switch field {
		case "lookup_id":
			found, err := registration.Read(t.Context(), path, subject)
			if err != nil || len(found) != 1 || found[0].ID != id {
				t.Fatalf("lookup publication preceded persistence: %v, %v", found, err)
			}
		case "snapshot_id":
			found, err := registration.ReadQuery(t.Context(), path, q)
			if err != nil || found.ID != id {
				t.Fatalf("query publication preceded persistence: %v, %v", found, err)
			}
		default:
			t.Fatalf("unexpected publication field %q", field)
		}
		observed = append(observed, id)
	})
	lookup := registration.Lookup{Server: q.Server, Subject: subject, ConfigurationID: 1, ObservedAt: time.Now().UTC()}
	saved, err := registration.Save(ctx, path, "lab", lookup)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := registration.SaveQuery(ctx, path, "lab", q, []any{})
	if err != nil {
		t.Fatal(err)
	}
	lookup.Addresses = []registration.Address{{Address: subject}, {Address: subject}}
	if _, err := registration.Save(ctx, path, "lab", lookup); err == nil {
		t.Fatal("duplicate addresses should roll back the lookup")
	}
	if !slices.Equal(observed, []string{saved.ID, snapshot.ID}) {
		t.Fatalf("publication IDs differ from committed rows: %v", observed)
	}
}
