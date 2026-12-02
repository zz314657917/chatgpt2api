package service

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"

	"chatgpt2api/internal/util"
)

func imageBillingAccountEvidence(credits any) map[string]any {
	evidence := imageBillingTestEvidence("actual-upstream-task", credits)
	delete(evidence, "account_id")
	evidence["query_binding"] = map[string]any{
		"owner_id": "original-query-owner", "group_id": "original-group",
		"gateway_base_url": "https://fixture.test", "credential_sha256": "credential-digest",
	}
	return evidence
}

func imageBillingAccountAssertManual(t *testing.T, row map[string]any) {
	t.Helper()
	if row["billing_state"] != "manual_review" || row["billing_failure_code"] != "missing_upstream_account_id" ||
		row["billing_consumed_amount"] != nil {
		t.Fatalf("missing actual account must remain manual: %#v", row)
	}
	for _, evidence := range util.AsMapSlice(row["billing_evidence"]) {
		if util.Clean(evidence["account_id"]) != "" {
			t.Fatalf("actual account was fabricated: %#v", evidence)
		}
	}
}

type imageBillingAccountReserveTimeoutLedger struct {
	*imageBillingDecimalLedger
	timedOut atomic.Bool
}

func (b *imageBillingAccountReserveTimeoutLedger) ReserveTask(ctx context.Context, identity Identity, task map[string]any, amount float64, ref BillingReference) error {
	if err := b.imageBillingDecimalLedger.ReserveTask(ctx, identity, task, amount, ref); err != nil {
		return err
	}
	if !b.timedOut.Swap(true) {
		return context.DeadlineExceeded
	}
	return nil
}

func TestImageBillingAccountInitialIntentZeroAndLegacyUnknown(t *testing.T) {
	for _, legacyUnknown := range []bool{false, true} {
		t.Run(fmt.Sprintf("legacy_unknown_%v", legacyUnknown), func(t *testing.T) {
			store := newImageBillingMemoryStore()
			ledger := &imageBillingAccountReserveTimeoutLedger{imageBillingDecimalLedger: &imageBillingDecimalLedger{}}
			var generations atomic.Int32
			handler := func(context.Context, Identity, map[string]any) (map[string]any, error) {
				generations.Add(1)
				return nil, fmt.Errorf("must not generate after ambiguous reserve")
			}
			svc := newImageTaskService(store, handler, nil, nil, nil, nil)
			defer svc.Close()
			svc.SetExternalBilling(ledger)
			if err := imageBillingSubmit(svc, "intent-account", util.ImageModelGPTOfficial); err == nil {
				t.Fatal("ambiguous initial reservation was reported successful")
			}
			before := imageBillingRecord(svc, "intent-account")
			raw, err := store.LoadJSONDocument(imageBillingDocument)
			if err != nil {
				t.Fatal(err)
			}
			persisted := util.AsMapSlice(util.StringMap(raw)["records"])[0]
			net, calls := ledger.snapshot()
			if generations.Load() != 0 || calls != 1 || before["data"] != nil ||
				util.ToBool(before["billing_execution_started"]) || util.ToBool(before["billing_reserve_ack"]) ||
				util.ToInt(before["billing_output_count"], -1) != 0 ||
				util.ToInt(persisted["billing_output_count"], -1) != 0 {
				t.Fatalf("new intent lost known initial zero before generation: calls=%d generations=%d row=%#v persisted=%#v",
					calls, generations.Load(), before, persisted)
			}
			imageBillingAssertExactDecimal(t, net, fmt.Sprint(util.StringMap(before["billing_reservation"])["amount"]))
			if legacyUnknown {
				// Emulate an older durable intent with no output-count evidence.
				// Recovery must not apply the new-intent initialization to it.
				svc.mu.Lock()
				delete(svc.tasks[taskKey(ownerID(imageBillingIdentity()), "intent-account")], "billing_output_count")
				err = svc.saveLocked()
				svc.mu.Unlock()
				if err != nil {
					t.Fatal(err)
				}
			}
			svc.Close()
			restored := newImageTaskService(store, handler, nil, nil, nil, nil)
			defer restored.Close()
			restored.SetExternalBilling(ledger)
			after := imageBillingRecord(restored, "intent-account")
			netAfter, callsAfter := ledger.snapshot()
			if generations.Load() != 0 || !util.ToBool(after["billing_reserve_ack"]) ||
				!reflect.DeepEqual(before["billing_reservation"], after["billing_reservation"]) {
				t.Fatalf("recovery generated or replaced the original reservation: %#v", after)
			}
			if legacyUnknown {
				imageBillingAccountAssertManual(t, after)
				if after["billing_output_count"] != nil || netAfter != net || callsAfter != 2 {
					t.Fatalf("legacy unknown output became zero/refunded: calls=%d net=%s row=%#v", callsAfter, netAfter, after)
				}
			} else {
				if after["billing_state"] != "settled" || util.ToInt(after["billing_consumed_amount"], -1) != 0 ||
					util.ToInt(after["billing_output_count"], -1) != 0 || callsAfter != 3 || netAfter != "0.00000000" {
					t.Fatalf("known initial zero did not ACK original key then refund: calls=%d net=%s row=%#v", callsAfter, netAfter, after)
				}
				imageBillingAssertExactDecimal(t, after["billing_expected_balance"], "0")
				imageBillingAssertExactDecimal(t, after["billing_net_balance"], "0")
				imageBillingAssertExactDecimal(t, after["billing_refund_balance"], net)
			}
		})
	}
}

func TestImageBillingTerminalGatewayMissingCostNeverPollsAnotherAccount(t *testing.T) {
	store, ledger := newImageBillingMemoryStore(), &imageBillingDecimalLedger{}
	row := imageBillingTestEvidence("upstream-task", nil)
	row["account_id"] = "17"
	row["cost_status"] = "pending"
	row["studio_terminal_receipt"] = true
	svc := newImageTaskService(store, func(context.Context, Identity, map[string]any) (map[string]any, error) {
		return imageBillingResult([]map[string]any{row}), nil
	}, nil, nil, nil, nil)
	defer svc.Close()
	svc.SetExternalBilling(ledger)
	if err := imageBillingSubmit(svc, "bridge-missing", util.ImageModelGPTOfficial); err != nil {
		t.Fatal(err)
	}
	waitImageBilling(t, svc, "bridge-missing", func(row map[string]any) bool {
		return imageBillingFinished(row) && row["billing_state"] == "cost_pending"
	})
	svc.Close()
	restored := newImageTaskService(store, nil, nil, nil, nil, nil)
	defer restored.Close()
	restored.SetExternalBilling(ledger)
	restored.SetBillingCostResolver(func(context.Context, map[string]any) (map[string]any, error) {
		t.Fatal("generic task route used for a completed gateway receipt")
		return nil, nil
	})
	restored.reconcileImageBilling(context.Background())
	after := imageBillingRecord(restored, "bridge-missing")
	if after["billing_state"] != "manual_review" || after["billing_consumed_amount"] != nil || after["billing_failure_code"] != "missing_original_provider_cost" {
		t.Fatalf("unconfirmed original cost incorrectly finalized: %#v", after)
	}
}

func TestImageBillingStudioLateReceiptRestartExactlyOnce(t *testing.T) {
	store, ledger := newImageBillingMemoryStore(), &imageBillingDecimalLedger{}
	known := imageBillingTestEvidence("one", "1.25")
	pending := imageBillingTestEvidence("two", nil)
	pending["account_id"] = "17"
	known["account_id"] = "17"
	pending["studio_terminal_receipt"] = true
	pending["studio_receipt_token"] = "test-ticket"
	pending["cost_status"] = "pending"
	ctx := context.Background()
	const id = "late-restart"
	svc := newImageTaskService(store, func(context.Context, Identity, map[string]any) (map[string]any, error) {
		return imageBillingResult([]map[string]any{known, pending}), nil
	}, nil, nil, nil, nil)
	defer svc.Close()
	svc.SetExternalBilling(ledger)
	if err := imageBillingSubmit(svc, id, util.ImageModelGPTOfficial); err != nil {
		t.Fatal(err)
	}
	waitImageBilling(t, svc, id, func(row map[string]any) bool {
		return imageBillingFinished(row) && row["billing_state"] == "cost_pending"
	})
	var reads atomic.Int32
	svc.SetBillingCostResolver(func(context.Context, map[string]any) (map[string]any, error) {
		reads.Add(1)
		return nil, fmt.Errorf("receipt delayed")
	})
	svc.reconcileImageBilling(ctx)
	svc.reconcileImageBilling(ctx)
	if reads.Load() != 1 {
		t.Fatalf("backoff ignored: %d", reads.Load())
	}
	svc.Close()
	restored := newImageTaskService(store, nil, nil, nil, nil, nil)
	defer restored.Close()
	restored.SetExternalBilling(ledger)
	restored.SetBillingCostResolver(func(_ context.Context, row map[string]any) (map[string]any, error) {
		if row["upstream_task_id"] != "two" || row["studio_receipt_token"] != "test-ticket" || row["account_id"] != "17" {
			t.Fatal("original task ticket lost")
		}
		reads.Add(1)
		row["cost_status"] = "confirmed"
		row["credits_cost"] = "3"
		return row, nil
	})
	restored.reconcileImageBilling(ctx)
	if reads.Load() != 1 {
		t.Fatal("restart bypassed backoff")
	}
	key := taskKey(ownerID(imageBillingIdentity()), id)
	restored.mu.Lock()
	delete(restored.billingTaskLocked(key), "billing_receipt_retry_at")
	restored.mu.Unlock()
	restored.reconcileImageBilling(ctx)
	after := imageBillingRecord(restored, id)
	if after["billing_state"] != "settled" || reads.Load() != 2 {
		t.Fatalf("not settled: %#v", after)
	}
	imageBillingAssertExactDecimal(t, after["billing_expected_apimart_cost"], "0.425")
	imageBillingAssertExactDecimal(t, after["billing_consumed_amount"], "3570")
	net, calls := ledger.snapshot()
	restored.Close()
	again := newImageTaskService(store, nil, nil, nil, nil, nil)
	defer again.Close()
	again.SetExternalBilling(ledger)
	again.reconcileImageBilling(ctx)
	if next, n := ledger.snapshot(); next != net || n != calls {
		t.Fatal("replayed settlement changed balance")
	}
}

func TestImageBillingAccountPendingCreditsQueryOriginalBinding(t *testing.T) {
	for _, test := range []struct {
		name, credits string
		confirmed     bool
		account       bool
		state         string
	}{
		{"confirmed_normal_no_account", "1.1055", true, false, "manual_review"},
		{"confirmed_zero_no_account", "0", true, false, "manual_review"},
		{"still_pending_no_account", "", false, false, "cost_pending"},
		{"confirmed_actual_account", "1.1055", true, true, "settled"},
	} {
		t.Run(test.name, func(t *testing.T) {
			store, ledger := newImageBillingMemoryStore(), &imageBillingDecimalLedger{}
			evidence := imageBillingAccountEvidence(nil)
			evidence["cost_status"] = "pending"
			handler := func(context.Context, Identity, map[string]any) (map[string]any, error) {
				return imageBillingResult([]map[string]any{evidence}), nil
			}
			svc := newImageTaskService(store, handler, nil, nil, nil, nil)
			defer svc.Close()
			svc.SetExternalBilling(ledger)
			if err := imageBillingSubmit(svc, "pending-account", util.ImageModelGPTOfficial); err != nil {
				t.Fatal(err)
			}
			before := waitImageBilling(t, svc, "pending-account", func(row map[string]any) bool {
				return imageBillingFinished(row) && (row["billing_state"] == "cost_pending" || row["billing_state"] == "manual_review")
			})
			if before["billing_state"] != "cost_pending" || before["billing_plan"] != nil || before["billing_consumed_amount"] != nil {
				t.Fatalf("missing account blocked pending cost query: %#v", before)
			}
			net, calls := ledger.snapshot()
			if calls != 1 {
				t.Fatalf("pending cost changed reservation: calls=%d row=%#v", calls, before)
			}
			svc.Close()
			restored := newImageTaskService(store, nil, nil, nil, nil, nil)
			defer restored.Close()
			restored.SetExternalBilling(ledger)
			queries := 0
			restored.SetBillingCostResolver(func(_ context.Context, row map[string]any) (map[string]any, error) {
				queries++
				if util.Clean(row["account_id"]) != "" || row["upstream_task_id"] != evidence["upstream_task_id"] ||
					row["binding_owner_id"] != evidence["binding_owner_id"] ||
					!reflect.DeepEqual(row["query_binding"], evidence["query_binding"]) {
					t.Fatalf("pending query changed original identity/binding: %#v", row)
				}
				if test.confirmed {
					row["credits_cost"], row["cost_status"] = test.credits, "confirmed"
				}
				if test.account {
					row["account_id"] = "resolved-actual-upstream-account"
				}
				return row, nil
			})
			restored.reconcileImageBilling(context.Background())
			after := imageBillingRecord(restored, "pending-account")
			netAfter, callsAfter := ledger.snapshot()
			if queries != 1 || after["billing_state"] != test.state ||
				!reflect.DeepEqual(before["billing_reservation"], after["billing_reservation"]) {
				t.Fatalf("pending account resolution: queries=%d calls=%d row=%#v", queries, callsAfter, after)
			}
			rows := util.AsMapSlice(after["billing_evidence"])
			if len(rows) != 1 || rows[0]["upstream_task_id"] != evidence["upstream_task_id"] ||
				rows[0]["binding_owner_id"] != evidence["binding_owner_id"] ||
				!reflect.DeepEqual(rows[0]["query_binding"], evidence["query_binding"]) ||
				(test.confirmed && rows[0]["credits_cost"] != test.credits) {
				t.Fatalf("resolution lost raw credit/query proof: %#v", after)
			}
			if test.account {
				if rows[0]["account_id"] != "resolved-actual-upstream-account" || callsAfter != 4 {
					t.Fatalf("confirmed actual account did not settle: %#v", after)
				}
				imageBillingAssertExactDecimal(t, netAfter, "0.92862000")
				imageBillingAssertExactDecimal(t, after["billing_expected_balance"], netAfter)
				imageBillingAssertExactDecimal(t, after["billing_net_balance"], netAfter)
			} else {
				if netAfter != net || callsAfter != calls || after["billing_plan"] != nil || after["billing_consumed_amount"] != nil ||
					util.Clean(rows[0]["account_id"]) != "" {
					t.Fatalf("account was guessed or pending/manual billed: calls=%d net=%s row=%#v", callsAfter, netAfter, after)
				}
				if test.confirmed {
					imageBillingAccountAssertManual(t, after)
					proof := imageBillingAccountPlanProof(after)
					restored.SetBillingCostResolver(func(context.Context, map[string]any) (map[string]any, error) {
						queries++
						return imageBillingTestEvidence("actual-upstream-task", test.credits), nil
					})
					restored.reconcileImageBilling(context.Background())
					restored.settleTaskBilling(taskKey(ownerID(imageBillingIdentity()), "pending-account"))
					latched := imageBillingRecord(restored, "pending-account")
					imageBillingAccountAssertManual(t, latched)
					latchedNet, latchedCalls := ledger.snapshot()
					if queries != 1 || latchedNet != net || latchedCalls != calls ||
						!reflect.DeepEqual(proof, imageBillingAccountPlanProof(latched)) {
						t.Fatalf("manual missing account resumed automatically: queries=%d row=%#v", queries, latched)
					}
				}
			}
		})
	}
}

func TestImageBillingAccountMissingConfirmedNormalAndZero(t *testing.T) {
	for _, test := range []struct {
		name, credits string
		blankAccount  bool
	}{
		{"normal_surcharge", "1.1055", false},
		{"normal_refund", "0.1", false},
		{"confirmed_zero", "0", false},
		{"blank_account", "1.1055", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			store, ledger := newImageBillingMemoryStore(), &imageBillingDecimalLedger{}
			evidence := imageBillingAccountEvidence(test.credits)
			if test.blankAccount {
				evidence["account_id"] = " \t "
			}
			handler := func(_ context.Context, _ Identity, payload map[string]any) (map[string]any, error) {
				callback := payload["billing_evidence_callback"].(func([]map[string]any) error)
				for range 2 {
					if err := callback([]map[string]any{evidence}); err != nil {
						return nil, err
					}
				}
				return imageBillingResult([]map[string]any{evidence}), nil
			}
			svc := newImageTaskService(store, handler, nil, nil, nil, nil)
			defer svc.Close()
			svc.SetExternalBilling(ledger)
			if err := imageBillingSubmit(svc, "missing-account", util.ImageModelGPTOfficial); err != nil {
				t.Fatal(err)
			}
			row := waitImageBilling(t, svc, "missing-account", func(row map[string]any) bool {
				return imageBillingFinished(row) && (row["billing_state"] == "manual_review" || row["billing_state"] == "settled")
			})
			imageBillingAccountAssertManual(t, row)
			net, calls := ledger.snapshot()
			if calls != 1 || !util.ToBool(row["billing_reserve_ack"]) || row["billing_plan"] != nil ||
				row["billing_expected_balance"] != nil || row["billing_refund_balance"] != nil || row["billing_surcharge_balance"] != nil {
				t.Fatalf("missing account reached final money operations: net=%s calls=%d row=%#v", net, calls, row)
			}
			imageBillingAssertExactDecimal(t, row["billing_net_balance"], net)
			imageBillingAssertExactDecimal(t, util.StringMap(row["billing_reservation"])["amount"], net)
			rows := util.AsMapSlice(row["billing_evidence"])
			if len(rows) != 1 || rows[0]["credits_cost"] != test.credits ||
				rows[0]["upstream_task_id"] != evidence["upstream_task_id"] ||
				rows[0]["binding_owner_id"] != evidence["binding_owner_id"] ||
				rows[0]["model"] != evidence["model"] || rows[0]["amount_unit"] != evidence["amount_unit"] ||
				rows[0]["conversion_rule"] != evidence["conversion_rule"] ||
				!reflect.DeepEqual(rows[0]["query_binding"], evidence["query_binding"]) ||
				util.StringMap(row["billing_exchange_snapshot"])["conversion_rule"] != "credits_cost/10*7*1.2" {
				t.Fatalf("manual account reconciliation lost original proof: %#v", row)
			}
			doc, err := store.LoadJSONDocument(imageBillingDocument)
			if err != nil {
				t.Fatal(err)
			}
			imageBillingAccountAssertManual(t, util.AsMapSlice(util.StringMap(doc)["records"])[0])
		})
	}
}

func TestImageBillingAccountDuplicateConcurrentRepairAndRestart(t *testing.T) {
	store, ledger := newImageBillingMemoryStore(), &imageBillingDecimalLedger{}
	evidence := imageBillingAccountEvidence("1.1055")
	var generations, queries atomic.Int32
	handler := func(context.Context, Identity, map[string]any) (map[string]any, error) {
		generations.Add(1)
		return imageBillingResult([]map[string]any{evidence}), nil
	}
	svc := newImageTaskService(store, handler, nil, nil, nil, nil)
	defer svc.Close()
	svc.SetExternalBilling(ledger)
	if err := imageBillingSubmit(svc, "account-retries", util.ImageModelGPTOfficial); err != nil {
		t.Fatal(err)
	}
	row := waitImageBilling(t, svc, "account-retries", func(row map[string]any) bool {
		return imageBillingFinished(row) && (row["billing_state"] == "manual_review" || row["billing_state"] == "settled")
	})
	imageBillingAccountAssertManual(t, row)
	netBefore, callsBefore := ledger.snapshot()
	svc.SetBillingCostResolver(func(context.Context, map[string]any) (map[string]any, error) {
		queries.Add(1)
		return imageBillingTestEvidence("actual-upstream-task", "1.1055"), nil
	})
	svc.StartBillingReconciler(context.Background())
	key := taskKey(ownerID(imageBillingIdentity()), "account-retries")
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			if err := svc.recordBillingEvidence(key, []map[string]any{evidence}, true); err != nil {
				t.Errorf("duplicate callback: %v", err)
			}
			svc.RepairDiagnostics(ImageTaskRepairOptions{})
			svc.reconcileImageBilling(context.Background())
			svc.settleTaskBilling(key)
			if err := imageBillingSubmit(svc, "account-retries", util.ImageModelGPTOfficial); err != nil {
				t.Errorf("duplicate task: %v", err)
			}
		})
	}
	wg.Wait()
	svc.Close()
	restored := newImageTaskService(store, handler, nil, nil, nil, nil)
	defer restored.Close()
	restored.SetExternalBilling(ledger)
	restored.reconcileImageBilling(context.Background())
	if err := imageBillingSubmit(restored, "account-retries", util.ImageModelGPTOfficial); err != nil {
		t.Fatal(err)
	}
	imageBillingAccountAssertManual(t, imageBillingRecord(restored, "account-retries"))
	netAfter, callsAfter := ledger.snapshot()
	if netAfter != netBefore || callsAfter != callsBefore || generations.Load() != 1 || queries.Load() != 0 {
		t.Fatalf("missing account bypassed manual: net=%s->%s calls=%d->%d generations=%d queries=%d",
			netBefore, netAfter, callsBefore, callsAfter, generations.Load(), queries.Load())
	}
}

// Build a durable legacy plan using complete original evidence, then remove the
// account to emulate the account-optional R2 input. Only acknowledged prefixes
// affect the fixture ledger, exactly as recorded by its cursor and net.
func imageBillingAccountSavedPlan(t *testing.T, credits string, next int, fixed, unsubmitted bool) (*ImageTaskService, *imageBillingMemoryStore, *imageBillingDecimalLedger) {
	t.Helper()
	store, ledger := newImageBillingMemoryStore(), &imageBillingDecimalLedger{}
	svc := newImageTaskService(store, nil, nil, nil, nil, nil)
	t.Cleanup(svc.Close)
	svc.SetExternalBilling(ledger)
	model := util.ImageModelGPTOfficial
	if fixed {
		model = util.ImageModelGPT
	}
	evidence := imageBillingTestEvidence("actual-upstream-task", credits)
	evidence["model"] = model
	row := map[string]any{
		"id": "saved-account-plan", "owner_id": ownerID(imageBillingIdentity()), "mode": "generate",
		"model": model, "status": TaskStatusSuccess, "count": 1,
		"created_at": util.NowLocal(), "updated_at": util.NowLocal(),
		imageTaskBillingProviderKey: AuthProviderSub2API, imageTaskBillingChargeKey: "saved-reservation-key",
		imageTaskBillingChargedAmountKey: 219, imageTaskBillingUnitAmountKey: 219,
		imageTaskExternalChargedAmountKey: 0.219, imageTaskExternalChargedUnitKey: imageTaskExternalAmountUnitBalance,
		imageTaskExternalModelKey: model, "data": []map[string]any{{"url": "https://fixture.test/image"}},
	}
	initializeImageBillingReservation(row)
	row["billing_evidence"] = []map[string]any{evidence}
	row["billing_submission_status"] = "submitted"
	row["billing_execution_finished"] = true
	row["billing_output_count"] = 1
	row["billing_reserve_ack"] = true
	row["billing_reserve_attempts"] = 1
	row["billing_net_balance"] = 0.219
	row["billing_net_status"] = "confirmed"
	if unsubmitted {
		evidence["submission_status"] = "unsubmitted"
		delete(evidence, "account_id")
		delete(evidence, "upstream_task_id")
		delete(evidence, "credits_cost")
		row["billing_submission_status"] = "unsubmitted"
		row["billing_output_count"] = 0
		row["status"] = TaskStatusError
		delete(row, "data")
	}
	reservation := util.StringMap(row["billing_reservation"])
	if err := executeImageBillingStep(context.Background(), ledger, imageBillingIdentity(), reservation); err != nil {
		t.Fatal(err)
	}
	key := taskKey(ownerID(imageBillingIdentity()), "saved-account-plan")
	svc.mu.Lock()
	svc.tasks[key] = row
	frozen := svc.freezeImageBillingPlanLocked(row)
	svc.mu.Unlock()
	if !frozen {
		t.Fatalf("valid plan fixture failed to freeze: %#v", row)
	}
	steps := util.AsMapSlice(util.StringMap(row["billing_plan"])["steps"])
	if next > len(steps) {
		t.Fatalf("invalid fixture ACK cursor %d/%d", next, len(steps))
	}
	for _, step := range steps[:next] {
		if err := executeImageBillingStep(context.Background(), ledger, imageBillingIdentity(), step); err != nil {
			t.Fatal(err)
		}
	}
	svc.mu.Lock()
	row["billing_plan_next"] = next
	row["billing_attempts"] = 2
	updateImageBillingNet(row, steps[:next])
	delete(evidence, "account_id")
	saveErr := svc.saveLocked()
	svc.mu.Unlock()
	if saveErr != nil {
		t.Fatal(saveErr)
	}
	return svc, store, ledger
}

func imageBillingAccountPlanProof(row map[string]any) any {
	proof := map[string]any{}
	for _, key := range []string{
		"billing_reservation", "billing_reserve_ack", "billing_reserve_attempts",
		"billing_plan", "billing_plan_next", "billing_attempts", "billing_net_balance", "billing_net_status",
		"billing_evidence", "billing_exchange_snapshot", "billing_expected_balance",
		"billing_expected_apimart_cost", "billing_surcharge_balance", "billing_refund_balance",
		"billing_submission_status", "billing_output_count",
	} {
		proof[key] = row[key]
	}
	return cloneImageBillingValue(proof)
}

func TestImageBillingAccountSavedPlanBlocksNextStepPreservesACKAndNet(t *testing.T) {
	for _, test := range []struct {
		name, credits string
		next          int
		unknownNet    bool
	}{
		{"before_refund", "0.1", 0, false},
		{"refund_ack_before_commit", "0.1", 1, false},
		{"commit_ack_before_surcharge", "1.1055", 1, false},
		{"surcharge_ack_before_commit", "1.1055", 2, false},
		{"confirmed_zero_before_refund", "0", 0, false},
		{"all_acks_before_completion", "0.1", 2, false},
		{"unknown_net_preserved", "1.1055", 1, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			svc, store, ledger := imageBillingAccountSavedPlan(t, test.credits, test.next, false, false)
			key := taskKey(ownerID(imageBillingIdentity()), "saved-account-plan")
			if test.unknownNet {
				svc.mu.Lock()
				svc.tasks[key]["billing_net_status"] = "unknown"
				err := svc.saveLocked()
				svc.mu.Unlock()
				if err != nil {
					t.Fatal(err)
				}
			}
			before := imageBillingRecord(svc, "saved-account-plan")
			proof := imageBillingAccountPlanProof(before)
			netBefore, callsBefore := ledger.snapshot()
			svc.Close()
			restored := newImageTaskService(store, nil, nil, nil, nil, nil)
			defer restored.Close()
			restored.SetExternalBilling(ledger)
			restored.settleTaskBilling(key)
			restored.RepairDiagnostics(ImageTaskRepairOptions{})
			restored.reconcileImageBilling(context.Background())
			after := imageBillingRecord(restored, "saved-account-plan")
			imageBillingAccountAssertManual(t, after)
			netAfter, callsAfter := ledger.snapshot()
			if netAfter != netBefore || callsAfter != callsBefore ||
				!reflect.DeepEqual(proof, imageBillingAccountPlanProof(after)) {
				t.Fatalf("blocked plan changed prior operations: net=%s->%s calls=%d->%d before=%#v after=%#v",
					netBefore, netAfter, callsBefore, callsAfter, proof, imageBillingAccountPlanProof(after))
			}
		})
	}
}

func TestImageBillingAccountSavedPlanDirectFreezeGuard(t *testing.T) {
	svc, _, ledger := imageBillingAccountSavedPlan(t, "1.1055", 1, false, false)
	before := imageBillingRecord(svc, "saved-account-plan")
	svc.mu.Lock()
	ok := svc.freezeImageBillingPlanLocked(svc.tasks[taskKey(ownerID(imageBillingIdentity()), "saved-account-plan")])
	svc.mu.Unlock()
	after := imageBillingRecord(svc, "saved-account-plan")
	if ok {
		t.Fatal("saved plan bypassed account validation during freeze/replay")
	}
	imageBillingAccountAssertManual(t, after)
	_, calls := ledger.snapshot()
	if calls != 2 || !reflect.DeepEqual(imageBillingAccountPlanProof(before), imageBillingAccountPlanProof(after)) {
		t.Fatalf("guard rewrote immutable plan: before=%#v after=%#v", before, after)
	}
}

func TestImageBillingAccountSavedPlanIncompleteSubmission(t *testing.T) {
	for _, test := range []struct {
		name, credits string
		next          int
		unsubmitted   bool
		mutate        func(map[string]any)
	}{
		{"evidence_unknown", "1.1055", 1, false, func(row map[string]any) {
			util.AsMapSlice(row["billing_evidence"])[0]["submission_status"] = "unknown"
			row["billing_submission_status"] = "unknown"
		}},
		{"evidence_missing_submission", "0.1", 1, false, func(row map[string]any) {
			delete(util.AsMapSlice(row["billing_evidence"])[0], "submission_status")
			row["billing_submission_status"] = "unknown"
		}},
		{"no_evidence_unknown", "1.1055", 1, false, func(row map[string]any) {
			delete(row, "billing_evidence")
			row["billing_submission_status"] = "unknown"
		}},
		{"no_evidence_missing_submission", "0.1", 1, false, func(row map[string]any) {
			delete(row, "billing_evidence")
			delete(row, "billing_submission_status")
		}},
		{"unsubmitted_nonzero_plan", "1.1055", 1, false, func(row map[string]any) {
			util.AsMapSlice(row["billing_evidence"])[0]["submission_status"] = "unsubmitted"
			row["billing_submission_status"] = "unsubmitted"
			row["billing_output_count"] = 0
			delete(row, "data")
		}},
		{"unsubmitted_zero_unknown_overall", "0", 0, true, func(row map[string]any) {
			row["billing_submission_status"] = "unknown"
		}},
		{"unsubmitted_zero_with_output", "0", 0, true, func(row map[string]any) {
			row["data"] = []map[string]any{{"url": "https://fixture.test/image"}}
			row["billing_output_count"] = 1
		}},
		{"unsubmitted_zero_unknown_output_count", "0", 0, true, func(row map[string]any) {
			delete(row, "billing_output_count")
		}},
		{"zero_unknown_evidence", "0", 0, true, func(row map[string]any) {
			util.AsMapSlice(row["billing_evidence"])[0]["submission_status"] = "unknown"
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			svc, store, ledger := imageBillingAccountSavedPlan(t, test.credits, test.next, false, test.unsubmitted)
			key := taskKey(ownerID(imageBillingIdentity()), "saved-account-plan")
			svc.mu.Lock()
			test.mutate(svc.tasks[key])
			svc.tasks[key]["billing_net_status"] = "unknown"
			err := svc.saveLocked()
			svc.mu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			before := imageBillingRecord(svc, "saved-account-plan")
			proof := imageBillingAccountPlanProof(before)
			netBefore, callsBefore := ledger.snapshot()
			svc.Close()
			restored := newImageTaskService(store, nil, nil, nil, nil, nil)
			defer restored.Close()
			restored.SetExternalBilling(ledger)
			restored.settleTaskBilling(key)
			restored.RepairDiagnostics(ImageTaskRepairOptions{})
			restored.reconcileImageBilling(context.Background())
			after := imageBillingRecord(restored, "saved-account-plan")
			imageBillingAccountAssertManual(t, after)
			netAfter, callsAfter := ledger.snapshot()
			if netAfter != netBefore || callsAfter != callsBefore ||
				!reflect.DeepEqual(proof, imageBillingAccountPlanProof(after)) {
				t.Fatalf("incomplete submission bypassed saved-plan account guard: net=%s->%s calls=%d->%d before=%#v after=%#v",
					netBefore, netAfter, callsBefore, callsAfter, proof, imageBillingAccountPlanProof(after))
			}
		})
	}
}

func TestImageBillingAccountMixedSubmittedAndUnsubmitted(t *testing.T) {
	for _, test := range []struct {
		name, credits, balance string
		saved                  bool
		next, calls            int
	}{
		{"new_surcharge", "1.1055", "0.92862000", false, 0, 4},
		{"new_refund", "0.1", "0.08400000", false, 0, 3},
		{"new_zero", "0", "0.00000000", false, 0, 2},
		{"saved_surcharge_after_commit", "1.1055", "0.92862000", true, 1, 4},
		{"saved_refund_after_refund", "0.1", "0.08400000", true, 1, 3},
		{"saved_zero_before_refund", "0", "0.00000000", true, 0, 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			submitted := imageBillingTestEvidence("actual-upstream-task", test.credits)
			submitted["query_binding"] = map[string]any{"owner_id": "original-query-owner", "credential_sha256": "credential-digest"}
			evidence := []map[string]any{submitted, {"submission_status": "unsubmitted"}}
			var svc *ImageTaskService
			var store *imageBillingMemoryStore
			var ledger *imageBillingDecimalLedger
			var frozenPlan any
			id := "mixed-account"
			if test.saved {
				id = "saved-account-plan"
				svc, store, ledger = imageBillingAccountSavedPlan(t, test.credits, test.next, false, false)
				svc.mu.Lock()
				row := svc.tasks[taskKey(ownerID(imageBillingIdentity()), id)]
				row["billing_evidence"] = evidence
				frozenPlan = cloneImageBillingValue(row["billing_plan"])
				err := svc.saveLocked()
				svc.mu.Unlock()
				if err != nil {
					t.Fatal(err)
				}
				svc.settleTaskBilling(taskKey(ownerID(imageBillingIdentity()), id))
			} else {
				store, ledger = newImageBillingMemoryStore(), &imageBillingDecimalLedger{}
				handler := func(_ context.Context, _ Identity, payload map[string]any) (map[string]any, error) {
					callback := payload["billing_evidence_callback"].(func([]map[string]any) error)
					for range 2 {
						if err := callback(evidence); err != nil {
							return nil, err
						}
					}
					return imageBillingResult(evidence), nil
				}
				svc = newImageTaskService(store, handler, nil, nil, nil, nil)
				svc.SetExternalBilling(ledger)
				if err := imageBillingSubmit(svc, id, util.ImageModelGPTOfficial); err != nil {
					t.Fatal(err)
				}
			}
			defer svc.Close()
			row := waitImageBilling(t, svc, id, func(row map[string]any) bool {
				return imageBillingFinished(row) && (row["billing_state"] == "manual_review" || row["billing_state"] == "settled")
			})
			if row["billing_state"] != "settled" {
				t.Fatalf("unsubmitted slot blocked valid submitted consumption: %#v", row)
			}
			net, calls := ledger.snapshot()
			if calls != test.calls || net != test.balance {
				t.Fatalf("mixed settlement: calls=%d want=%d net=%s want=%s", calls, test.calls, net, test.balance)
			}
			imageBillingAssertExactDecimal(t, row["billing_expected_balance"], test.balance)
			imageBillingAssertExactDecimal(t, row["billing_net_balance"], test.balance)
			if test.saved && !reflect.DeepEqual(frozenPlan, cloneImageBillingValue(row["billing_plan"])) {
				t.Fatal("mixed settlement recalculated the saved plan")
			}
			proofRows := util.AsMapSlice(row["billing_evidence"])
			if len(proofRows) != 2 || proofRows[0]["credits_cost"] != test.credits ||
				proofRows[0]["account_id"] != submitted["account_id"] ||
				!reflect.DeepEqual(proofRows[0]["query_binding"], submitted["query_binding"]) ||
				proofRows[1]["submission_status"] != "unsubmitted" || util.Clean(proofRows[1]["account_id"]) != "" {
				t.Fatalf("mixed settlement changed original consumption proof: %#v", proofRows)
			}
			proof := imageBillingAccountPlanProof(row)
			svc.Close()
			restored := newImageTaskService(store, nil, nil, nil, nil, nil)
			defer restored.Close()
			restored.SetExternalBilling(ledger)
			for range 3 {
				restored.settleTaskBilling(taskKey(ownerID(imageBillingIdentity()), id))
				restored.RepairDiagnostics(ImageTaskRepairOptions{})
				restored.reconcileImageBilling(context.Background())
			}
			after := imageBillingRecord(restored, id)
			netAfter, callsAfter := ledger.snapshot()
			if after["billing_state"] != "settled" || callsAfter != calls || netAfter != net ||
				!reflect.DeepEqual(proof, imageBillingAccountPlanProof(after)) {
				t.Fatalf("mixed plan replay duplicated billing or changed proof: calls=%d->%d net=%s->%s before=%#v after=%#v",
					calls, callsAfter, net, netAfter, proof, imageBillingAccountPlanProof(after))
			}
		})
	}
}

func TestImageBillingAccountUnsubmittedReceiptHandlerError(t *testing.T) {
	for _, hasOutput := range []bool{false, true} {
		t.Run(fmt.Sprintf("has_output_%v", hasOutput), func(t *testing.T) {
			store, ledger := newImageBillingMemoryStore(), &imageBillingDecimalLedger{}
			var generations atomic.Int32
			handler := func(_ context.Context, _ Identity, payload map[string]any) (map[string]any, error) {
				generations.Add(1)
				evidence := []map[string]any{{"submission_status": "unsubmitted"}, {"submission_status": "unsubmitted"}}
				if err := payload["billing_evidence_callback"].(func([]map[string]any) error)(evidence); err != nil {
					return nil, err
				}
				result := map[string]any{"billing_evidence": evidence}
				if hasOutput {
					result["data"] = []map[string]any{{"url": "https://fixture.test/image"}}
				}
				return result, fmt.Errorf("fixture generation failure")
			}
			svc := newImageTaskService(store, handler, nil, nil, nil, nil)
			defer svc.Close()
			svc.SetExternalBilling(ledger)
			if err := imageBillingSubmit(svc, "unsubmitted-handler", util.ImageModelGPTOfficial); err != nil {
				t.Fatal(err)
			}
			row := waitImageBilling(t, svc, "unsubmitted-handler", func(row map[string]any) bool {
				return imageBillingFinished(row) && (row["billing_state"] == "manual_review" || row["billing_state"] == "settled")
			})
			net, calls := ledger.snapshot()
			if generations.Load() != 1 || row["billing_submission_status"] != "unsubmitted" {
				t.Fatalf("did not execute the real unsubmitted error path: generations=%d row=%#v", generations.Load(), row)
			}
			reserved := fmt.Sprint(util.StringMap(row["billing_reservation"])["amount"])
			if hasOutput {
				imageBillingAccountAssertManual(t, row)
				if calls != 1 || util.ToInt(row["billing_output_count"], -1) != 1 {
					t.Fatalf("actual output was treated as zero: calls=%d net=%s row=%#v", calls, net, row)
				}
				imageBillingAssertExactDecimal(t, net, reserved)
			} else {
				if row["billing_state"] != "settled" || util.ToInt(row["billing_consumed_amount"], -1) != 0 ||
					util.ToInt(row["billing_output_count"], -1) != 0 || calls != 2 || net != "0.00000000" {
					t.Fatalf("same-process unsubmitted zero refund failed: calls=%d net=%s row=%#v", calls, net, row)
				}
				imageBillingAssertExactDecimal(t, row["billing_expected_balance"], "0")
				imageBillingAssertExactDecimal(t, row["billing_net_balance"], "0")
				imageBillingAssertExactDecimal(t, row["billing_refund_balance"], reserved)
			}
			proof := imageBillingAccountPlanProof(row)
			svc.Close()
			restored := newImageTaskService(store, nil, nil, nil, nil, nil)
			defer restored.Close()
			restored.SetExternalBilling(ledger)
			for range 3 {
				restored.settleTaskBilling(taskKey(ownerID(imageBillingIdentity()), "unsubmitted-handler"))
				restored.RepairDiagnostics(ImageTaskRepairOptions{})
				restored.reconcileImageBilling(context.Background())
			}
			after := imageBillingRecord(restored, "unsubmitted-handler")
			netAfter, callsAfter := ledger.snapshot()
			if after["billing_state"] != row["billing_state"] || netAfter != net || callsAfter != calls ||
				!reflect.DeepEqual(proof, imageBillingAccountPlanProof(after)) {
				t.Fatalf("unsubmitted handler replay changed billing: calls=%d->%d net=%s->%s before=%#v after=%#v",
					calls, callsAfter, net, netAfter, proof, imageBillingAccountPlanProof(after))
			}
		})
	}
}

func TestImageBillingAccountUnsubmittedZeroRecovery(t *testing.T) {
	for _, attempted := range []bool{false, true} {
		t.Run(fmt.Sprintf("initial_attempted_%v", attempted), func(t *testing.T) {
			store, ledger := newImageBillingMemoryStore(), &imageBillingDecimalLedger{}
			row := map[string]any{
				"id": "unsubmitted-account", "owner_id": ownerID(imageBillingIdentity()),
				"mode": "generate", "model": util.ImageModelGPTOfficial, "status": TaskStatusQueued,
				"created_at": util.NowLocal(), "updated_at": util.NowLocal(),
				imageTaskBillingProviderKey: AuthProviderSub2API, imageTaskBillingChargeKey: "unsubmitted-key",
				imageTaskExternalChargedAmountKey: 0.219, imageTaskExternalModelKey: util.ImageModelGPTOfficial,
				"billing_output_count": 0,
			}
			initializeImageBillingReservation(row)
			if attempted {
				if err := executeImageBillingStep(context.Background(), ledger, imageBillingIdentity(), util.StringMap(row["billing_reservation"])); err != nil {
					t.Fatal(err)
				}
				row["billing_reserve_attempts"] = 1
				// The remote reservation succeeded but its ACK was not saved.
				// Durable unsubmitted evidence still permits original-key replay.
			}
			if err := store.SaveJSONDocument(imageBillingDocument, map[string]any{"version": 1, "records": []map[string]any{row}}); err != nil {
				t.Fatal(err)
			}
			var generations atomic.Int32
			handler := func(context.Context, Identity, map[string]any) (map[string]any, error) {
				generations.Add(1)
				return nil, nil
			}
			restored := newImageTaskService(store, handler, nil, nil, nil, nil)
			defer restored.Close()
			restored.SetExternalBilling(ledger)
			got := imageBillingRecord(restored, "unsubmitted-account")
			net, calls := ledger.snapshot()
			wantCalls := 0
			if attempted {
				wantCalls = 3 // Initial reserve, same-key ACK replay, full refund.
			}
			if got["billing_state"] != "settled" || util.ToInt(got["billing_consumed_amount"], -1) != 0 ||
				generations.Load() != 0 || calls != wantCalls || net != "0.00000000" {
				t.Fatalf("unsubmitted zero recovery blocked: calls=%d generations=%d row=%#v", calls, generations.Load(), got)
			}
		})
	}
	for _, next := range []int{0, 1} {
		for _, noEvidence := range []bool{false, true} {
			t.Run(fmt.Sprintf("saved_zero_plan_next_%d_no_evidence_%v", next, noEvidence), func(t *testing.T) {
				svc, store, ledger := imageBillingAccountSavedPlan(t, "0", next, false, true)
				if noEvidence {
					svc.mu.Lock()
					delete(svc.tasks[taskKey(ownerID(imageBillingIdentity()), "saved-account-plan")], "billing_evidence")
					err := svc.saveLocked()
					svc.mu.Unlock()
					if err != nil {
						t.Fatal(err)
					}
				}
				svc.Close()
				var generations atomic.Int32
				handler := func(context.Context, Identity, map[string]any) (map[string]any, error) {
					generations.Add(1)
					return nil, nil
				}
				restored := newImageTaskService(store, handler, nil, nil, nil, nil)
				defer restored.Close()
				restored.SetExternalBilling(ledger)
				got := imageBillingRecord(restored, "saved-account-plan")
				net, calls := ledger.snapshot()
				if got["billing_state"] != "settled" || generations.Load() != 0 || calls != 2 ||
					net != "0.00000000" || util.ToInt(got["billing_consumed_amount"], -1) != 0 {
					t.Fatalf("legal zero plan requires no submitted account: calls=%d row=%#v", calls, got)
				}
			})
		}
	}
}

func TestImageBillingAccountFixedPriceExemptAndSettledLegacyNotRebilled(t *testing.T) {
	t.Run("fixed_saved_plan", func(t *testing.T) {
		svc, store, ledger := imageBillingAccountSavedPlan(t, "0", 0, true, false)
		svc.Close()
		restored := newImageTaskService(store, nil, nil, nil, nil, nil)
		defer restored.Close()
		restored.SetExternalBilling(ledger)
		row := imageBillingRecord(restored, "saved-account-plan")
		net, calls := ledger.snapshot()
		if row["billing_state"] != "settled" || calls != 2 || net != "0.21900000" {
			t.Fatalf("fixed-price saved plan was made account-dependent: calls=%d row=%#v", calls, row)
		}
	})
	t.Run("fixed_new_task", func(t *testing.T) {
		ledger := &imageBillingDecimalLedger{}
		handler := func(context.Context, Identity, map[string]any) (map[string]any, error) {
			evidence := imageBillingAccountEvidence("0")
			evidence["model"] = util.ImageModelGPT
			return imageBillingResult([]map[string]any{evidence}), nil
		}
		svc := newImageTaskService(newImageBillingMemoryStore(), handler, nil, nil, nil, nil)
		defer svc.Close()
		svc.SetExternalBilling(ledger)
		if err := imageBillingSubmit(svc, "fixed-no-account", util.ImageModelGPT); err != nil {
			t.Fatal(err)
		}
		row := waitImageBilling(t, svc, "fixed-no-account", func(row map[string]any) bool { return row["billing_state"] == "settled" })
		net, calls := ledger.snapshot()
		if calls != 2 || util.ToInt(row["billing_consumed_amount"], 0) <= 0 {
			t.Fatalf("fixed price lost its existing settlement: calls=%d row=%#v", calls, row)
		}
		imageBillingAssertExactDecimal(t, row["billing_expected_balance"], net)
	})
	t.Run("already_settled_required_credit", func(t *testing.T) {
		svc, store, ledger := imageBillingAccountSavedPlan(t, "0.1", 2, false, false)
		svc.mu.Lock()
		row := svc.tasks[taskKey(ownerID(imageBillingIdentity()), "saved-account-plan")]
		row["billing_state"] = "settled"
		row["billing_consumed_amount"] = 84
		err := svc.saveLocked()
		svc.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		before, _ := json.Marshal(imageBillingRecord(svc, "saved-account-plan"))
		netBefore, callsBefore := ledger.snapshot()
		svc.Close()
		restored := newImageTaskService(store, nil, nil, nil, nil, nil)
		defer restored.Close()
		restored.SetExternalBilling(ledger)
		restored.settleTaskBilling(taskKey(ownerID(imageBillingIdentity()), "saved-account-plan"))
		after := imageBillingRecord(restored, "saved-account-plan")
		netAfter, callsAfter := ledger.snapshot()
		if after["billing_state"] != "settled" || util.ToInt(after["billing_consumed_amount"], -1) != 84 ||
			callsAfter != callsBefore || netAfter != netBefore {
			t.Fatalf("old settled bill was re-opened: before=%s after=%#v", before, after)
		}
	})
}
