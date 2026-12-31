// Package operator exposes the bam-cli operator tasks to linked clients.
package operator

import (
	"context"
	"slices"
	"strings"

	domain "github.com/gatework/bam-cli/internal/cli"
	"github.com/gatework/bam-cli/internal/workflow"
	op "github.com/gatework/netops/v2/operator"
	"github.com/gatework/netops/v2/patrol"
)

// Operations returns the executable tasks and human-operated routes.
func Operations() []op.Operation {
	linked := domain.QueryRoutes()
	linked = append(linked,
		op.Route{Path: "change", Action: "plan", Effect: "collect+plan", Flags: "object object-id scope view value", Required: "object object-id scope value"},
		op.Route{Path: "change", Action: "show", Effect: "read"},
		op.Route{Path: "change", Action: "verify", Effect: "verify", ExecutionIDOnly: true},
		op.Route{Path: "change", Action: "apply", Effect: "operator_cli"},
	)
	root := domain.OperatorCommands()
	items := patrol.BindWithReview(op.Catalog(root, domain.RunOperation, linked), "bam", ReadPatrol)
	for i := range items {
		item := &items[i]
		if item.ID == "bam.dns.record.list" || item.ID == "bam.dns.record.list.refresh" {
			// The optional owner narrows a zone listing to a single name.
			fields, _ := item.InputSchema["properties"].(map[string]any)
			targets, _ := fields["targets"].(map[string]any)
			targets["maxItems"] = 1
			item.InputSchema["anyOf"] = []any{
				map[string]any{"required": []string{"targets"}},
				map[string]any{"required": []string{"zone"}},
			}
		}
		switch {
		case item.ID == "bam.change.show" || item.ID == "bam.host.status":
			// A host execution ID and a staged change digest are distinct references.
			props, _ := item.InputSchema["properties"].(map[string]any)
			if item.ID == "bam.host.status" {
				item.OutputSchema = op.ResultSchemaFor[workflow.HostStatus]()
				props["execution_id"] = map[string]any{"type": "string", "pattern": "^[a-f0-9]{32}$", "description": "Host 执行 ID"}
			} else {
				props["reference"] = map[string]any{"type": "string", "pattern": "^[a-f0-9]{64}$", "description": "计划摘要"}
			}
			validate, invoke := op.InputValidator(item.InputSchema), item.Invoke
			item.Invoke = func(ctx context.Context, input map[string]any) (map[string]any, error) {
				if err := validate(input); err != nil {
					return nil, err
				}
				return invoke(ctx, input)
			}
		case item.ID == "bam.change.apply":
			*item = item.WithManagedRunner(domain.RunOperation)
			props, _ := item.InputSchema["properties"].(map[string]any)
			props["reference"] = map[string]any{"type": "string", "pattern": "^[a-f0-9]{64}$", "x-gatework-cli-placeholder": "PLAN_ID"}
			item.Route = []string{"bam", "change", "--apply", "PLAN_ID", "--confirm", "PLAN_ID", "--no-deploy"}
			item.Usage = "bam change --apply PLAN_ID --confirm PLAN_ID --no-deploy"
			change := *item
			item.Invoke = func(ctx context.Context, input map[string]any) (map[string]any, error) {
				return op.HandoffWithArguments(change, input), ctx.Err()
			}
		case item.Effect == "operator_cli":
			*item = humanInputs(*item, root)
		case item.Effect == "read" && item.ID != "bam.patrol" && item.ID != "bam.review" && !strings.HasPrefix(item.ID, "bam.config.") && item.ID != "bam.change.show":
			// The binding injects --offline during execution. The discoverable
			// route must also describe the safe command for a human caller.
			item.Route = slices.Concat(item.Route, []string{"--offline"})
		}
	}
	return managedAccess(items)
}
