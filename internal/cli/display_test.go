package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/gatework/bam"
)

type unavailableTransport struct{ err error }

func (tr unavailableTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, tr.err
}

func TestDisplayErrorOmitsBAMQuery(t *testing.T) {
	t.Parallel()
	const marker = "private-filter"
	hc := &http.Client{Transport: unavailableTransport{errors.New("network failure")}}
	client, err := bam.New("https://example.test", bam.WithHTTPClient(hc))
	if err != nil {
		t.Fatal(err)
	}
	_, err = bam.NewCollection[bam.Resource](client, "views").Page(t.Context(), bam.ListOptions{Filter: marker})
	urlErr, ok := errors.AsType[*url.Error](err)
	if !ok || !strings.Contains(urlErr.URL, marker) {
		t.Fatalf("missing original query in underlying error: %v", err)
	}
	if got := displayError(err); got == "" || strings.Contains(got, marker) {
		t.Fatalf("expected safe diagnostic, got %q", got)
	}
	canceled := &url.Error{Op: "Get", URL: urlErr.URL, Err: context.Canceled}
	if got := displayError(fmt.Errorf("lookup: %w", canceled)); got != "操作已取消" {
		t.Fatalf("lost cancellation diagnostic: %q", got)
	}
}
