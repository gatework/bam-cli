package registration_test

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/gatework/bam-cli/registration"
	"github.com/gatework/netops/v2/store/environment"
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

func TestRegistrationPublishesOnlyMatchingPublicAllocations(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "lab.sqlite")
	const mac = "02:00:00:00:00:20"
	l := registration.Lookup{
		Server: "https://bam.example", Subject: mac, ConfigurationID: 1, ObservedAt: time.Now(),
		Addresses: []registration.Address{
			{Address: "192.0.2.1", State: "DHCP_FREE", Name: "机房 1"},
			{Address: "192.0.2.2", MAC: mac, State: "DHCP_RESERVED", Name: "https://example.test/private"},
		},
	}
	saved, err := registration.Save(ctx, path, "lab", l)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Addresses[1].Name != "" || l.Addresses[1].Name == "" || saved.Addresses[0].Name != "机房 1" {
		t.Errorf("public result or original input changed: saved=%+v original=%+v", saved, l)
	}
	l.Addresses[1].MAC = "02:00:00:00:00:21"
	l.ObservedAt = l.ObservedAt.Add(time.Second)
	if _, err := registration.Save(ctx, path, "lab", l); err == nil {
		t.Error("accepted wrong MAC")
	}
	l.Subject = "192.0.2.99"
	if _, err := registration.Save(ctx, path, "lab", l); err == nil {
		t.Error("accepted wrong IP")
	}
	rows, err := registration.Read(ctx, path, mac)
	if err != nil || len(rows) != 1 || rows[0].ID != saved.ID || len(rows[0].Addresses) != 2 || rows[0].Addresses[1].Name != "" {
		t.Fatalf("bad public lookup: %+v %v", rows, err)
	}
}
