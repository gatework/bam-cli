// Package operator exposes the bam-cli operator tasks to linked clients.
package operator

import (
	domain "github.com/gatework/bam-cli/internal/cli"
	op "github.com/gatework/netops/operator"
)

// Operations returns the executable tasks and human-operated routes.
func Operations() []op.Operation {
	linked := domain.QueryRoutes()
	linked = append(linked,
		op.Route{Path: "change", Action: "plan", Effect: "collect+plan", Flags: "object object-id scope view value", Required: "object object-id scope value"},
		op.Route{Path: "change", Action: "show", Effect: "read"},
		op.Route{Path: "change", Action: "verify", Effect: "verify"},
		op.Route{Path: "change", Action: "apply", Effect: "operator_cli"},
	)
	root := domain.OperatorCommands()
	items := op.Catalog(root, domain.RunOperation, linked)
	for i, item := range items {
		if item.ID == "bam.change.apply" {
			item = item.WithManagedRunner(domain.RunOperation)
			props, _ := item.InputSchema["properties"].(map[string]any)
			props["reference"] = map[string]any{"type": "string", "pattern": "^[a-f0-9]{64}$", "x-gatework-cli-placeholder": "PLAN_ID"}
			item.Route = []string{"bam", "change", "--apply", "PLAN_ID", "--confirm", "PLAN_ID", "--no-deploy"}
			item.Usage = "bam change --apply PLAN_ID --confirm PLAN_ID --no-deploy"
			items[i] = item
		} else if item.Effect == "operator_cli" {
			items[i] = humanInputs(item, root)
		}
	}
	return managedAccess(items)
}
