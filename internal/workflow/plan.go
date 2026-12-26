package workflow

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
)

// Review binds executable intent to the actual scope and preflight observations.
// Only public input and business fields participate, never closures or credentials.
type Review struct {
	Environment     string
	Service         string
	ConfigurationID int64
	Command         string
	Arguments       []string
	Options         map[string]string
	Views           []int64
	Targets         []Target
	Steps           []Step
}

// Destructive reports whether execution would remove existing state.
func Destructive(steps []Step) bool {
	for _, s := range steps {
		if s.Destructive || strings.HasPrefix(s.Action, "delete_") {
			return true
		}
	}
	return false
}

// Digest is a comparison token, not authority to perform the operation.
func (r Review) Digest() (string, error) {
	before := make([]any, len(r.Steps))
	for i, s := range r.Steps {
		before[i] = s.Before
	}
	return Digest(struct {
		Review
		Before []any
	}{r, before})
}

// Digest encodes a deterministic, versioned review of a plan or ordered batch.
func Digest(value any) (string, error) {
	h := sha256.New()
	if err := json.NewEncoder(h).Encode(struct {
		Version int
		Plan    any
	}{1, value}); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
