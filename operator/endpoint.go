package operator

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"

	op "github.com/gatework/netops/operator"
)

// OperationsForEnvironment exposes BAM tasks against the server's selected evidence
// database. BAM server settings are resolved by the CLI. No task accepts an artifact.
func OperationsForEnvironment(environment, _ string) []op.Operation {
	environment = cmp.Or(environment, "default")
	items := Operations()
	for i := range items {
		items[i] = bindEnvironment(items[i], environment)
	}
	return managedAccess(items)
}

func bindEnvironment(item op.Operation, environment string) op.Operation {
	// The original binding retains its full schema to validate the injected flag.
	properties, _ := item.InputSchema["properties"].(map[string]any)
	properties = maps.Clone(properties)
	delete(properties, "environment")
	item.InputSchema["properties"] = properties

	if item.Effect == "operator_cli" {
		// Keep the native usage, including required operands that the operator supplies.
		item.Route = slices.Insert(item.Route, 1, "--environment", environment)
		item.Usage = strings.Replace(item.Usage, "bam ", "bam --environment "+environment+" ", 1)
	}

	invoke := item.Invoke
	item.Invoke = func(ctx context.Context, input map[string]any) (map[string]any, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if _, supplied := input["environment"]; supplied {
			return nil, errors.New("bam: the endpoint selects the environment")
		}
		if item.Effect == "operator_cli" {
			return op.HandoffWithArguments(item, input), nil
		}
		args := map[string]any{"environment": environment}
		maps.Copy(args, input)
		doc, err := invoke(ctx, args)
		if err != nil {
			return nil, err
		}
		return doc, bindRefresh(doc, input)
	}
	return item
}

// A cache miss points to the same query with collect permission. Supply all of
// its original filters so clients can replay it directly at this endpoint.
func bindRefresh(doc, input map[string]any) error {
	actions, _ := doc["next_actions"].([]any)
	for _, value := range actions {
		action, _ := value.(map[string]any)
		id, _ := action["operation"].(string)
		if !strings.HasSuffix(id, ".refresh") {
			continue
		}
		args := map[string]any{}
		maps.Copy(args, input)
		action["arguments"] = args
		// The CLI includes the same suggestion in the evidence describing the miss.
		var evidence map[string]any
		raw, _ := doc["evidence"].(json.RawMessage)
		if err := json.Unmarshal(raw, &evidence); err != nil {
			return err
		}
		evidence["next_action"] = action
		doc["evidence"] = evidence
	}
	return nil
}
