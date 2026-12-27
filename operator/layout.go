package operator

import (
	local "github.com/gatework/bam-cli/internal/config"
	"github.com/gatework/netops/v2/bootstrap"
)

// LayoutSpec declares the module's storage and offline configuration check.
func LayoutSpec() bootstrap.ModuleSpec {
	return bootstrap.ModuleSpec{
		Name:     "bam",
		Purposes: []bootstrap.Purpose{bootstrap.Changes},
		Validate: local.ValidateLayoutSettings,
	}
}
