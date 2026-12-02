package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"reflect"
	"strings"

	"chatgpt2api/internal/service"
	"chatgpt2api/internal/util"
)

func sub2APIDecodeBillingJSON(data []byte) (map[string]any, error) {
	var result map[string]any
	if err := json.Unmarshal(data, &result); err != nil {
		return nil, err
	}
	// Keep float64 for ordinary numbers. Billing credits and task/account
	// identities need their original decimal digits for exact checks and lookup.
	var exact map[string]any
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(&exact); err != nil {
		return nil, err
	}
	sub2APIRestoreBillingNumbers(result, exact, 0, true)
	return result, nil
}

func sub2APIRestoreBillingNumbers(target, source any, depth int, taskPath bool) {
	if depth >= 8 {
		return
	}
	switch dst := target.(type) {
	case map[string]any:
		src, ok := source.(map[string]any)
		if !ok {
			return
		}
		for _, key := range []string{"credits_cost", "task_id", "account_id"} {
			if number, ok := src[key].(json.Number); ok {
				dst[key] = number
			}
		}
		// Bare IDs are task identity only in the same nested task envelopes
		// accepted by sub2APIImageTaskID, never in ordinary image/metadata items.
		if taskPath && depth > 0 && sub2APIKnownTaskStatus(sub2APILocalTaskStatus(src)) && !sub2APIDirectImageItem(src) {
			if number, ok := src["id"].(json.Number); ok {
				dst["id"] = number
			}
		}
		for _, key := range []string{"data", "result", "billing", "usage"} {
			sub2APIRestoreBillingNumbers(dst[key], src[key], depth+1, taskPath && (key == "data" || key == "result"))
		}
	case []any:
		src, ok := source.([]any)
		if !ok || len(dst) != len(src) {
			return
		}
		for i := range dst {
			sub2APIRestoreBillingNumbers(dst[i], src[i], depth, taskPath)
		}
	}
}

// Only named billing containers are provenance for credits, never generic cost.
func sub2APICreditsValue(result map[string]any) (any, bool) {
	containers := []map[string]any{result}
	for depth := 0; depth < 8 && len(containers) > 0; depth++ {
		next := []map[string]any{}
		for _, container := range containers {
			if value, exists := container["credits_cost"]; exists {
				return value, true
			}
			for _, key := range []string{"data", "result", "billing", "usage"} {
				if nested, ok := container[key].(map[string]any); ok {
					next = append(next, nested)
				} else if items := util.AsMapSlice(container[key]); len(items) == 1 {
					next = append(next, items[0])
				}
			}
		}
		containers = next
	}
	return nil, false
}

func sub2APITaskCost(result map[string]any) (float64, bool) {
	raw, exists := sub2APICreditsValue(result)
	credits, valid := sub2APINumber(raw)
	if !exists || !valid || credits < 0 {
		return 0, false
	}
	return credits / 10, true
}

func sub2APIBillingID(result map[string]any, key string) string {
	containers := []map[string]any{result}
	for depth := 0; depth < 4 && len(containers) > 0; depth++ {
		next := []map[string]any{}
		for _, container := range containers {
			if value, exists := container[key]; exists {
				switch value.(type) {
				case string:
					return util.Clean(value)
				default:
					if number, ok := sub2APINumber(value); ok && number >= 0 {
						return util.Clean(value)
					}
					return ""
				}
			}
			for _, child := range []string{"data", "result"} {
				if nested, ok := container[child].(map[string]any); ok {
					next = append(next, nested)
				} else if items := util.AsMapSlice(container[child]); len(items) == 1 {
					next = append(next, items[0])
				}
			}
		}
		containers = next
	}
	return ""
}

func sub2APIImageTaskContainers(result map[string]any) []map[string]any {
	out := []map[string]any{result}
	level := out
	for depth := 0; depth < 4 && len(level) > 0; depth++ {
		next := []map[string]any{}
		for _, container := range level {
			for _, key := range []string{"data", "result"} {
				if nested, ok := container[key].(map[string]any); ok {
					next = append(next, nested)
				} else if items := util.AsMapSlice(container[key]); len(items) == 1 {
					next = append(next, items[0])
				}
			}
		}
		out = append(out, next...)
		level = next
	}
	return out
}

func sub2APILocalTaskStatus(container map[string]any) string {
	return strings.ToLower(strings.TrimSpace(firstNonEmpty(util.Clean(container["status"]), util.Clean(container["state"]))))
}

func sub2APITerminalTaskStatus(status string) bool {
	switch status {
	case "completed", "success", "succeeded", "failed", "error", "cancelled", "canceled":
		return true
	default:
		return false
	}
}

func sub2APIKnownTaskStatus(status string) bool {
	switch status {
	case "submitted", "pending", "queued", "processing", "running", "in_progress":
		return true
	default:
		return sub2APITerminalTaskStatus(status)
	}
}

func sub2APIDirectImageItem(item map[string]any) bool {
	if util.Clean(item["b64_json"]) != "" || sub2APIImageItemURL(item) != "" {
		return true
	}
	switch util.Clean(item["type"]) {
	case "image", "image_url", "image_generation_call":
		return true
	default:
		return false
	}
}

func sub2APIHasDirectImages(result map[string]any) bool {
	for _, item := range sub2APIImageTaskResultItems(result) {
		if util.Clean(item["b64_json"]) != "" || sub2APIImageItemURL(item) != "" {
			return true
		}
	}
	return false
}

func (a *App) newImageBillingEvidence(payload map[string]any, binding service.Sub2APIBinding, submission string) map[string]any {
	query := sub2APIQueryBinding(binding)
	if a != nil && a.sub2Bindings != nil {
		if stored, ok := a.sub2Bindings.Get(binding.OwnerID); ok {
			query["stored_binding"] = sub2APIQueryBinding(stored)
		}
	}
	if binding.SystemDefault && a != nil && a.sub2Launch != nil {
		query["studio_secret_sha256"] = fmt.Sprintf("%x", sha256.Sum256([]byte(a.sub2Launch.InternalSecret())))
	}
	return map[string]any{
		"upstream_task_id":  "",
		"binding_owner_id":  binding.OwnerID,
		"model":             sub2APIImageModel(payload["model"]),
		"amount_unit":       service.ImageTaskAmountUnitAPIMartCost,
		"conversion_rule":   "credits_cost/10",
		"cost_status":       "pending",
		"submission_status": submission,
		"query_binding":     query,
	}
}

func sub2APIQueryBinding(binding service.Sub2APIBinding) map[string]any {
	gateway := binding.GatewayBaseURL
	if parsed, err := url.Parse(gateway); err != nil || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		gateway = ""
	}
	return map[string]any{
		"owner_id":          binding.OwnerID,
		"sub2api_user_id":   binding.Sub2APIUserID,
		"gateway_base_url":  gateway,
		"system_default":    binding.SystemDefault,
		"group_id":          binding.GroupID,
		"api_key_id":        binding.APIKeyID,
		"credential_sha256": fmt.Sprintf("%x", sha256.Sum256([]byte(binding.APIKey))),
	}
}

func sub2APIMinimalBillingReceipt(result map[string]any) map[string]any {
	out := map[string]any{}
	if taskID := sub2APIImageTaskID(result); taskID != "" {
		out["task_id"] = taskID
	}
	if accountID := sub2APIBillingID(result, "account_id"); accountID != "" {
		out["account_id"] = accountID
	}
	if status := sub2APIImageTaskStatus(result); sub2APIKnownTaskStatus(status) {
		out["status"] = status
	}
	if raw, exists := sub2APICreditsValue(result); exists {
		if credits, valid := sub2APINumber(raw); valid && credits >= 0 {
			out["credits_cost"] = raw
		}
	}
	return out
}

func sub2APIMinimalQueryBinding(input map[string]any, nested bool) map[string]any {
	out := map[string]any{}
	for _, key := range []string{"owner_id", "sub2api_user_id", "gateway_base_url", "group_id", "api_key_id", "credential_sha256", "studio_secret_sha256"} {
		if value, ok := input[key].(string); ok {
			if key == "gateway_base_url" {
				parsed, err := url.Parse(value)
				if err != nil || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
					continue
				}
			}
			out[key] = value
		}
	}
	if value, ok := input["system_default"].(bool); ok {
		out["system_default"] = value
	}
	if stored := util.StringMap(input["stored_binding"]); nested && len(stored) > 0 {
		out["stored_binding"] = sub2APIMinimalQueryBinding(stored, false)
	}
	return out
}

func sub2APICloneBillingEvidence(items []map[string]any) []map[string]any {
	out := sub2APICloneImageData(items)
	for _, item := range out {
		if query, ok := item["query_binding"].(map[string]any); ok {
			query = util.CopyMap(query)
			if stored, ok := query["stored_binding"].(map[string]any); ok {
				query["stored_binding"] = util.CopyMap(stored)
			}
			item["query_binding"] = query
		}
	}
	return out
}

func sub2APIUpdateBillingEvidence(evidence, result map[string]any) (map[string]any, error) {
	out := util.CopyMap(evidence)
	taskID := sub2APIImageTaskID(result)
	if taskID != "" {
		if saved := util.Clean(out["upstream_task_id"]); saved != "" && saved != taskID {
			return out, fmt.Errorf("image billing task identity changed")
		}
		out["upstream_task_id"] = taskID
		out["submission_status"] = "submitted"
	}
	if accountID := sub2APIBillingID(result, "account_id"); accountID != "" {
		if saved := util.Clean(out["account_id"]); saved != "" && saved != accountID {
			return out, fmt.Errorf("image billing upstream account identity changed")
		}
		out["account_id"] = accountID
	}
	// A task receipt is a fresh observation, not a patch to an old estimate.
	// In particular, terminal missing credits must not inherit processing zero.
	delete(out, "credits_cost")
	out["cost_status"] = "pending"
	if raw, exists := sub2APICreditsValue(result); exists {
		if credits, ok := sub2APINumber(raw); ok && credits >= 0 {
			out["credits_cost"] = raw
			status := sub2APIImageTaskStatus(result)
			synchronous := util.Clean(out["upstream_task_id"]) == "" && status == "" && sub2APIHasDirectImages(result)
			if sub2APITerminalTaskStatus(status) || synchronous {
				out["cost_status"] = "confirmed"
			}
		}
	}
	return out, nil
}

func sub2APIPersistBillingEvidence(payload map[string]any, evidence []map[string]any) error {
	callback, ok := payload["billing_evidence_callback"].(func([]map[string]any) error)
	if !ok {
		return nil
	}
	if err := callback(sub2APICloneBillingEvidence(evidence)); err != nil {
		return fmt.Errorf("persist image billing evidence: %w", err)
	}
	return nil
}

func sub2APIAttachBillingEvidence(out map[string]any, evidence []map[string]any) {
	out["billing_evidence"] = sub2APICloneBillingEvidence(evidence)
	delete(out, "external_billing_consumed_amount")
	delete(out, "external_billing_amount_unit")
	if len(evidence) == 0 {
		return
	}
	total := 0.0
	for _, item := range evidence {
		cost, ok := sub2APITaskCost(item)
		if !ok || item["cost_status"] != "confirmed" || item["amount_unit"] != service.ImageTaskAmountUnitAPIMartCost || item["conversion_rule"] != "credits_cost/10" {
			return
		}
		total += cost
		if math.IsNaN(total) || math.IsInf(total, 0) {
			return
		}
	}
	out["external_billing_consumed_amount"] = total
	out["external_billing_amount_unit"] = service.ImageTaskAmountUnitAPIMartCost
}

// Resolve only the saved task through its saved credential lookup. Do not select
// a default group/account or submit generation while reconciling billing.
func (a *App) resolveImageBillingCost(ctx context.Context, evidence map[string]any) (map[string]any, error) {
	out := map[string]any{}
	for _, key := range []string{"upstream_task_id", "account_id", "binding_owner_id", "model", "amount_unit", "conversion_rule", "cost_status", "submission_status"} {
		if value, exists := evidence[key].(string); exists {
			out[key] = value
		}
	}
	if raw, exists := evidence["credits_cost"]; exists {
		if credits, valid := sub2APINumber(raw); valid && credits >= 0 {
			out["credits_cost"] = raw
		} else {
			out["cost_status"] = "pending"
		}
	}
	if query := util.StringMap(evidence["query_binding"]); len(query) > 0 {
		out["query_binding"] = sub2APIMinimalQueryBinding(query, true)
	}
	taskID := util.Clean(out["upstream_task_id"])
	ownerID := util.Clean(out["binding_owner_id"])
	if taskID == "" || ownerID == "" || util.Clean(out["model"]) == "" || out["submission_status"] != "submitted" {
		return out, fmt.Errorf("image billing requires saved task and binding identity; manual review required")
	}
	if out["amount_unit"] != service.ImageTaskAmountUnitAPIMartCost || out["conversion_rule"] != "credits_cost/10" {
		return out, fmt.Errorf("image billing evidence has an unknown conversion")
	}
	if a == nil || a.sub2Bindings == nil {
		return out, fmt.Errorf("image billing binding store is unavailable")
	}
	binding, ok := a.sub2Bindings.Get(ownerID)
	if !ok || binding.OwnerID != ownerID {
		return out, fmt.Errorf("image billing original credential binding is unavailable; manual review required")
	}
	storedBinding := binding
	query := util.StringMap(out["query_binding"])
	if util.Clean(query["gateway_base_url"]) == "" {
		return out, fmt.Errorf("image billing original gateway identity is unavailable")
	}
	savedStored := util.StringMap(query["stored_binding"])
	if len(savedStored) == 0 || !reflect.DeepEqual(savedStored, sub2APIQueryBinding(binding)) {
		return out, fmt.Errorf("image billing original credential binding changed; manual review required")
	}
	if util.ToBool(query["system_default"]) {
		if a.sub2Launch == nil || a.sub2Launch.InternalSecret() == "" {
			return out, fmt.Errorf("image billing original system credential is unavailable")
		}
		secretDigest := fmt.Sprintf("%x", sha256.Sum256([]byte(a.sub2Launch.InternalSecret())))
		if query["studio_secret_sha256"] != secretDigest {
			return out, fmt.Errorf("image billing original system credential changed")
		}
		// Validate the current selection before restoring the frozen request
		// binding. Never call DefaultBinding to select a new query account.
		groupID := binding.GroupID
		if a.config != nil && a.config.LuoyeIndependentMode() {
			groupID = firstNonEmpty(a.config.Sub2APIDefaultImageGroupID(), binding.DefaultImageGroupID)
		}
		if query["group_id"] != groupID {
			return out, fmt.Errorf("image billing selected image group changed; manual review required")
		}
		binding.SystemDefault = true
		binding.GroupID = groupID
		binding.APIKey = ""
		binding.APIKeyID = ""
	}
	frozen := util.CopyMap(query)
	delete(frozen, "stored_binding")
	delete(frozen, "studio_secret_sha256")
	if !reflect.DeepEqual(frozen, sub2APIQueryBinding(binding)) || (!binding.SystemDefault && !binding.HasAPIKey()) {
		return out, fmt.Errorf("image billing query identity differs from the original binding")
	}
	var result map[string]any
	var err error
	if evidence["studio_terminal_receipt"] == true {
		token, _ := evidence["studio_receipt_token"].(string)
		if !binding.SystemDefault || len(token) == 0 || len(token) > 2048 || util.Clean(out["account_id"]) == "" {
			return out, fmt.Errorf("missing original image receipt")
		}
		out["studio_terminal_receipt"], out["studio_receipt_token"] = true, token
		endpoint := "images/billing-receipts/lookup"
		if !strings.HasSuffix(strings.TrimRight(binding.GatewayBaseURL, "/"), "/v1") {
			endpoint = "v1/" + endpoint
		}
		result, err = a.postSub2APIJSON(ctx, binding, endpoint, map[string]any{"receipt": token, "task_id": taskID})
		if err == nil && (sub2APIBillingID(result, "task_id") != taskID || sub2APIBillingID(result, "account_id") != out["account_id"] || sub2APIImageTaskStatus(result) != "completed") {
			return out, fmt.Errorf("original image receipt identity mismatch")
		}
	} else {
		result, err = a.getSub2APIJSON(ctx, binding, sub2APITaskStatusEndpoint(binding.GatewayBaseURL, taskID))
	}
	if err != nil {
		// Upstream errors can contain request/credential details.
		return out, fmt.Errorf("image billing task status lookup failed")
	}
	// A binding can be replaced while the GET is in flight. Never accept costs
	// obtained through a binding that changed during this lookup.
	current, exists := a.sub2Bindings.Get(ownerID)
	if !exists || storedBinding != current {
		return out, fmt.Errorf("image billing credential binding changed during lookup")
	}
	return sub2APIUpdateBillingEvidence(out, result)
}
