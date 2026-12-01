package cli

import (
	"context"
	"errors"
	"net"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	wire "github.com/miekg/dns"
)

func TestExpandForwardCNAMEFollowsBranchesWithoutForcingDiscoveredZones(t *testing.T) {
	t.Parallel()
	var started atomic.Int64
	ready := make(chan struct{})
	lookup := func(ctx context.Context, name string) ([]string, error) {
		switch name {
		case "entry.example.test":
			return []string{"one.example.test", "two.example.test"}, nil
		case "one.example.test", "two.example.test":
			if started.Add(1) == 2 {
				close(ready)
			}
			select {
			case <-ready:
				return []string{"origin.example.test"}, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		default:
			return nil, nil
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	input := []domainTask{{Action: "forward", Name: "entry.example.test", Profile: "global", Force: true, View: 12}}
	rows, err := expandForwardCNAME(ctx, input, lookup)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for i, row := range rows {
		names = append(names, row.Name)
		if row.Force != (i == 0) || row.View != 12 || row.Profile != "global" || !row.CNAMEGroup {
			t.Fatalf("unexpected task %+v", row)
		}
	}
	if want := []string{"entry.example.test", "one.example.test", "two.example.test", "origin.example.test"}; !slices.Equal(names, want) {
		t.Fatalf("found %v, want %v", names, want)
	}
}

func TestExpandForwardCNAMERejectsLoop(t *testing.T) {
	t.Parallel()
	_, err := expandForwardCNAME(t.Context(), []domainTask{{Name: "entry.example.test"}}, func(_ context.Context, name string) ([]string, error) {
		if name == "entry.example.test" {
			return []string{"target.example.test"}, nil
		}
		return []string{"entry.example.test"}, nil
	})
	if err == nil || !strings.Contains(err.Error(), "循环") {
		t.Fatalf("expected loop error, got %v", err)
	}
}

func TestResolveCNAMEReadsOnlyTheRequestedOwner(t *testing.T) {
	t.Parallel()
	var listen net.ListenConfig
	conn, err := listen.ListenPacket(t.Context(), "udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &wire.Server{
		PacketConn: conn,
		Handler: wire.HandlerFunc(func(w wire.ResponseWriter, q *wire.Msg) {
			reply := new(wire.Msg).SetReply(q)
			reply.Answer = []wire.RR{
				&wire.CNAME{Hdr: wire.RR_Header{Name: "other.example.test.", Rrtype: wire.TypeCNAME, Class: wire.ClassINET}, Target: "ignore.example.test."},
				&wire.CNAME{Hdr: wire.RR_Header{Name: "Entry.example.test.", Rrtype: wire.TypeCNAME, Class: wire.ClassINET}, Target: "Target.example.test."},
			}
			if err := w.WriteMsg(reply); err != nil {
				t.Error(err)
			}
		}),
	}
	ready := make(chan struct{})
	server.NotifyStartedFunc = func() { close(ready) }
	done := make(chan error, 1)
	go func() { done <- server.ActivateAndServe() }()
	<-ready
	t.Cleanup(func() {
		if err := server.Shutdown(); err != nil {
			t.Error(err)
		}
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	values, err := resolveCNAME(t.Context(), "entry.example.test", conn.LocalAddr().String())
	if err != nil || !slices.Equal(values, []string{"target.example.test"}) {
		t.Fatalf("values=%v err=%v", values, err)
	}
}

func TestLookupCNAMEAcrossResolvers(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name                    string
		first, second           []string
		firstError, secondError error
		want                    []string
	}{
		{name: "fallback with no further alias", firstError: errors.New("SERVFAIL")},
		{name: "fallback finds alias", firstError: errors.New("SERVFAIL"), second: []string{"target.example.test"}, want: []string{"target.example.test"}},
		{name: "merge unique aliases", first: []string{"b.example.test", "a.example.test"}, second: []string{"b.example.test", "c.example.test"}, want: []string{"a.example.test", "b.example.test", "c.example.test"}},
		{name: "all fail", firstError: errors.New("SERVFAIL"), secondError: errors.New("REFUSED")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := lookupCNAMEAcrossResolvers(t.Context(), "entry.example.test", []string{"primary", "secondary"},
				func(_ context.Context, _, resolver string) ([]string, error) {
					if resolver == "primary" {
						return tt.first, tt.firstError
					}
					return tt.second, tt.secondError
				})
			if (err != nil) != (tt.firstError != nil && tt.secondError != nil) || !slices.Equal(got, tt.want) {
				t.Fatalf("got %v, err %v, want %v", got, err, tt.want)
			}
			if err != nil && (!strings.Contains(err.Error(), "primary") || !strings.Contains(err.Error(), "secondary")) {
				t.Fatalf("missing resolver failure details: %v", err)
			}
		})
	}
}
