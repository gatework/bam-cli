package cli

import (
	"net/http"
	"strings"
)

type stagedTagKey struct{}
type stagedTagTransport struct{ base http.RoundTripper }

func (t stagedTagTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if dst, ok := req.Context().Value(stagedTagKey{}).(*string); ok && err == nil && resp.StatusCode == http.StatusOK {
		*dst = resp.Header.Get("ETag")
	}
	return resp, err
}

// A single strong entity tag can be bound to the subsequent If-Match write.
func strongTag(tag string) bool {
	if len(tag) < 2 || len(tag) > 256 || tag[0] != '"' || tag[len(tag)-1] != '"' {
		return false
	}
	return !strings.ContainsFunc(tag[1:len(tag)-1], func(r rune) bool { return r < 0x21 || r == '"' || r > 0x7e })
}
