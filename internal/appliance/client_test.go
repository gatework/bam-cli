package appliance_test

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/gatework/bam"
	"github.com/gatework/bam-cli/internal/appliance"
	"github.com/gatework/bam-cli/internal/config"
	"github.com/gatework/netops/v2/bootstrap"
)

func openFixtureClient(t *testing.T, handler http.Handler) *bam.Client {
	t.Helper()
	path := filepath.Join(t.TempDir(), "deployment.env")
	if err := os.WriteFile(path, []byte("BAM_BEARER_TOKEN=pinned-fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, err := bootstrap.WithCredentialFile(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer pinned-fixture" {
			t.Error("request did not use the pinned credential")
		}
		w.Header().Set("Content-Type", "application/hal+json")
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	conn, err := appliance.Open(ctx, config.BAM{URL: server.URL, ConfigurationID: 1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := conn.Close(t.Context()); err != nil {
			t.Error(err)
		}
	})
	return conn.Client
}

func TestIfMatchAppliesOnlyToReviewedWrite(t *testing.T) {
	t.Setenv("BAM_API_TOKEN", "ambient-fixture")
	var reads, writes atomic.Int32
	client := openFixtureClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			reads.Add(1)
			if r.Header.Get("If-Match") != "" {
				t.Error("condition leaked to a read")
			}
			w.Header().Set("ETag", `"v1"`)
			fmt.Fprint(w, `{"id":1,"type":"IPv4Network"}`)
		case http.MethodPut:
			writes.Add(1)
			if r.Header.Get("If-Match") != `"v1"` || r.Header.Get("X-BCN-Change-Control-Comment") != "review" {
				t.Error("missing condition or comment")
			}
			w.WriteHeader(http.StatusPreconditionFailed)
		default:
			t.Errorf("unexpected method %s", r.Method)
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	items := bam.NewCollection[bam.Document](client, "networks")
	doc, tag, err := items.DocumentWithETag(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	_, err = items.Replace(t.Context(), 1, doc, bam.WithIfMatch(tag), bam.WithChangeControlComment("review"))
	if api, ok := errors.AsType[*bam.APIError](err); !ok || api.StatusCode != http.StatusPreconditionFailed {
		t.Fatalf("unexpected conditional write error %v", err)
	}
	if _, err := items.Get(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	if reads.Load() != 2 || writes.Load() != 1 {
		t.Fatalf("reads %d, writes %d", reads.Load(), writes.Load())
	}
}

func TestPartialResponseNeverCompletesEdit(t *testing.T) {
	t.Parallel()
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		t.Run(method, func(t *testing.T) {
			t.Parallel()
			var puts atomic.Int32
			client := openFixtureClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPut {
					puts.Add(1)
				}
				if r.Method == method {
					w.WriteHeader(http.StatusPartialContent)
				}
				fmt.Fprint(w, `{"id":1,"type":"IPv4Network"}`)
			}))
			items := bam.NewCollection[bam.Document](client, "networks")
			_, err := items.Update(t.Context(), 1, func(d bam.Document) error { return d.Set("name", "test") })
			want := int32(0)
			if method == http.MethodPut {
				want = 1
			}
			if _, ok := errors.AsType[*bam.ProtocolError](err); !ok || puts.Load() != want {
				t.Fatalf("PUTs = %d, error = %v", puts.Load(), err)
			}
		})
	}
}
