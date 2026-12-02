package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	wire "github.com/miekg/dns"
	"github.com/spf13/cobra"

	"github.com/gatework/bam"
	"github.com/gatework/bam-cli/internal/config"
	"github.com/gatework/bam/deployment"
	"github.com/gatework/bam/dns"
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

func TestExplicitForwardCNAMEGroupPreflight(t *testing.T) {
	t.Parallel()
	const alias, target, other = "alias.example.test", "target.example.test", "other.example.test"
	for _, tc := range []struct {
		name, fail string
		hasEdge    bool
	}{
		{"target fails", target, true},
		{"unrelated root fails in same group", other, true},
		{"independent roots", target, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			roots := domainTasks("forward", []string{alias, target, other})
			roots[1].Force = true
			tasks, err := expandForwardCNAME(t.Context(), roots, func(_ context.Context, name string) ([]string, error) {
				if tc.hasEdge && name == alias {
					return []string{target}, nil
				}
				return nil, nil
			})
			if err != nil || len(tasks) != len(roots) || !tasks[1].Force {
				t.Fatalf("explicit roots %v, err %v", tasks, err)
			}

			var zones, deployments atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/api/v2/zones":
					if strings.Contains(r.URL.Query().Get("filter"), tc.fail) {
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					fmt.Fprint(w, `{"count":0,"data":[]}`)
				case r.Method == http.MethodPost && r.URL.Path == "/api/v2/views/10/zones":
					var spec dns.ZoneSpec
					if err := json.NewDecoder(r.Body).Decode(&spec); err != nil {
						t.Error(err)
					}
					fmt.Fprintf(w, `{"id":%d,"type":"Zone","name":%q,"absoluteName":%q,"view":{"id":10}}`,
						90+zones.Add(1), spec.AbsoluteName, spec.AbsoluteName)
				case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/deploymentRoles"):
					fmt.Fprint(w, `{"id":70,"type":"DNSDeploymentRole"}`)
				case r.Method == http.MethodPost && r.URL.Path == "/api/v2/servers/200/deployments":
					deployments.Add(1)
					fmt.Fprint(w, `{"id":80,"type":"FullDeployment","state":"QUEUED"}`)
				default:
					t.Errorf("unexpected %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()
			client, err := bam.New(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			api := &session{client: client, forward: newForwardMetadata()}
			api.forward.views[10] = dns.View{ID: 10}
			api.forward.interfaces[102] = deployment.Interface{ID: 102, Type: "NetworkInterface"}
			api.forward.resolvers = []deployment.Interface{{ID: 101, Type: "NetworkInterface"}}
			api.forward.targets = []deploymentTarget{{ServerID: 200}}
			api.settings.DNS.ForwardProfiles = map[string]config.ForwardProfile{"global": {Primary: 102}}
			cmd := &cobra.Command{Use: "forward"}
			cmd.SetContext(t.Context())
			cmd.SetOut(io.Discard)
			opts := &options{json: true, quiet: true}
			opts.forwardOutput = newForwardOutput(cmd, opts, "global")
			plan := preset{forward: true, profile: "global", views: []int64{10}}
			err = runForwardGroup(cmd, opts, &commandSession{api: api}, plan, tasks)
			wantZones, wantDeployments := int64(2), int64(1)
			if tc.hasEdge {
				wantZones, wantDeployments = 0, 0
			}
			if err == nil || zones.Load() != wantZones || deployments.Load() != wantDeployments {
				t.Fatalf("zones %d, deployments %d, err %v", zones.Load(), deployments.Load(), err)
			}
		})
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
