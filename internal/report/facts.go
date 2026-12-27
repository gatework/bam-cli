package report

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"

	"github.com/gatework/netops/v2/term"
)

// WriteFacts prints public snapshot fields deterministically, preserving large IDs.
func WriteFacts(w io.Writer, raw json.RawMessage) error {
	var v any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return fmt.Errorf("bam: read public fields: %w", err)
	}
	return writeFact(w, "", v)
}

func writeFact(w io.Writer, indent string, v any) error {
	switch x := v.(type) {
	case []any:
		if len(x) == 0 {
			return term.Printf(w, "%s无记录\n", indent)
		}
		for _, item := range x {
			if err := writeFact(w, indent+"  ", item); err != nil {
				return err
			}
		}
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(x)) {
			if err := term.Printf(w, "%s%s ", indent, term.SingleLine(k)); err != nil {
				return err
			}
			if err := writeFact(w, indent+"  ", x[k]); err != nil {
				return err
			}
		}
	default:
		return term.Printf(w, "%s\n", term.SingleLine(fmt.Sprint(v)))
	}
	return nil
}
