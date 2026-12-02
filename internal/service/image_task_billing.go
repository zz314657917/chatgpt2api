package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"net/url"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"

	"chatgpt2api/internal/util"
)

const (
	imageBillingDocument = "image_task_billing.json"
	imageBillingAttempts = 8
	imageBillingTimeout  = 10 * time.Second
	imageBillingInterval = 30 * time.Second
	imageBillingPageSize = 16
	imageBillingScale    = 100000000
)

// Only this allowlist crosses the image-retention boundary. In particular,
// prompts, outputs, credentials, handler errors and HTTP bodies never do.
var imageBillingFields = []string{
	imageTaskBillingBillablePayloadKey, imageTaskBillingProviderKey,
	imageTaskBillingChargedAmountKey, imageTaskBillingChargeKey, imageTaskBillingUnitAmountKey,
	imageTaskExternalChargedAmountKey, imageTaskExternalChargedUnitKey,
	imageTaskExternalConsumedAmountKey, imageTaskExternalAmountUnitKey,
	imageTaskExternalModelKey, imageTaskExternalUnitAmountKey,
	"billing_version", "billing_state", "billing_consumed_amount", "billing_evidence",
	"billing_reservation", "billing_reserve_ack", "billing_reserve_attempts",
	"billing_exchange_snapshot", "billing_expected_balance", "billing_expected_apimart_cost",
	"billing_mathematical_balance",
	"billing_net_balance", "billing_net_status", "billing_refund_balance", "billing_surcharge_balance",
	"billing_plan", "billing_plan_next", "billing_attempts", "billing_resolver_attempts", "billing_receipt_retry_at",
	"billing_failure_code", "billing_failure_message", "billing_submission_status",
	"billing_execution_started", "billing_execution_finished", "billing_output_count",
}

func cloneImageBillingValue(value any) any {
	data, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	var out any
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.UseNumber()
	if decoder.Decode(&out) != nil {
		return nil
	}
	return out
}

func copyImageBillingFields(target, source map[string]any) {
	for _, name := range imageBillingFields {
		if value, ok := source[name]; ok {
			target[name] = cloneImageBillingValue(value)
		}
	}
}

func imageBillingMinimalTask(task map[string]any) map[string]any {
	out := map[string]any{}
	for _, name := range []string{
		"id", "owner_id", "status", "mode", "model", "size", "quality", "count",
		"created_at", "updated_at", "image_resolution", "requested_size",
		imageTaskPayerUserIDPayloadKey, imageTaskActorUserIDPayloadKey, imageTaskTeamIDPayloadKey,
	} {
		if value, exists := task[name]; exists {
			out[name] = cloneImageBillingValue(value)
		}
	}
	return out
}

func validImageBillingDocument(raw any, field string) bool {
	if raw == nil {
		return true
	}
	if object, ok := raw.(map[string]any); ok {
		var exists bool
		raw, exists = object[field]
		if !exists {
			return false
		}
	}
	switch raw.(type) {
	case []any, []map[string]any:
		seen := map[string]bool{}
		for _, value := range anyList(raw) {
			task, ok := value.(map[string]any)
			if !ok || util.Clean(task["id"]) == "" || util.Clean(task["owner_id"]) == "" {
				return false
			}
			key := taskKey(util.Clean(task["owner_id"]), util.Clean(task["id"]))
			if seen[key] {
				return false
			}
			seen[key] = true
		}
		return true
	}
	return false
}

func (s *ImageTaskService) billingStorageErrorLocked() error {
	if s.billingLoadErr != nil {
		return s.billingLoadErr
	}
	if s.persistenceErr != nil {
		return s.persistenceErr
	}
	if s.closed {
		return fmt.Errorf("image task service is closed")
	}
	return nil
}

func (s *ImageTaskService) billingTaskLocked(key string) map[string]any {
	if task := s.tasks[key]; task != nil {
		return task
	}
	return s.billingAudits[key]
}

func (s *ImageTaskService) loadBillingAuditsLocked() {
	if s.billingLoadErr != nil {
		return
	}
	raw, err := s.store.LoadJSONDocument(imageBillingDocument)
	if err != nil || !validImageBillingDocument(raw, "records") {
		s.billingLoadErr = fmt.Errorf("billing audit document load failed")
		return
	}
	if object, ok := raw.(map[string]any); ok {
		raw = object["records"]
	}
	for _, value := range anyList(raw) {
		row := value.(map[string]any)
		record := imageBillingMinimalTask(row)
		copyImageBillingFields(record, row)
		key := taskKey(util.Clean(record["owner_id"]), util.Clean(record["id"]))
		s.billingAudits[key] = record
		if task := s.tasks[key]; task != nil {
			// The WAL is authoritative if the image-document write lagged it.
			for name, value := range record {
				task[name] = cloneImageBillingValue(value)
			}
		} else if isActiveTaskStatus(util.Clean(record["status"])) {
			record["status"] = TaskStatusError
		}
		if util.ToBool(record["billing_execution_started"]) {
			record["billing_execution_finished"] = true
		}
	}
}

func (s *ImageTaskService) captureImageBillingAuditLocked(key string, task map[string]any) {
	if task[imageTaskBillingChargeKey] == nil && task["billing_consumed_amount"] == nil {
		return
	}
	if task["data"] != nil {
		// Keep the live task and durable audit consistent without treating
		// absent output evidence as a known zero.
		task["billing_output_count"] = billableTaskOutputCount(task)
	}
	record := imageBillingMinimalTask(task)
	copyImageBillingFields(record, task)
	s.billingAudits[key] = record
}

func (s *ImageTaskService) saveBillingAuditsLocked() error {
	for key, task := range s.tasks {
		s.captureImageBillingAuditLocked(key, task)
	}
	if len(s.billingAudits) == 0 {
		return nil
	}
	keys := make([]string, 0, len(s.billingAudits))
	for key := range s.billingAudits {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	rows := make([]map[string]any, 0, len(keys))
	for _, key := range keys {
		rows = append(rows, s.billingAudits[key])
	}
	return s.store.SaveJSONDocument(imageBillingDocument, map[string]any{"version": 1, "records": rows})
}

func initializeImageBillingReservation(task map[string]any) {
	task["billing_version"] = 1
	task["billing_state"] = "reserve_pending"
	task["billing_submission_status"] = "unsubmitted"
	task["billing_output_count"] = 0
	task["billing_expected_balance"] = nil
	task["billing_net_balance"] = nil
	task["billing_net_status"] = "unknown"
	task["billing_exchange_snapshot"] = map[string]any{
		"credits_per_apimart_cost": 10, "usd_cny_rate": 7, "multiplier": 1.2,
		"conversion_rule": "credits_cost/10*7*1.2", "balance_unit": "balance",
		"receiver_balance_scale": 8,
	}
	task["billing_reservation"] = map[string]any{
		"action": "reserve", "amount": task[imageTaskExternalChargedAmountKey], "amount_unit": "",
		"model": task[imageTaskExternalModelKey], "task_id": task["id"],
		"charge_key": task[imageTaskBillingChargeKey], "task": imageBillingMinimalTask(task),
	}
}

func (s *ImageTaskService) reserveImageBillingLocked(ctx context.Context, identity Identity, task map[string]any) error {
	if err := s.billingStorageErrorLocked(); err != nil {
		return err
	}
	if util.ToBool(task["billing_reserve_ack"]) {
		return nil
	}
	reservation := util.StringMap(task["billing_reservation"])
	amount, valid := imageBillingCredit(reservation["amount"])
	if !valid || !imageBillingSupportedBalance(amount) {
		setImageBillingFailure(task, "manual_review", "unsupported_receiver_precision")
		_ = s.saveLocked()
		return fmt.Errorf("initial billing amount requires manual review")
	}
	if util.ToInt(task["billing_reserve_attempts"], 0) >= imageBillingAttempts {
		setImageBillingFailure(task, "manual_review", "reserve_attempts_exhausted")
		_ = s.saveLocked()
		return fmt.Errorf("initial billing reservation requires manual review")
	}
	task["billing_reserve_attempts"] = util.ToInt(task["billing_reserve_attempts"], 0) + 1
	if err := s.saveLocked(); err != nil {
		return err
	}
	step := util.StringMap(task["billing_reservation"])
	if s.externalBilling == nil || len(step) == 0 {
		return fmt.Errorf("billing reservation is unavailable")
	}
	callCtx, cancel := context.WithTimeout(ctx, imageBillingTimeout)
	defer cancel()
	if err := executeImageBillingStep(callCtx, s.externalBilling, identity, step); err != nil {
		setImageBillingFailure(task, "reserve_pending", "reserve_unconfirmed")
		task["billing_net_status"] = "unknown"
		var balanceErr BillingLimitError
		if errors.As(err, &balanceErr) && balanceErr.Code == "user_balance_insufficient" {
			if util.ToInt(task["billing_reserve_attempts"], 0) == 1 {
				setImageBillingFailure(task, "reserve_rejected", "reserve_balance_insufficient")
				task["billing_failure_message"] = "Initial reservation was rejected due to insufficient balance."
				task["billing_net_balance"] = 0
				task["billing_net_status"] = "confirmed"
			} else {
				// A later rejection cannot prove an earlier timed-out reserve
				// did not debit. Preserve its unknown net for manual review.
				setImageBillingFailure(task, "manual_review", "reserve_replay_rejected")
			}
		}
		_ = s.saveLocked()
		// Keep typed caller semantics without persisting the original error.
		return fmt.Errorf("initial billing reservation failed: %w", err)
	}
	task["billing_reserve_ack"] = true
	task["billing_state"] = "reserved"
	task["billing_net_balance"] = step["amount"]
	task["billing_net_status"] = "confirmed"
	return s.saveLocked()
}

func imageBillingRequiresCredits(task map[string]any) bool {
	model := strings.ToLower(firstNonEmpty(util.Clean(task[imageTaskExternalModelKey]), util.Clean(task["model"])))
	if model == util.ImageModelGPT {
		return false
	}
	if len(util.AsMapSlice(task["billing_evidence"])) > 0 {
		return true
	}
	switch model {
	case util.ImageModelGPTOfficial, util.ImageModelGeminiProPreviewOfficial,
		util.ImageModelGeminiFlashPreviewOfficial, util.ImageModelMidjourney, util.ImageModelGrokImagine,
		util.ImageModelGPT25Flare, util.ImageModelGPT25Sunburst,
		util.ImageModelSeedream40, util.ImageModelSeedream45,
		util.ImageModelSeedream50Lite, util.ImageModelSeedream50Pro:
		return true
	}
	return imageTaskNormalizeAmountUnit(util.Clean(task[imageTaskExternalAmountUnitKey])) == imageTaskAmountUnitAPIMartCost
}

func imageBillingCredit(value any) (*big.Rat, bool) {
	if value == nil {
		return nil, false
	}
	var text string
	switch number := value.(type) {
	case string:
		text = strings.TrimSpace(number)
	case json.Number:
		text = number.String()
	case float64:
		text = strconv.FormatFloat(number, 'g', -1, 64)
	case float32:
		text = strconv.FormatFloat(float64(number), 'g', -1, 32)
	case int:
		text = strconv.Itoa(number)
	case int64:
		text = strconv.FormatInt(number, 10)
	default:
		return nil, false
	}
	// Reject fractions, NaN/Inf, booleans, negative and overflowing amounts.
	number, err := strconv.ParseFloat(text, 64)
	if err != nil || math.IsNaN(number) || math.IsInf(number, 0) || number < 0 || strings.Contains(text, "/") || len(text) > 128 {
		return nil, false
	}
	rat, ok := new(big.Rat).SetString(text)
	return rat, ok && rat.Sign() >= 0
}

func normalizeImageBillingEvidence(input map[string]any) map[string]any {
	out := map[string]any{}
	for _, name := range []string{
		"upstream_task_id", "account_id", "binding_owner_id", "model",
		"amount_unit", "conversion_rule", "submission_status",
	} {
		if value := util.Clean(input[name]); value != "" {
			out[name] = value
		}
	}
	switch out["submission_status"] {
	case "submitted", "unsubmitted", "unknown":
	default:
		out["submission_status"] = "unknown"
	}
	if input["studio_terminal_receipt"] == true {
		out["studio_terminal_receipt"] = true
		if token, ok := input["studio_receipt_token"].(string); ok && len(token) > 0 && len(token) <= 2048 {
			out["studio_receipt_token"] = token
		}
	}
	if value, exists := input["credits_cost"]; exists {
		switch value.(type) {
		case string, json.Number, float64, float32, int, int64, bool, nil:
			out["credits_cost"] = cloneImageBillingValue(value)
		}
	}
	if query := imageBillingQueryBinding(util.StringMap(input["query_binding"]), true); len(query) > 0 {
		out["query_binding"] = query
	}
	_, valid := imageBillingCredit(out["credits_cost"])
	out["cost_status"] = "pending"
	if valid && input["cost_status"] == "confirmed" &&
		out["amount_unit"] == imageTaskAmountUnitAPIMartCost && out["conversion_rule"] == "credits_cost/10" {
		out["cost_status"] = "confirmed"
	}
	return out
}

func imageBillingQueryBinding(input map[string]any, nested bool) map[string]any {
	out := map[string]any{}
	for _, name := range []string{"owner_id", "sub2api_user_id", "gateway_base_url", "group_id", "api_key_id", "credential_sha256", "studio_secret_sha256"} {
		if value, exists := input[name]; exists {
			text, ok := value.(string)
			if !ok {
				continue
			}
			if name == "gateway_base_url" {
				parsed, err := url.Parse(text)
				if err != nil || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
					continue
				}
			}
			out[name] = text
		}
	}
	if value, ok := input["system_default"].(bool); ok {
		out["system_default"] = value
	}
	if nested {
		if saved := imageBillingQueryBinding(util.StringMap(input["stored_binding"]), false); len(saved) > 0 {
			out["stored_binding"] = saved
		}
	}
	return out
}

func (s *ImageTaskService) beginBillingExecution(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.billingStorageErrorLocked() != nil {
		return false
	}
	task := s.tasks[key]
	if task == nil || !isActiveTaskStatus(util.Clean(task["status"])) {
		return false
	}
	if util.Clean(task[imageTaskBillingProviderKey]) != AuthProviderSub2API {
		return true
	}
	if !util.ToBool(task["billing_reserve_ack"]) {
		return false
	}
	task["billing_execution_started"] = true
	task["billing_execution_finished"] = false
	task["billing_submission_status"] = "unknown"
	return s.saveLocked() == nil
}

func (s *ImageTaskService) recordBillingEvidence(key string, input []map[string]any, finished bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.billingStorageErrorLocked(); err != nil {
		return err
	}
	task := s.billingTaskLocked(key)
	if task == nil {
		return fmt.Errorf("billing task is unavailable")
	}
	if util.Clean(task[imageTaskBillingProviderKey]) != AuthProviderSub2API {
		return nil
	}
	// Completed plans are immutable, including their provenance.
	if task["billing_plan"] != nil || util.Clean(task["billing_state"]) == "settled" {
		return nil
	}
	incoming := make([]map[string]any, 0, len(input))
	identities := map[string]map[string]bool{}
	duplicate := false
	for _, item := range input {
		row := normalizeImageBillingEvidence(item)
		incoming = append(incoming, row)
		if util.Clean(row["upstream_task_id"]) != "" {
			if imageBillingDuplicateConsumption(identities, row) {
				duplicate = true
			}
		}
	}
	if duplicate {
		task["billing_evidence"] = incoming
		if finished {
			task["billing_execution_finished"] = true
		}
		setImageBillingFailure(task, "manual_review", "duplicate_consumption_identity")
		if err := s.saveLocked(); err != nil {
			return err
		}
		return fmt.Errorf("duplicate billing consumption identity requires manual review")
	}
	evidence := util.AsMapSlice(task["billing_evidence"])
	conflictDetected := false
	for position, row := range incoming {
		matched := -1
		// HTTP receipts are complete planned-batch snapshots. Preserve slots
		// without IDs so unknown submissions cannot disappear behind successes.
		if len(input) >= len(evidence) && position < len(evidence) {
			matched = position
		}
		for index, previous := range evidence {
			if matched >= 0 {
				break
			}
			id := util.Clean(row["upstream_task_id"])
			if id != "" && id == util.Clean(previous["upstream_task_id"]) &&
				row["binding_owner_id"] == previous["binding_owner_id"] {
				matched = index
				break
			}
		}
		if matched >= 0 {
			previous := evidence[matched]
			conflict := false
			for _, name := range []string{"upstream_task_id", "binding_owner_id", "model"} {
				before, after := util.Clean(previous[name]), util.Clean(row[name])
				if before != "" && before != after {
					conflict = true
				}
			}
			if oldQuery := util.StringMap(previous["query_binding"]); len(oldQuery) > 0 {
				if !reflect.DeepEqual(oldQuery, util.StringMap(row["query_binding"])) {
					conflict = true
				}
			}
			if conflict || (previous["submission_status"] != "unsubmitted" && row["submission_status"] == "unsubmitted") {
				setImageBillingFailure(task, "manual_review", "conflicting_provenance")
				conflictDetected = true
				continue
			}
			if previous["cost_status"] == "confirmed" {
				// Never regress confirmed cost on a late/pending receipt.
				if row["cost_status"] != "confirmed" {
					continue
				}
				oldCost, _ := imageBillingCredit(previous["credits_cost"])
				newCost, _ := imageBillingCredit(row["credits_cost"])
				if oldCost == nil || newCost == nil || oldCost.Cmp(newCost) != 0 {
					setImageBillingFailure(task, "manual_review", "conflicting_cost_evidence")
					conflictDetected = true
					continue
				}
			}
			if account := util.Clean(previous["account_id"]); account != "" {
				if next := util.Clean(row["account_id"]); next != "" && next != account {
					setImageBillingFailure(task, "manual_review", "conflicting_provenance")
					conflictDetected = true
					continue
				}
				row["account_id"] = account
			}
			evidence[matched] = row
		} else {
			evidence = append(evidence, row)
		}
	}
	task["billing_evidence"] = evidence
	if len(evidence) > 0 {
		submission := "unsubmitted"
		for _, row := range evidence {
			if row["submission_status"] == "unknown" {
				submission = "unknown"
				break
			}
			if row["submission_status"] == "submitted" {
				submission = "submitted"
			}
		}
		task["billing_submission_status"] = submission
	}
	if finished {
		task["billing_execution_finished"] = true
	}
	if err := s.saveLocked(); err != nil {
		return err
	}
	if conflictDetected {
		return fmt.Errorf("conflicting billing evidence requires manual review")
	}
	return nil
}

func setImageBillingFailure(task map[string]any, state, code string) {
	task["billing_state"] = state
	task["billing_failure_code"] = code
	task["billing_failure_message"] = "Billing evidence or acknowledgement requires reconciliation."
}

func imageBillingDuplicateConsumption(seen map[string]map[string]bool, row map[string]any) bool {
	identity, _ := json.Marshal([]string{
		util.Clean(row["binding_owner_id"]), util.Clean(row["upstream_task_id"]),
	})
	key, account := string(identity), util.Clean(row["account_id"])
	accounts := seen[key]
	// An absent account cannot establish that two otherwise identical tasks
	// represent different consumptions. Preserve the ambiguity for review.
	if accounts[account] || accounts[""] || (account == "" && len(accounts) > 0) {
		return true
	}
	if accounts == nil {
		accounts = map[string]bool{}
		seen[key] = accounts
	}
	accounts[account] = true
	return false
}

func imageBillingRatFloat(rat *big.Rat) float64 {
	value, _ := rat.Float64()
	return value
}

// The receiver stores DECIMAL(20,8). Reject mathematical amounts that need
// rounding, overflow that column, or lose decimal digits over the float API.
func imageBillingSupportedBalance(amount *big.Rat) bool {
	if amount == nil || amount.Sign() < 0 {
		return false
	}
	scaled := new(big.Rat).Mul(amount, big.NewRat(imageBillingScale, 1))
	limit := new(big.Int).Exp(big.NewInt(10), big.NewInt(20), nil)
	if !scaled.IsInt() || scaled.Num().Cmp(limit) >= 0 {
		return false
	}
	transported, ok := imageBillingCredit(imageBillingRatFloat(amount))
	return ok && transported.Cmp(amount) == 0
}

// Match both the receiver's float conversion followed by its numeric(20,8)
// column and its refund wallet's eight-place normalization. No raw credit is
// inferred from this transport value.
func imageBillingReceiverBalance(step map[string]any) (*big.Rat, bool) {
	amount := imageTaskFloat(step["amount"])
	if amount <= 0 || math.IsNaN(amount) || math.IsInf(amount, 0) {
		return nil, false
	}
	switch util.Clean(step["amount_unit"]) {
	case imageTaskAmountUnitAPIMartCost:
		amount *= 7 * 1.2
	case "", imageTaskExternalAmountUnitBalance:
	default:
		return nil, false
	}
	stored, valid := imageBillingCredit(strconv.FormatFloat(amount, 'f', 8, 64))
	wallet, walletValid := imageBillingCredit(math.Round(amount*imageBillingScale) / imageBillingScale)
	return stored, valid && walletValid && stored.Sign() > 0 &&
		stored.Cmp(wallet) == 0 && imageBillingSupportedBalance(stored)
}

func imageBillingPlanSupported(task, plan map[string]any) bool {
	reservation := util.StringMap(task["billing_reservation"])
	reserved, ok := imageBillingCredit(reservation["amount"])
	expected, expectedOK := imageBillingCredit(plan["expected_balance"])
	if !ok || !expectedOK || !imageBillingSupportedBalance(reserved) || !imageBillingSupportedBalance(expected) {
		return false
	}
	net, valid := imageBillingReceiverBalance(reservation)
	if !valid || net.Cmp(reserved) != 0 {
		return false
	}
	for _, step := range util.AsMapSlice(plan["steps"]) {
		amount, valid := imageBillingReceiverBalance(step)
		if !valid {
			return false
		}
		if frozen, exists := step["balance_amount"]; exists {
			want, ok := imageBillingCredit(frozen)
			if !ok || want.Cmp(amount) != 0 {
				return false
			}
		}
		switch step["action"] {
		case "reserve":
			net.Add(net, amount)
		case "refund":
			net.Sub(net, amount)
		case "commit":
		default:
			return false
		}
		if net.Sign() < 0 {
			return false
		}
	}
	return net.Cmp(expected) == 0
}

func imageBillingCeilMilli(rat *big.Rat) (int, bool) {
	milli := new(big.Rat).Mul(rat, big.NewRat(1000, 1))
	quotient, remainder := new(big.Int), new(big.Int)
	quotient.QuoRem(milli.Num(), milli.Denom(), remainder)
	if remainder.Sign() > 0 {
		quotient.Add(quotient, big.NewInt(1))
	}
	if !quotient.IsInt64() || quotient.Int64() > int64(^uint(0)>>1) {
		return 0, false
	}
	return int(quotient.Int64()), true
}

func imageBillingExpected(task map[string]any) (*big.Rat, string) {
	if !imageBillingRequiresCredits(task) {
		if task["status"] != TaskStatusSuccess {
			return new(big.Rat), ""
		}
		unit := util.ToInt(task[imageTaskBillingUnitAmountKey], 0)
		if unit <= 0 {
			return nil, "missing_historical_precharge"
		}
		count := billableTaskOutputCount(task)
		if task["data"] == nil {
			count = util.ToInt(task["billing_output_count"], 0)
		}
		charged := util.ToInt(task[imageTaskBillingChargedAmountKey], 0)
		return big.NewRat(int64(min(count*unit, charged)), 1000), ""
	}
	evidence := util.AsMapSlice(task["billing_evidence"])
	if len(evidence) == 0 {
		if task["billing_submission_status"] == "unsubmitted" {
			return new(big.Rat), ""
		}
		return nil, "missing_upstream_task_id"
	}
	total := new(big.Rat)
	seen := map[string]map[string]bool{}
	for _, row := range evidence {
		if row["submission_status"] == "unsubmitted" {
			continue
		}
		if util.Clean(row["upstream_task_id"]) == "" || row["submission_status"] != "submitted" {
			return nil, "missing_upstream_task_id"
		}
		if util.Clean(row["binding_owner_id"]) == "" || util.Clean(row["model"]) == "" ||
			row["amount_unit"] != imageTaskAmountUnitAPIMartCost || row["conversion_rule"] != "credits_cost/10" {
			return nil, "invalid_cost_provenance"
		}
		if imageBillingDuplicateConsumption(seen, row) {
			return nil, "duplicate_consumption_identity"
		}
		credits, valid := imageBillingCredit(row["credits_cost"])
		if !valid || row["cost_status"] != "confirmed" {
			return nil, "credits_pending"
		}
		total.Add(total, credits)
	}
	snapshot := util.StringMap(task["billing_exchange_snapshot"])
	rate, okRate := imageBillingCredit(snapshot["usd_cny_rate"])
	multiplier, okMultiplier := imageBillingCredit(snapshot["multiplier"])
	divisor, okDivisor := imageBillingCredit(snapshot["credits_per_apimart_cost"])
	if !okRate || !okMultiplier || !okDivisor || rate.Sign() <= 0 || multiplier.Sign() <= 0 || divisor.Sign() <= 0 {
		return nil, "missing_exchange_snapshot"
	}
	cost := new(big.Rat).Quo(total, divisor)
	balance := new(big.Rat).Mul(new(big.Rat).Mul(cost, rate), multiplier)
	if _, valid := imageBillingCeilMilli(balance); !valid {
		return nil, "invalid_cost_amount"
	}
	task["billing_expected_apimart_cost"] = imageBillingRatFloat(cost)
	task[imageTaskExternalConsumedAmountKey] = imageBillingRatFloat(cost)
	task[imageTaskExternalAmountUnitKey] = imageTaskAmountUnitAPIMartCost
	return balance, ""
}

func (s *ImageTaskService) requireImageBillingAccountsLocked(task map[string]any) bool {
	if !imageBillingRequiresCredits(task) {
		return true
	}
	evidence := util.AsMapSlice(task["billing_evidence"])
	savedPlanRequiresAccount := task["billing_plan"] != nil
	if savedPlanRequiresAccount {
		expected, valid := imageBillingCredit(util.StringMap(task["billing_plan"])["expected_balance"])
		unsubmittedZero := task["billing_submission_status"] == "unsubmitted" &&
			valid && expected.Sign() == 0 && billableTaskOutputCount(task) == 0 &&
			util.ToInt(task["billing_output_count"], -1) == 0
		for _, row := range evidence {
			if row["submission_status"] != "unsubmitted" {
				unsubmittedZero = false
			}
		}
		// A frozen plan is not proof of submission identity. A wholly
		// unsubmitted plan must be known zero-output recovery.
		savedPlanRequiresAccount = !unsubmittedZero
	}
	missing := len(evidence) == 0 && (savedPlanRequiresAccount || task["billing_submission_status"] == "submitted")
	hasPotentialConsumption := false
	for _, row := range evidence {
		if row["submission_status"] == "unsubmitted" {
			continue
		}
		hasPotentialConsumption = true
		if (savedPlanRequiresAccount || (row["submission_status"] == "submitted" && row["cost_status"] == "confirmed")) &&
			util.Clean(row["account_id"]) == "" {
			missing = true
			break
		}
	}
	if savedPlanRequiresAccount && !hasPotentialConsumption {
		missing = true
	}
	if !missing {
		return true
	}
	// This guard changes only the disposition. In particular, never replace
	// an actual account with a credential owner, recalculate a saved plan or
	// erase its acknowledged operations, cursor or confirmed/unknown net.
	setImageBillingFailure(task, "manual_review", "missing_upstream_account_id")
	_ = s.saveLocked()
	return false
}

func (s *ImageTaskService) freezeImageBillingPlanLocked(task map[string]any) bool {
	if !s.requireImageBillingAccountsLocked(task) {
		return false
	}
	if task["billing_plan"] != nil {
		if imageBillingPlanSupported(task, util.StringMap(task["billing_plan"])) {
			return true
		}
		setImageBillingFailure(task, "manual_review", "unsupported_receiver_precision")
		_ = s.saveLocked()
		return false
	}
	if task["billing_state"] == "manual_review" {
		return false
	}
	// Legacy rows may only replay when their historical precharge is explicit.
	if task["billing_reservation"] == nil {
		amount, valid := imageBillingCredit(task[imageTaskExternalChargedAmountKey])
		if !valid || amount.Sign() <= 0 || util.Clean(task[imageTaskBillingChargeKey]) == "" ||
			util.Clean(task[imageTaskExternalChargedUnitKey]) != imageTaskExternalAmountUnitBalance {
			setImageBillingFailure(task, "manual_review", "missing_historical_precharge")
			_ = s.saveLocked()
			return false
		}
		task["billing_reservation"] = map[string]any{
			"action": "reserve", "amount": imageBillingRatFloat(amount), "amount_unit": "",
			"model":      firstNonEmpty(util.Clean(task[imageTaskExternalModelKey]), util.Clean(task["model"])),
			"charge_key": task[imageTaskBillingChargeKey], "task_id": task["id"], "task": imageBillingMinimalTask(task),
		}
		task["billing_reserve_ack"] = true
	}
	expected, reason := imageBillingExpected(task)
	if reason != "" {
		state := "manual_review"
		if reason == "credits_pending" {
			state = "cost_pending"
		}
		setImageBillingFailure(task, state, reason)
		_ = s.saveLocked()
		return false
	}
	// Preserve the exact mathematical result even if the receiving ledger cannot
	// represent it. This rational string is not a claim of a settled balance.
	task["billing_mathematical_balance"] = expected.RatString()
	if !imageBillingSupportedBalance(expected) {
		setImageBillingFailure(task, "manual_review", "unsupported_receiver_precision")
		_ = s.saveLocked()
		return false
	}
	reservation := util.StringMap(task["billing_reservation"])
	reserved, valid := imageBillingCredit(reservation["amount"])
	if !valid || reserved.Sign() <= 0 {
		setImageBillingFailure(task, "manual_review", "missing_historical_precharge")
		_ = s.saveLocked()
		return false
	}
	if !imageBillingSupportedBalance(reserved) {
		setImageBillingFailure(task, "manual_review", "unsupported_receiver_precision")
		_ = s.saveLocked()
		return false
	}
	consumed, valid := imageBillingCeilMilli(expected)
	if !valid {
		setImageBillingFailure(task, "manual_review", "invalid_cost_amount")
		_ = s.saveLocked()
		return false
	}
	refund := new(big.Rat).Sub(reserved, expected)
	surcharge := new(big.Rat).Neg(refund)
	steps := []map[string]any{}
	add := func(action string, amount float64, balance *big.Rat, unit, chargeKey, refundKey, taskID string) {
		frozenTask := imageBillingMinimalTask(task)
		frozenTask["id"] = taskID
		steps = append(steps, map[string]any{
			"action": action, "amount": amount, "amount_unit": unit,
			"balance_amount": json.Number(balance.FloatString(8)),
			"model":          reservation["model"], "charge_key": chargeKey,
			"refund_for_key": refundKey, "task_id": taskID, "task": frozenTask,
		})
	}
	key := util.Clean(reservation["charge_key"])
	owner, id := util.Clean(task["owner_id"]), util.Clean(task["id"])
	task["billing_refund_balance"] = 0.0
	task["billing_surcharge_balance"] = 0.0
	if refund.Sign() > 0 {
		task["billing_refund_balance"] = imageBillingRatFloat(refund)
		add("refund", imageBillingRatFloat(refund), refund, "", imageTaskBillingChargeKeyFor(owner, id, "refund"), key, id)
	}
	// Full refunds do not commit a zero-amount bridge charge.
	if expected.Sign() > 0 {
		add("commit", imageBillingRatFloat(reserved), reserved, util.Clean(reservation["amount_unit"]), key, "", id)
	}
	if surcharge.Sign() > 0 {
		amount, unit := imageBillingRatFloat(surcharge), ""
		if imageBillingRequiresCredits(task) {
			snapshot := util.StringMap(task["billing_exchange_snapshot"])
			rate, _ := imageBillingCredit(snapshot["usd_cny_rate"])
			multiplier, _ := imageBillingCredit(snapshot["multiplier"])
			amount = imageBillingRatFloat(new(big.Rat).Quo(surcharge, new(big.Rat).Mul(rate, multiplier)))
			unit = imageTaskAmountUnitAPIMartCost
		}
		task["billing_surcharge_balance"] = imageBillingRatFloat(surcharge)
		surchargeKey := imageTaskBillingChargeKeyFor(owner, id, "surcharge")
		add("reserve", amount, surcharge, unit, surchargeKey, "", id+":surcharge")
		add("commit", amount, surcharge, unit, surchargeKey, "", id+":surcharge")
	}
	plan := map[string]any{
		"steps": steps, "expected_balance": json.Number(expected.FloatString(8)), "display_milli": consumed,
		"receiver_balance_scale": 8,
	}
	if !imageBillingPlanSupported(task, plan) {
		setImageBillingFailure(task, "manual_review", "unsupported_receiver_precision")
		_ = s.saveLocked()
		return false
	}
	task["billing_expected_balance"] = plan["expected_balance"]
	task["billing_plan"] = plan
	task["billing_plan_next"] = 0
	task["billing_state"] = "settlement_pending"
	return s.saveLocked() == nil
}

func executeImageBillingStep(ctx context.Context, bridge ExternalTaskBilling, identity Identity, step map[string]any) error {
	task := util.StringMap(cloneImageBillingValue(step["task"]))
	ref := BillingReference{
		Endpoint: creationTaskBillingEndpoint(util.Clean(task["mode"])),
		Model:    util.Clean(step["model"]), TaskID: util.Clean(step["task_id"]),
		ChargeKey: util.Clean(step["charge_key"]), RefundForKey: util.Clean(step["refund_for_key"]),
		Amount: imageTaskFloat(step["amount"]), AmountUnit: util.Clean(step["amount_unit"]),
	}
	if ref.Amount <= 0 || math.IsNaN(ref.Amount) || math.IsInf(ref.Amount, 0) || ref.ChargeKey == "" {
		return fmt.Errorf("invalid frozen billing operation")
	}
	switch step["action"] {
	case "reserve":
		return bridge.ReserveTask(ctx, identity, task, ref.Amount, ref)
	case "commit":
		return bridge.CommitTask(ctx, identity, task, ref.Amount, ref)
	case "refund":
		return bridge.RefundTask(ctx, identity, task, ref.Amount, ref)
	}
	return fmt.Errorf("invalid frozen billing action")
}

func (s *ImageTaskService) settleExternalImageBilling(key string) bool {
	s.billingMu.Lock()
	defer s.billingMu.Unlock()
	s.mu.Lock()
	task := s.billingTaskLocked(key)
	if s.billingStorageErrorLocked() != nil || task == nil || s.externalBilling == nil ||
		isActiveTaskStatus(util.Clean(task["status"])) || task["billing_state"] == "settled" ||
		task["billing_state"] == "manual_review" || task["billing_state"] == "reserve_rejected" ||
		util.ToInt(task["billing_consumed_amount"], -1) >= 0 ||
		(util.ToBool(task["billing_execution_started"]) && !util.ToBool(task["billing_execution_finished"])) {
		s.mu.Unlock()
		return false
	}
	if !s.requireImageBillingAccountsLocked(task) {
		s.mu.Unlock()
		return false
	}
	identity := Identity{Role: AuthRoleUser, Provider: AuthProviderSub2API, OwnerID: util.Clean(task["owner_id"])}
	if task["billing_reservation"] != nil && !util.ToBool(task["billing_reserve_ack"]) &&
		util.ToInt(task["billing_reserve_attempts"], 0) == 0 {
		// An intent saved before the attempt WAL never crossed the remote
		// boundary. Abandon it without inventing a reserve or refund.
		task["billing_expected_balance"] = 0
		task["billing_net_balance"] = 0
		task["billing_net_status"] = "confirmed"
		task["billing_plan"] = map[string]any{"steps": []map[string]any{}, "expected_balance": 0, "display_milli": 0}
		task["billing_plan_next"] = 0
		task["billing_state"] = "settled"
		task["billing_consumed_amount"] = 0
		err := s.saveLocked()
		if err != nil {
			delete(task, "billing_consumed_amount")
			task["billing_state"] = "persistence_failed"
			s.captureImageBillingAuditLocked(key, task)
		}
		s.mu.Unlock()
		return err == nil
	}
	if task["billing_reservation"] != nil && !util.ToBool(task["billing_reserve_ack"]) {
		if err := s.reserveImageBillingLocked(s.billingCtx, identity, task); err != nil {
			s.mu.Unlock()
			return false
		}
	}
	if !s.freezeImageBillingPlanLocked(task) {
		s.mu.Unlock()
		return false
	}
	plan := util.StringMap(task["billing_plan"])
	steps := util.AsMapSlice(plan["steps"])
	next := util.ToInt(task["billing_plan_next"], 0)
	if next < 0 || next > len(steps) || len(plan) == 0 {
		setImageBillingFailure(task, "manual_review", "invalid_settlement_plan")
		_ = s.saveLocked()
		s.mu.Unlock()
		return false
	}
	if next < len(steps) && util.ToInt(task["billing_attempts"], 0) >= imageBillingAttempts {
		setImageBillingFailure(task, "manual_review", "settlement_attempts_exhausted")
		_ = s.saveLocked()
		s.mu.Unlock()
		return false
	}
	if next < len(steps) {
		task["billing_attempts"] = util.ToInt(task["billing_attempts"], 0) + 1
	}
	if s.saveLocked() != nil {
		s.mu.Unlock()
		return false
	}
	for index := next; index < len(steps); index++ {
		if !s.requireImageBillingAccountsLocked(task) {
			s.mu.Unlock()
			return false
		}
		step := util.StringMap(cloneImageBillingValue(steps[index]))
		bridge := s.externalBilling
		ctx, cancel := context.WithTimeout(s.billingCtx, imageBillingTimeout)
		s.mu.Unlock()
		err := executeImageBillingStep(ctx, bridge, identity, step)
		cancel()
		s.mu.Lock()
		task = s.billingTaskLocked(key)
		if err != nil {
			setImageBillingFailure(task, "settlement_pending", "bridge_ack_unconfirmed")
			task["billing_net_status"] = "unknown"
			_ = s.saveLocked()
			s.mu.Unlock()
			return false
		}
		task["billing_plan_next"] = index + 1
		updateImageBillingNet(task, steps[:index+1])
		if s.saveLocked() != nil {
			s.mu.Unlock()
			return false
		}
	}
	task["billing_state"] = "settled"
	task["billing_consumed_amount"] = util.ToInt(plan["display_milli"], 0)
	task["billing_net_balance"] = plan["expected_balance"]
	task["billing_net_status"] = "confirmed"
	delete(task, "billing_failure_code")
	delete(task, "billing_failure_message")
	err := s.saveLocked()
	if err != nil {
		delete(task, "billing_consumed_amount")
		task["billing_state"] = "persistence_failed"
		s.captureImageBillingAuditLocked(key, task)
	}
	s.mu.Unlock()
	return err == nil
}

func updateImageBillingNet(task map[string]any, steps []map[string]any) {
	reservation := util.StringMap(task["billing_reservation"])
	net, valid := imageBillingCredit(reservation["amount"])
	if !valid {
		return
	}
	for _, step := range steps {
		amount, ok := imageBillingReceiverBalance(step)
		if !ok {
			return
		}
		switch step["action"] {
		case "refund":
			net.Sub(net, amount)
		case "reserve":
			net.Add(net, amount)
		}
	}
	task["billing_net_balance"] = json.Number(net.FloatString(8))
	task["billing_net_status"] = "confirmed"
}

func (s *ImageTaskService) SetBillingCostResolver(resolver func(context.Context, map[string]any) (map[string]any, error)) {
	s.mu.Lock()
	s.billingCostResolver = resolver
	s.mu.Unlock()
}

func (s *ImageTaskService) StartBillingReconciler(ctx context.Context) {
	s.mu.Lock()
	if s.billingStarted || s.closed || s.billingStorageErrorLocked() != nil {
		s.mu.Unlock()
		return
	}
	s.billingStarted = true
	s.billingWG.Add(1)
	s.mu.Unlock()
	go func() {
		defer s.billingWG.Done()
		ticker := time.NewTicker(imageBillingInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-s.billingCtx.Done():
				return
			default:
			}
			s.reconcileImageBilling(ctx)
			select {
			case <-ctx.Done():
				return
			case <-s.billingCtx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

func (s *ImageTaskService) reconcileImageBilling(ctx context.Context) {
	s.mu.Lock()
	keys := make([]string, 0, len(s.billingAudits))
	for key := range s.billingAudits {
		task := s.billingTaskLocked(key)
		if pendingTaskBillingSettlementRequired(task) && task["billing_state"] != "manual_review" {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	start := sort.SearchStrings(keys, s.billingScanCursor)
	for start < len(keys) && keys[start] <= s.billingScanCursor {
		start++
	}
	if start < len(keys) {
		keys = append(append([]string(nil), keys[start:]...), keys[:start]...)
	}
	if len(keys) > imageBillingPageSize {
		keys = keys[:imageBillingPageSize]
	}
	if len(keys) > 0 {
		s.billingScanCursor = keys[len(keys)-1]
	}
	s.mu.Unlock()
	for index, key := range keys {
		if index >= imageBillingPageSize || ctx.Err() != nil || s.billingCtx.Err() != nil {
			break
		}
		s.resolveImageBillingCost(ctx, key)
		s.settleTaskBilling(key)
	}
}

func (s *ImageTaskService) resolveImageBillingCost(parent context.Context, key string) {
	s.mu.Lock()
	task := s.billingTaskLocked(key)
	resolver := s.billingCostResolver
	if task == nil || resolver == nil || s.billingStorageErrorLocked() != nil ||
		task["billing_plan"] != nil || task["billing_state"] == "manual_review" ||
		!imageBillingRequiresCredits(task) ||
		(util.ToBool(task["billing_execution_started"]) && !util.ToBool(task["billing_execution_finished"])) {
		s.mu.Unlock()
		return
	}
	evidence := util.AsMapSlice(cloneImageBillingValue(task["billing_evidence"]))
	pending := []map[string]any{}
	for _, row := range evidence {
		if row["cost_status"] == "confirmed" || row["submission_status"] == "unsubmitted" {
			continue
		}
		// A completed gateway-proxied image is not a video task binding. A
		// generic /tasks lookup can select a different account after restart.
		if row["studio_terminal_receipt"] == true && util.Clean(row["studio_receipt_token"]) == "" {
			setImageBillingFailure(task, "manual_review", "missing_original_provider_cost")
			_ = s.saveLocked()
			s.mu.Unlock()
			return
		}
		if util.Clean(row["upstream_task_id"]) == "" || util.Clean(row["binding_owner_id"]) == "" {
			setImageBillingFailure(task, "manual_review", "missing_upstream_provenance")
			_ = s.saveLocked()
			s.mu.Unlock()
			return
		}
		pending = append(pending, row)
	}
	if len(pending) > imageBillingPageSize {
		setImageBillingFailure(task, "manual_review", "too_many_pending_batches")
		_ = s.saveLocked()
		s.mu.Unlock()
		return
	}
	if len(pending) == 0 {
		s.mu.Unlock()
		return
	}
	attempt := util.ToInt(task["billing_resolver_attempts"], 0)
	for _, row := range pending {
		if row["studio_terminal_receipt"] == true {
			now := time.Now()
			if int64(util.ToInt(task["billing_receipt_retry_at"], 0)) > now.Unix() {
				s.mu.Unlock()
				return
			}
			task["billing_receipt_retry_at"] = now.Add(imageBillingInterval << min(attempt, 5)).Unix()
			break
		}
	}
	if attempt >= imageBillingAttempts {
		setImageBillingFailure(task, "manual_review", "resolver_attempts_exhausted")
		_ = s.saveLocked()
		s.mu.Unlock()
		return
	}
	task["billing_resolver_attempts"] = attempt + 1
	if s.saveLocked() != nil {
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()
	for _, row := range pending {
		if parent.Err() != nil || s.billingCtx.Err() != nil {
			return
		}
		ctx, cancel := context.WithTimeout(parent, imageBillingTimeout)
		stop := context.AfterFunc(s.billingCtx, cancel)
		result, err := resolver(ctx, util.StringMap(cloneImageBillingValue(row)))
		stop()
		cancel()
		if err != nil {
			s.mu.Lock()
			task = s.billingTaskLocked(key)
			if task["billing_plan"] == nil && task["billing_state"] != "manual_review" {
				setImageBillingFailure(task, "cost_pending", "resolver_unavailable")
				_ = s.saveLocked()
			}
			s.mu.Unlock()
			continue
		}
		// Query results cannot move a submitted task to a new account or ID.
		next := normalizeImageBillingEvidence(result)
		if next["submission_status"] != "submitted" {
			next["submission_status"] = row["submission_status"]
		}
		if next["query_binding"] == nil && row["query_binding"] != nil {
			next["query_binding"] = cloneImageBillingValue(row["query_binding"])
		}
		for _, field := range []string{"upstream_task_id", "binding_owner_id", "account_id", "model"} {
			oldValue := util.Clean(row[field])
			newValue := util.Clean(next[field])
			if oldValue != "" && newValue != "" && oldValue != newValue {
				s.mu.Lock()
				setImageBillingFailure(task, "manual_review", "conflicting_provenance")
				_ = s.saveLocked()
				s.mu.Unlock()
				return
			}
			if newValue == "" {
				next[field] = row[field]
			}
		}
		if s.recordBillingEvidence(key, []map[string]any{next}, false) != nil {
			return
		}
	}
}

// Close cancels the owned resolver and bounded bridge calls, and joins the
// reconciler. Generation cancellation retains its durable evidence and reserve.
func (s *ImageTaskService) Close() {
	s.mu.Lock()
	if !s.closed {
		s.closed = true
		s.billingCancel()
		for _, cancel := range s.cancels {
			cancel()
		}
		s.creationUnitCond.Broadcast()
	}
	s.mu.Unlock()
	s.billingWG.Wait()
}
