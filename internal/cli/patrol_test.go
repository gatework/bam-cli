package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/gatework/bam-cli/internal/config"
	"github.com/gatework/bam-cli/registration"
	"github.com/gatework/netops/v2/bootstrap"
	"github.com/gatework/netops/v2/patrol"
	"github.com/gatework/netops/v2/store/environment"
	"github.com/gatework/netops/v2/term"
)

func TestPatrolSavedDNSIsolation(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GATEWORK_HOME", root)
	t.Setenv("GATEWORK_ENVIRONMENT", "lab")
	t.Setenv("BAM_CONFIG", filepath.Join(root, "other.yml"))
	env := bootstrap.Env{App: "bam", Environ: bootstrap.Environ(os.Environ())}
	dir := filepath.Join(env.Paths("lab").Config(), "bam")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(path, body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(root, "gatework.yml"), "layout_version: 4\n")
	write(filepath.Join(filepath.Dir(dir), "environment.yml"), "inventory: devices.yml\n")
	write(env.Paths("lab").ConfigFile(), "bam: {url: https://example.test, configuration_id: 1}\ndns: {default_view: 10}\n")
	path, err := environment.Path(env.DatabaseTarget("lab"), "lab")
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	q := patrol.Query{Module: "bam", Environment: "lab", Layout: env, Path: path, Now: time.Now().UTC()}
	report, err := ReadPatrol(ctx, q)
	if err != nil || !slices.Contains(report.Gaps, "dns_not_observed") {
		t.Fatalf("empty patrol: %+v %v", report, err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("opened a writer %v", err)
	}
	cfg, _, err := config.LoadEnvironment(ctx, env.Paths("lab").ConfigFile(), "lab")
	if err != nil {
		t.Fatal(err)
	}
	const target = "targets:\n  - name: private-app\n    domain: app.example.test\n    view: 10\n    expected: [192.0.2.10]\n"
	watchPath := filepath.Join(dir, "patrol.yml")
	write(watchPath, target)
	watch := dnsWatch{Domain: "app.example.test", View: 10}
	scope, err := watch.scope(cfg)
	if err != nil {
		t.Fatal(err)
	}
	put := func(ip string) registration.QuerySnapshot {
		t.Helper()
		shot, err := registration.SaveQuery(ctx, path, "lab", scope, []domainLookup{{Name: watch.Domain, ViewID: 10, Records: []domainRecord{{Kind: "A", Value: ip}}}})
		if err != nil {
			t.Fatal(err)
		}
		return shot
	}
	a, b := put("192.0.2.10"), put("192.0.2.11")
	q.Now = b.At.Add(time.Minute)
	report, err = ReadPatrol(ctx, q)
	if err != nil || report.Checked != 1 || report.Before != "" || report.After != b.ID || report.Comparable || report.Items[0].Change != "incomparable" || report.Items[0].Status != "fail" {
		t.Fatalf("pair: %+v %v", report, err)
	}
	var out, diag bytes.Buffer
	code := Run(ctx, []string{"patrol", "--json"}, &out, &diag)
	var doc struct {
		Schema, Operation string
		Result            patrol.Page
	}
	if code != term.ExitStatus("partial") || json.Unmarshal(out.Bytes(), &doc) != nil || doc.Schema != term.OperationSchema || doc.Operation != "bam.patrol" || doc.Result.Failures != 1 || diag.Len() != 0 {
		t.Fatalf("cli: %d %s %s", code, out.String(), diag.String())
	}
	c := put("192.0.2.10")
	q.Now = c.At.Add(time.Minute)
	q.Before, q.After = b.ID, c.ID
	q.Assistant = true
	report, err = ReadPatrol(ctx, q)
	data, _ := json.Marshal(report)
	if err != nil || !report.Comparable || report.Items[0].Change != "resolved" || strings.Contains(string(data), "private") || strings.Contains(string(data), "192.0.2") || strings.Contains(string(data), "example.test") {
		t.Fatalf("recovery %s: %v", data, err)
	}
	q.Before, q.After = a.ID, b.ID
	report, err = ReadPatrol(ctx, q)
	if err != nil || report.Items[0].Change != "new" {
		t.Fatalf("pinned %+v %v", report, err)
	}
	t.Run("replay protects original expectations", func(t *testing.T) {
		defer write(watchPath, target)
		review := func(flags ...string) patrol.ReviewPage {
			t.Helper()
			var out, diag bytes.Buffer
			args := []string{"review", "--json", "--before", a.ID, "--after", b.ID}
			rc := Run(ctx, append(args, flags...), &out, &diag)
			var doc struct{ Result patrol.ReviewPage }
			if err := json.Unmarshal(out.Bytes(), &doc); err != nil || diag.Len() != 0 || strings.Contains(out.String(), "192.0.2.") {
				t.Fatalf("review %d failed or exposed watch criteria: %v %s", rc, err, diag.String())
			}
			return doc.Result
		}
		p := review()
		if len(p.Items) != 1 || p.Items[0].Basis == "" || p.CurrentFailures != 1 || p.Items[0].Change != "new" {
			t.Fatal(p)
		}
		original := p.Items[0]
		fixed := []string{"--subject-key", original.SubjectKey, "--basis", original.Basis}
		if p := review(fixed...); len(p.Items) != 1 || p.Items[0].DecisionMode != "matched_conditions" {
			t.Fatal(p)
		}
		write(watchPath, strings.Replace(target, "192.0.2.10", "192.0.2.11", 1))
		if p := review(fixed...); len(p.Items) != 0 || len(p.Reports) != 1 || !slices.Contains(p.Reports[0].Gaps, "review_basis_changed") {
			t.Fatalf("expected value change silently replayed: %+v", p)
		}
		if p := review("--subject-key", original.SubjectKey); len(p.Items) != 1 || p.Items[0].DecisionMode != "current_conditions" || p.Items[0].Change != "resolved" || p.Items[0].Service.Status != "not_verified" {
			t.Fatal("re-evaluation changed the service layer", p)
		}
	})
	q.Before, q.After = b.ID, a.ID
	report, err = ReadPatrol(ctx, q)
	if err != nil || report.Comparable || report.Checked != 0 {
		t.Fatalf("reversed %+v %v", report, err)
	}
	q.Before, q.After = "", ""
	write(watchPath, target+strings.Replace(strings.TrimPrefix(target, "targets:\n"), "10\n", "11\n", 1))
	report, err = ReadPatrol(ctx, q)
	if err != nil || report.Checked != 2 || report.Comparable || report.Items[1].Status != "unknown" || !slices.Contains(report.Gaps, "query_history_incomplete") {
		t.Fatalf("cross-view %+v %v", report, err)
	}
	t.Run("pinned observations do not cover the second view", func(t *testing.T) {
		pair := q
		pair.Before, pair.After = a.ID, b.ID
		got, e := ReadPatrol(ctx, pair)
		if e != nil || !got.Comparable || len(got.Items) != 2 || got.Items[0].Change != "new" || got.Items[1].Status != "unknown" || !got.Items[1].Unobserved || !slices.Contains(got.Gaps, "query_history_incomplete") {
			t.Fatalf("missing scope hidden: %+v %v", got, e)
		}
	})
	write(watchPath, target+strings.TrimPrefix(target, "targets:\n"))
	if _, err = ReadPatrol(ctx, q); err == nil {
		t.Fatal("duplicate accepted")
	}
	write(watchPath, "# no targets\n")
	report, err = ReadPatrol(ctx, q)
	if err != nil || !report.ObservedAt.Equal(c.At) || report.Checked != 0 || report.Comparable {
		t.Fatalf("without targets %+v %v", report, err)
	}
	t.Run("last failed query cannot promote the saved answer", func(t *testing.T) {
		write(watchPath, target)
		cmd := &cobra.Command{}
		cmd.SetContext(t.Context())
		o := &options{}
		run := func(_ *cobra.Command, _ []string) error {
			return o.observation.record([]domainLookup{{Name: watch.Domain, ViewID: 10, Records: []domainRecord{{Kind: "A", Value: "192.0.2.10"}}}})
		}
		if err := o.refreshQuery(cmd, nil, run, path, "lab", scope); err != nil {
			t.Fatal(err)
		}
		current := q
		current.Now = time.Now().UTC()
		good, err := ReadPatrol(t.Context(), current)
		if err != nil || len(good.Items) != 1 || good.Items[0].Status != "pass" || len(good.Items[0].Gaps) > 0 || good.Coverage["latest_success"] != 1 {
			t.Fatalf("success: %+v %v", good, err)
		}
		lost := errors.New("lost response")
		run = func(_ *cobra.Command, _ []string) error { return lost }
		if err := o.refreshQuery(cmd, nil, run, path, "lab", scope); !errors.Is(err, lost) {
			t.Fatal(err)
		}
		current.Now = time.Now().UTC()
		latest, err := ReadPatrol(t.Context(), current)
		if err != nil || latest.After != good.After || len(latest.Items) != 1 || !slices.Contains(latest.Items[0].Gaps, "latest_attempt_failed") || latest.Coverage["latest_attempt_failed"] != 1 {
			t.Fatalf("failure hidden: %+v %v", latest, err)
		}
	})
}

func TestPatrolDNSValues(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ rr, expected, kind, value, status string }{
		{"A", "192.0.2.10", "Host", "2001:db8::1、192.0.2.10、192.0.2.10", "pass"},
		{"AAAA", "2001:db8::1", "Host", "2001:db8::1、192.0.2.10", "pass"},
		{"CNAME", "app.example.test.", "AliasRecord", "APP.EXAMPLE.TEST", "pass"},
		{"A", "192.0.2.10", "A", "invalid", "unknown"},
		{"A", "192.0.2.10", "A", "192.0.2.11", "fail"},
	} {
		w := dnsWatch{Name: "name", Domain: "test.example", Type: tc.rr, Expected: []string{tc.expected}, View: 1}
		if err := w.normalize(); err != nil {
			t.Fatal(err)
		}
		data, _ := json.Marshal([]domainLookup{{Name: w.Domain, ViewID: 1, Records: []domainRecord{{Kind: tc.kind, Value: tc.value}}}})
		at := time.Now()
		shots := []registration.QuerySnapshot{{At: at, Data: data}}
		if got := w.inspect(shots, at, time.Minute); got.Status != tc.status {
			t.Errorf("%+v got %+v", tc, got)
		}
		for _, clock := range []time.Time{at.Add(2 * time.Minute), at.Add(-1 * time.Second)} {
			if got := w.inspect(shots, clock, time.Minute); got.Status != "unknown" {
				t.Fatalf("untrusted clock %+v", got)
			}
		}
	}
}
