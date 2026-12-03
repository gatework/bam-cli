package registration_test

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/gatework/bam-cli/registration"
	"github.com/gatework/netops/store/environment"
)

func TestCurrentRegistrationSurvivesPublicExport(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "lab.sqlite")
	const target = "192.0.2.1"
	if _, err := registration.Read(ctx, path, target); !errors.Is(err, registration.ErrNoEvidence) {
		t.Fatalf("uncaptured address: %v", err)
	}
	base := registration.Lookup{Server: "https://bam.example", Subject: target, ConfigurationID: 1,
		ObservedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), Addresses: []registration.Address{{Address: target, State: "STATIC"}}}
	for _, sample := range []registration.Lookup{
		base,
		{Server: base.Server, Subject: target, ConfigurationID: 2, ObservedAt: base.ObservedAt, Addresses: base.Addresses},
		{Server: base.Server, Subject: target, ConfigurationID: 1, ObservedAt: base.ObservedAt.Add(time.Nanosecond), Addresses: []registration.Address{}},
	} {
		if _, err := registration.Save(ctx, path, "lab", sample); err != nil {
			t.Fatal(err)
		}
	}
	dest := filepath.Join(t.TempDir(), "public.sqlite")
	if err := environment.Export(ctx, path, dest, false); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{path, dest} {
		got, err := registration.Read(ctx, p, target)
		if err != nil || len(got) != 2 {
			t.Fatalf("registrations: %+v, %v", got, err)
		}
		if got[0].Addresses == nil || len(got[0].Addresses) != 0 || got[1].Addresses[0].State != "STATIC" {
			t.Fatalf("superseded or cross-configuration registration: %+v", got)
		}
		if _, err := registration.Read(ctx, p, "192.0.2.2"); !errors.Is(err, registration.ErrNoEvidence) {
			t.Fatalf("missing evidence: %v", err)
		}
	}
}
