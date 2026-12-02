package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"chatgpt2api/internal/util"
)

func imageBillingTestEvidence(id string, credits any) map[string]any {
	return map[string]any{
		"upstream_task_id": id, "account_id": "actual-upstream-account",
		"binding_owner_id": "credential-owner", "model": util.ImageModelGPTOfficial,
		"credits_cost": credits, "amount_unit": imageTaskAmountUnitAPIMartCost,
		"conversion_rule": "credits_cost/10", "cost_status": "confirmed", "submission_status": "submitted",
	}
}

type imageBillingMemoryStore struct {
	mu       sync.Mutex
	docs     map[string]any
	loadFail string
	failSave func(string, any) bool
}

func newImageBillingMemoryStore() *imageBillingMemoryStore {
	return &imageBillingMemoryStore{docs: map[string]any{}}
}

func (s *imageBillingMemoryStore) LoadJSONDocument(name string) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loadFail == name {
		return nil, errors.New("private upstream diagnostic must not escape")
	}
	return cloneImageBillingValue(s.docs[name]), nil
}

func (s *imageBillingMemoryStore) SaveJSONDocument(name string, value any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failSave != nil && s.failSave(name, value) {
		return errors.New("forced persistence failure")
	}
	s.docs[name] = cloneImageBillingValue(value)
	return nil
}

func (s *imageBillingMemoryStore) DeleteJSONDocument(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.docs, name)
	return nil
}

type imageBillingLedger struct {
	mu          sync.Mutex
	operations  map[string]string
	reserved    map[string]bool
	committed   map[string]bool
	calls       []string
	net         float64
	timeoutOnce string
	before      func(string) error
}

func newImageBillingLedger() *imageBillingLedger {
	return &imageBillingLedger{
		operations: map[string]string{}, reserved: map[string]bool{}, committed: map[string]bool{},
	}
}

func (b *imageBillingLedger) apply(ctx context.Context, action string, task map[string]any, amount float64, ref BillingReference) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	b.calls = append(b.calls, action+":"+ref.ChargeKey)
	if b.before != nil {
		if err := b.before(action); err != nil {
			return err
		}
	}
	if amount <= 0 {
		return errors.New("zero bridge calls are forbidden")
	}
	key := action + ":" + ref.ChargeKey
	fingerprint, _ := json.Marshal(map[string]any{
		"amount": amount, "model": ref.Model, "unit": ref.AmountUnit,
		"task_id": ref.TaskID, "refund_for": ref.RefundForKey, "task": task,
	})
	if previous, exists := b.operations[key]; exists {
		if previous != string(fingerprint) {
			return errors.New("immutable operation fingerprint changed")
		}
		return nil
	}
	balance := amount
	if ref.AmountUnit == imageTaskAmountUnitAPIMartCost {
		balance *= 7 * 1.2
	}
	switch action {
	case "reserve":
		b.net += balance
		b.reserved[ref.ChargeKey] = true
	case "refund":
		if b.committed[ref.RefundForKey] || !b.reserved[ref.RefundForKey] {
			return errors.New("refund after commit or before reserve")
		}
		b.net -= balance
	case "commit":
		if !b.reserved[ref.ChargeKey] {
			return errors.New("commit before reserve")
		}
		b.committed[ref.ChargeKey] = true
	}
	b.operations[key] = string(fingerprint)
	if b.timeoutOnce == action {
		b.timeoutOnce = ""
		return errors.New("HTTP timeout with secret raw response and prompt")
	}
	return nil
}

func (b *imageBillingLedger) ReserveTask(ctx context.Context, _ Identity, task map[string]any, amount float64, ref BillingReference) error {
	return b.apply(ctx, "reserve", task, amount, ref)
}

func (b *imageBillingLedger) CommitTask(ctx context.Context, _ Identity, task map[string]any, amount float64, ref BillingReference) error {
	return b.apply(ctx, "commit", task, amount, ref)
}

func (b *imageBillingLedger) RefundTask(ctx context.Context, _ Identity, task map[string]any, amount float64, ref BillingReference) error {
	return b.apply(ctx, "refund", task, amount, ref)
}

func (b *imageBillingLedger) snapshot() (float64, []string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.net, append([]string(nil), b.calls...)
}

func imageBillingIdentity() Identity {
	return Identity{Role: AuthRoleUser, Provider: AuthProviderSub2API, OwnerID: "sub2api:test"}
}

func imageBillingSubmit(s *ImageTaskService, id, model string) error {
	_, err := s.SubmitGeneration(context.Background(), imageBillingIdentity(), id, "private prompt", model, "1024x1024", "medium", "", 1, nil)
	return err
}

func imageBillingRecord(s *ImageTaskService, id string) map[string]any {
	s.mu.RLock()
	defer s.mu.RUnlock()
	task := s.billingTaskLocked(taskKey(ownerID(imageBillingIdentity()), id))
	return util.StringMap(cloneImageBillingValue(task))
}

func waitImageBilling(t *testing.T, s *ImageTaskService, id string, predicate func(map[string]any) bool) map[string]any {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		record := imageBillingRecord(s, id)
		if predicate(record) {
			return record
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("billing condition timed out: %#v", imageBillingRecord(s, id))
	return nil
}

func imageBillingFinished(row map[string]any) bool {
	return !isActiveTaskStatus(util.Clean(row["status"])) && util.ToBool(row["billing_execution_finished"])
}

func imageBillingResult(evidence []map[string]any) map[string]any {
	return map[string]any{"billing_evidence": evidence, "data": []map[string]any{{"url": "https://fixture.test/image"}}}
}

func TestImageBillingRawCreditPrecisionAndZero(t *testing.T) {
	for _, test := range []struct {
		name    string
		credits any
		balance float64
		display int
	}{
		{"normal", "1.1055", 0.92862, 929},
		{"fractional_exact", "0.3", 0.252, 252},
		{"zero", 0, 0, 0},
		{"zero_string", "0", 0, 0},
		{"tiny", "0.0001", 0.000084, 1},
		{"exponent", "1e-3", 0.00084, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			store, ledger := newImageBillingMemoryStore(), newImageBillingLedger()
			handler := func(context.Context, Identity, map[string]any) (map[string]any, error) {
				result := imageBillingResult([]map[string]any{imageBillingTestEvidence("upstream", test.credits)})
				// Neither a generic cost nor the old aggregate overrides raw credits.
				result["cost"] = 999
				result[imageTaskExternalConsumedAmountKey] = 999
				result[imageTaskExternalAmountUnitKey] = imageTaskAmountUnitAPIMartCost
				return result, nil
			}
			svc := newImageTaskService(store, handler, nil, nil, nil, nil)
			defer svc.Close()
			svc.SetExternalBilling(ledger)
			if err := imageBillingSubmit(svc, "precision", util.ImageModelGPTOfficial); err != nil {
				t.Fatal(err)
			}
			row := waitImageBilling(t, svc, "precision", func(row map[string]any) bool { return row["billing_state"] == "settled" })
			net, calls := ledger.snapshot()
			if math.Abs(net-test.balance) > 1e-12 ||
				imageTaskFloat(row["billing_expected_balance"]) != test.balance ||
				imageTaskFloat(row["billing_net_balance"]) != test.balance ||
				util.ToInt(row["billing_consumed_amount"], -1) != test.display {
				t.Fatalf("precise ledger net=%0.15f row=%#v", net, row)
			}
			if test.balance == 0 && (len(calls) != 2 || !strings.HasPrefix(calls[1], "refund:")) {
				t.Fatalf("zero must fully refund without commit: %v", calls)
			}
			svc.mu.Lock()
			svc.tasks[taskKey(ownerID(imageBillingIdentity()), "precision")]["updated_at"] = "2000-01-01 00:00:00"
			svc.cleanupLocked()
			if err := svc.saveLocked(); err != nil {
				t.Fatal(err)
			}
			svc.mu.Unlock()
			restored := newImageTaskService(store, nil, nil, nil, nil, nil)
			defer restored.Close()
			restored.SetExternalBilling(ledger)
			retained := imageBillingRecord(restored, "precision")
			if retained["billing_state"] != "settled" || imageTaskFloat(retained["billing_expected_balance"]) != test.balance {
				t.Fatalf("retention/restart lost exact or zero amount: %#v", retained)
			}
			if err := imageBillingSubmit(restored, "precision", util.ImageModelGPTOfficial); err != nil {
				t.Fatal(err)
			}
			_, after := ledger.snapshot()
			if !reflect.DeepEqual(calls, after) {
				t.Fatalf("expired task ID was rebilled: %v -> %v", calls, after)
			}
		})
	}
}

func TestImageBillingMissingInvalidAndGenericStayReserved(t *testing.T) {
	tests := map[string]any{
		"missing": nil, "negative": -1, "nan": math.NaN(), "infinity": math.Inf(1),
		"invalid_string": "oops", "fraction": "1/2", "bool": true, "overflow": "1e9999",
	}
	for name, credits := range tests {
		t.Run(name, func(t *testing.T) {
			handler := func(context.Context, Identity, map[string]any) (map[string]any, error) {
				row := imageBillingTestEvidence("upstream", credits)
				if name == "missing" {
					delete(row, "credits_cost")
				}
				result := imageBillingResult([]map[string]any{row})
				result[imageTaskExternalConsumedAmountKey] = 1
				result[imageTaskExternalAmountUnitKey] = imageTaskAmountUnitAPIMartCost
				return result, nil
			}
			ledger := newImageBillingLedger()
			svc := newImageTaskService(newImageBillingMemoryStore(), handler, nil, nil, nil, nil)
			defer svc.Close()
			svc.SetExternalBilling(ledger)
			if err := imageBillingSubmit(svc, name, util.ImageModelGPTOfficial); err != nil {
				t.Fatal(err)
			}
			row := waitImageBilling(t, svc, name, func(row map[string]any) bool { return row["billing_state"] == "cost_pending" })
			net, calls := ledger.snapshot()
			if net <= 0 || len(calls) != 1 || row["billing_expected_balance"] != nil || row["billing_consumed_amount"] != nil {
				t.Fatalf("unproven amount was settled: calls=%v row=%#v", calls, row)
			}
		})
	}
	t.Run("aggregate_without_raw_is_not_proof", func(t *testing.T) {
		handler := func(context.Context, Identity, map[string]any) (map[string]any, error) {
			return map[string]any{"data": []map[string]any{{"url": "fixture"}},
				imageTaskExternalConsumedAmountKey: 0.11055, imageTaskExternalAmountUnitKey: imageTaskAmountUnitAPIMartCost}, nil
		}
		svc := newImageTaskService(newImageBillingMemoryStore(), handler, nil, nil, nil, nil)
		defer svc.Close()
		ledger := newImageBillingLedger()
		svc.SetExternalBilling(ledger)
		if err := imageBillingSubmit(svc, "generic", util.ImageModelGPTOfficial); err != nil {
			t.Fatal(err)
		}
		row := waitImageBilling(t, svc, "generic", func(row map[string]any) bool { return row["billing_state"] == "manual_review" })
		_, calls := ledger.snapshot()
		if len(calls) != 1 || row["billing_expected_balance"] != nil {
			t.Fatalf("aggregate amount was treated as raw proof: %v %#v", calls, row)
		}
	})
}

func TestImageBillingTimeoutReplayRestartAndConcurrentDuplicates(t *testing.T) {
	store, ledger := newImageBillingMemoryStore(), newImageBillingLedger()
	ledger.timeoutOnce = "commit"
	handler := func(context.Context, Identity, map[string]any) (map[string]any, error) {
		return imageBillingResult([]map[string]any{imageBillingTestEvidence("upstream", "1.1055")}), nil
	}
	svc := newImageTaskService(store, handler, nil, nil, nil, nil)
	svc.SetExternalBilling(ledger)
	if err := imageBillingSubmit(svc, "replay", util.ImageModelGPTOfficial); err != nil {
		t.Fatal(err)
	}
	first := waitImageBilling(t, svc, "replay", func(row map[string]any) bool {
		return row["billing_failure_code"] == "bridge_ack_unconfirmed"
	})
	planBefore, _ := json.Marshal(first["billing_plan"])
	// A late conflicting callback must not recalculate the frozen bill.
	if err := svc.recordBillingEvidence(taskKey(ownerID(imageBillingIdentity()), "replay"), []map[string]any{imageBillingTestEvidence("upstream", "99")}, false); err != nil {
		t.Fatal(err)
	}
	svc.Close()
	restored := newImageTaskService(store, nil, nil, nil, nil, nil)
	defer restored.Close()
	restored.SetExternalBilling(ledger)
	row := waitImageBilling(t, restored, "replay", func(row map[string]any) bool { return row["billing_state"] == "settled" })
	planAfter, _ := json.Marshal(row["billing_plan"])
	if string(planBefore) != string(planAfter) {
		t.Fatalf("plan changed across retry/restart: %s -> %s", planBefore, planAfter)
	}
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			restored.settleTaskBilling(taskKey(ownerID(imageBillingIdentity()), "replay"))
			_ = restored.recordBillingEvidence(taskKey(ownerID(imageBillingIdentity()), "replay"), []map[string]any{imageBillingTestEvidence("upstream", "1.1055")}, false)
		})
	}
	wg.Wait()
	net, calls := ledger.snapshot()
	if math.Abs(net-0.92862) > 1e-12 || len(calls) != 5 || row["billing_failure_code"] != nil {
		t.Fatalf("replay changed exact bill or duplicated debit: net=%.15f calls=%v row=%#v", net, calls, row)
	}
	audit, _ := store.LoadJSONDocument(imageBillingDocument)
	encoded, _ := json.Marshal(audit)
	for _, secret := range []string{"private prompt", "raw response", "HTTP timeout", "https://fixture.test/image"} {
		if strings.Contains(string(encoded), secret) {
			t.Fatalf("audit retained forbidden material %q", secret)
		}
	}
}

func TestImageBillingRefundAckPrecedesCommit(t *testing.T) {
	store, ledger := newImageBillingMemoryStore(), newImageBillingLedger()
	ledger.timeoutOnce = "refund"
	handler := func(context.Context, Identity, map[string]any) (map[string]any, error) {
		return imageBillingResult([]map[string]any{imageBillingTestEvidence("upstream", "0.1")}), nil
	}
	svc := newImageTaskService(store, handler, nil, nil, nil, nil)
	defer svc.Close()
	svc.SetExternalBilling(ledger)
	if err := imageBillingSubmit(svc, "refund", util.ImageModelGPTOfficial); err != nil {
		t.Fatal(err)
	}
	waitImageBilling(t, svc, "refund", func(row map[string]any) bool { return row["billing_failure_code"] == "bridge_ack_unconfirmed" })
	_, before := ledger.snapshot()
	if len(before) != 2 || !strings.HasPrefix(before[1], "refund:") {
		t.Fatalf("commit occurred without refund ACK: %v", before)
	}
	if !svc.settleTaskBilling(taskKey(ownerID(imageBillingIdentity()), "refund")) {
		t.Fatal("stable refund replay did not settle")
	}
	net, after := ledger.snapshot()
	if math.Abs(net-0.084) > 1e-12 || len(after) != 4 || !strings.HasPrefix(after[2], "refund:") || !strings.HasPrefix(after[3], "commit:") {
		t.Fatalf("refund was duplicated or out of order: net=%.15f %v", net, after)
	}
}

func TestImageBillingInitialReserveWALAndAmbiguousRestart(t *testing.T) {
	store, ledger := newImageBillingMemoryStore(), newImageBillingLedger()
	ledger.timeoutOnce = "reserve"
	var generated atomic.Int32
	handler := func(context.Context, Identity, map[string]any) (map[string]any, error) {
		generated.Add(1)
		return nil, errors.New("must not generate")
	}
	ledger.before = func(action string) error {
		if action == "reserve" {
			raw, _ := store.LoadJSONDocument(imageBillingDocument)
			rows := util.AsMapSlice(util.StringMap(raw)["records"])
			if len(rows) != 1 || rows[0]["billing_reservation"] == nil || util.ToInt(rows[0]["billing_reserve_attempts"], 0) < 1 {
				return errors.New("reservation did not have durable WAL")
			}
		}
		return nil
	}
	svc := newImageTaskService(store, handler, nil, nil, nil, nil)
	svc.SetExternalBilling(ledger)
	if err := imageBillingSubmit(svc, "reserve-timeout", util.ImageModelGPTOfficial); err == nil {
		t.Fatal("ambiguous reserve was reported successful")
	}
	net, calls := ledger.snapshot()
	if generated.Load() != 0 || len(calls) != 1 || net <= 0 {
		t.Fatalf("ambiguous reserve triggered generation/refund: net=%v calls=%v", net, calls)
	}
	svc.Close()
	restored := newImageTaskService(store, handler, nil, nil, nil, nil)
	defer restored.Close()
	restored.SetExternalBilling(ledger)
	row := imageBillingRecord(restored, "reserve-timeout")
	net, calls = ledger.snapshot()
	if generated.Load() != 0 || row["billing_state"] != "settled" || len(calls) != 3 ||
		!strings.HasPrefix(calls[1], "reserve:") || !strings.HasPrefix(calls[2], "refund:") || math.Abs(net) > 1e-12 {
		t.Fatalf("restart must ACK original reserve before refund, never generate: net=%v calls=%v %#v", net, calls, row)
	}
}

func TestImageBillingPartialBatchEvidenceAndCancellation(t *testing.T) {
	for _, uncertain := range []bool{false, true} {
		t.Run(fmt.Sprintf("uncertain_%v", uncertain), func(t *testing.T) {
			handler := func(_ context.Context, _ Identity, payload map[string]any) (map[string]any, error) {
				callback := payload["billing_evidence_callback"].(func([]map[string]any) error)
				planned := map[string]any{"model": util.ImageModelGPTOfficial, "binding_owner_id": "credential-owner", "submission_status": "unsubmitted"}
				if err := callback([]map[string]any{planned, planned}); err != nil {
					return nil, err
				}
				first := imageBillingTestEvidence("submitted", "0.3")
				if uncertain {
					planned = map[string]any{"model": util.ImageModelGPTOfficial, "binding_owner_id": "credential-owner", "submission_status": "unknown"}
				}
				evidence := []map[string]any{first, planned}
				if err := callback(evidence); err != nil {
					return nil, err
				}
				return imageBillingResult(evidence), errors.New("private raw partial failure")
			}
			svc := newImageTaskService(newImageBillingMemoryStore(), handler, nil, nil, nil, nil)
			defer svc.Close()
			ledger := newImageBillingLedger()
			svc.SetExternalBilling(ledger)
			if err := imageBillingSubmit(svc, "partial", util.ImageModelGPTOfficial); err != nil {
				t.Fatal(err)
			}
			want := "settled"
			if uncertain {
				want = "manual_review"
			}
			row := waitImageBilling(t, svc, "partial", func(row map[string]any) bool { return row["billing_state"] == want })
			net, calls := ledger.snapshot()
			if len(util.AsMapSlice(row["billing_evidence"])) != 2 {
				t.Fatalf("planned batch slot was dropped: %#v", row)
			}
			if uncertain && (len(calls) != 1 || row["billing_expected_balance"] != nil) {
				t.Fatalf("unknown partial batch was presumed free: %v %#v", calls, row)
			}
			if !uncertain && math.Abs(net-0.252) > 1e-12 {
				t.Fatalf("submitted partial task was fully refunded: %.15f %#v", net, row)
			}
		})
	}
	t.Run("cancel_waits_for_last_receipt", func(t *testing.T) {
		started, release := make(chan struct{}), make(chan struct{})
		handler := func(_ context.Context, _ Identity, payload map[string]any) (map[string]any, error) {
			callback := payload["billing_evidence_callback"].(func([]map[string]any) error)
			evidence := []map[string]any{imageBillingTestEvidence("submitted", "0.3")}
			if err := callback(evidence); err != nil {
				return nil, err
			}
			close(started)
			<-release
			return imageBillingResult(evidence), context.Canceled
		}
		svc := newImageTaskService(newImageBillingMemoryStore(), handler, nil, nil, nil, nil)
		defer svc.Close()
		ledger := newImageBillingLedger()
		svc.SetExternalBilling(ledger)
		if err := imageBillingSubmit(svc, "cancel", util.ImageModelGPTOfficial); err != nil {
			t.Fatal(err)
		}
		<-started
		if _, err := svc.CancelTask(imageBillingIdentity(), "cancel"); err != nil {
			t.Fatal(err)
		}
		_, calls := ledger.snapshot()
		close(release)
		if len(calls) != 1 {
			t.Fatalf("cancellation refunded before last receipt: %v", calls)
		}
		waitImageBilling(t, svc, "cancel", func(row map[string]any) bool { return row["billing_state"] == "settled" })
		net, _ := ledger.snapshot()
		if math.Abs(net-0.252) > 1e-12 {
			t.Fatalf("canceled submitted task bill = %.15f", net)
		}
	})
}

func TestImageBillingPersistenceFailureGates(t *testing.T) {
	for _, phase := range []string{"initial_wal", "reserve_attempt", "reserve_ack", "evidence", "plan", "refund_ack", "completed"} {
		t.Run(phase, func(t *testing.T) {
			store, ledger := newImageBillingMemoryStore(), newImageBillingLedger()
			store.failSave = func(name string, value any) bool {
				if name != imageBillingDocument {
					return false
				}
				rows := util.AsMapSlice(util.StringMap(value)["records"])
				if len(rows) == 0 {
					return false
				}
				row := rows[0]
				switch phase {
				case "initial_wal":
					return row["billing_reservation"] != nil
				case "reserve_attempt":
					return util.ToInt(row["billing_reserve_attempts"], 0) == 1
				case "reserve_ack":
					return util.ToBool(row["billing_reserve_ack"])
				case "evidence":
					return len(util.AsMapSlice(row["billing_evidence"])) > 0
				case "plan":
					return row["billing_plan"] != nil
				case "refund_ack":
					return util.ToInt(row["billing_plan_next"], 0) == 1
				case "completed":
					return row["billing_state"] == "settled"
				}
				return false
			}
			var generated atomic.Int32
			handler := func(_ context.Context, _ Identity, payload map[string]any) (map[string]any, error) {
				generated.Add(1)
				evidence := []map[string]any{imageBillingTestEvidence("upstream", "0.1")}
				if err := payload["billing_evidence_callback"].(func([]map[string]any) error)(evidence); err != nil {
					return nil, err
				}
				return imageBillingResult(evidence), nil
			}
			svc := newImageTaskService(store, handler, nil, nil, nil, nil)
			defer svc.Close()
			svc.SetExternalBilling(ledger)
			err := imageBillingSubmit(svc, phase, util.ImageModelGPTOfficial)
			if phase == "initial_wal" || phase == "reserve_attempt" || phase == "reserve_ack" {
				if err == nil || generated.Load() != 0 {
					t.Fatalf("generation started after reserve persistence error: err=%v generated=%d", err, generated.Load())
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				waitImageBilling(t, svc, phase, func(map[string]any) bool {
					svc.mu.RLock()
					defer svc.mu.RUnlock()
					return svc.persistenceErr != nil
				})
			}
			row := imageBillingRecord(svc, phase)
			if row["billing_state"] == "settled" || row["billing_consumed_amount"] != nil ||
				svc.settleTaskBilling(taskKey(ownerID(imageBillingIdentity()), phase)) {
				t.Fatalf("failed persistence reported settled: %#v", row)
			}
			_, calls := ledger.snapshot()
			switch phase {
			case "initial_wal", "reserve_attempt":
				if len(calls) != 0 {
					t.Fatalf("reserve preceded WAL: %v", calls)
				}
			case "reserve_ack", "evidence", "plan":
				if len(calls) != 1 {
					t.Fatalf("mutation continued after required save failed: %v", calls)
				}
			case "refund_ack":
				if len(calls) != 2 {
					t.Fatalf("commit preceded refund ACK persistence: %v", calls)
				}
			}
			if err := imageBillingSubmit(svc, phase+"-next", util.ImageModelGPTOfficial); err == nil {
				t.Fatal("fail-closed service accepted another request")
			}
		})
	}
	for _, name := range []string{imageBillingDocument, "image_tasks.json"} {
		t.Run("load_"+name, func(t *testing.T) {
			store := newImageBillingMemoryStore()
			store.loadFail = name
			svc := newImageTaskService(store, nil, nil, nil, nil, nil)
			defer svc.Close()
			ledger := newImageBillingLedger()
			svc.SetExternalBilling(ledger)
			if err := imageBillingSubmit(svc, "load-failed", util.ImageModelGPTOfficial); err == nil {
				t.Fatal("failed document load accepted submission")
			}
			_, calls := ledger.snapshot()
			if len(calls) != 0 {
				t.Fatalf("failed load caused balance mutation: %v", calls)
			}
		})
	}
}

func TestImageBillingResolverDelayedZeroExhaustionAndClose(t *testing.T) {
	newPending := func(t *testing.T) (*ImageTaskService, *imageBillingLedger) {
		t.Helper()
		handler := func(context.Context, Identity, map[string]any) (map[string]any, error) {
			row := imageBillingTestEvidence("pending-upstream", nil)
			row["cost_status"] = "pending"
			return imageBillingResult([]map[string]any{row}), nil
		}
		svc := newImageTaskService(newImageBillingMemoryStore(), handler, nil, nil, nil, nil)
		ledger := newImageBillingLedger()
		svc.SetExternalBilling(ledger)
		if err := imageBillingSubmit(svc, "pending", util.ImageModelGPTOfficial); err != nil {
			t.Fatal(err)
		}
		waitImageBilling(t, svc, "pending", func(row map[string]any) bool { return row["billing_state"] == "cost_pending" })
		return svc, ledger
	}
	t.Run("delayed_zero", func(t *testing.T) {
		svc, ledger := newPending(t)
		defer svc.Close()
		queries := 0
		svc.SetBillingCostResolver(func(ctx context.Context, row map[string]any) (map[string]any, error) {
			if _, ok := ctx.Deadline(); !ok {
				t.Fatal("resolver deadline missing")
			}
			queries++
			if row["upstream_task_id"] != "pending-upstream" || row["account_id"] != "actual-upstream-account" {
				t.Fatalf("lost upstream provenance: %#v", row)
			}
			if queries == 2 {
				row["credits_cost"], row["cost_status"] = 0, "confirmed"
			}
			return row, nil
		})
		svc.reconcileImageBilling(context.Background())
		if imageBillingRecord(svc, "pending")["billing_state"] == "settled" {
			t.Fatal("pending query result was settled")
		}
		svc.reconcileImageBilling(context.Background())
		row := imageBillingRecord(svc, "pending")
		net, calls := ledger.snapshot()
		if queries != 2 || row["billing_state"] != "settled" || math.Abs(net) > 1e-12 || len(calls) != 2 {
			t.Fatalf("delayed zero failed: queries=%d net=%v calls=%v %#v", queries, net, calls, row)
		}
	})
	t.Run("bounded_attempts", func(t *testing.T) {
		svc, ledger := newPending(t)
		defer svc.Close()
		queries := 0
		svc.SetBillingCostResolver(func(context.Context, map[string]any) (map[string]any, error) {
			queries++
			return nil, errors.New("private HTTP detail and token")
		})
		for range imageBillingAttempts + 3 {
			svc.reconcileImageBilling(context.Background())
		}
		row := imageBillingRecord(svc, "pending")
		_, calls := ledger.snapshot()
		if queries != imageBillingAttempts || row["billing_state"] != "manual_review" ||
			row["billing_consumed_amount"] != nil || len(calls) != 1 {
			t.Fatalf("resolver exhaustion did not stay unresolved: queries=%d calls=%v %#v", queries, calls, row)
		}
		encoded, _ := json.Marshal(row)
		if strings.Contains(string(encoded), "private HTTP") || strings.Contains(string(encoded), "token") {
			t.Fatal("raw resolver failure leaked into audit")
		}
	})
	t.Run("close_cancels_and_joins", func(t *testing.T) {
		svc, _ := newPending(t)
		started := make(chan struct{})
		var calls atomic.Int32
		svc.SetBillingCostResolver(func(ctx context.Context, _ map[string]any) (map[string]any, error) {
			if calls.Add(1) == 1 {
				close(started)
			}
			<-ctx.Done()
			return nil, ctx.Err()
		})
		svc.StartBillingReconciler(context.Background())
		svc.StartBillingReconciler(context.Background())
		select {
		case <-started:
		case <-time.After(time.Second):
			t.Fatal("reconciler did not start")
		}
		closed := make(chan struct{})
		go func() { svc.Close(); close(closed) }()
		select {
		case <-closed:
		case <-time.After(time.Second):
			t.Fatal("Close did not cancel/join the reconciler")
		}
		if calls.Load() != 1 || imageBillingSubmit(svc, "after-close", util.ImageModelGPTOfficial) == nil {
			t.Fatal("closed reconciler or service accepted more work")
		}
	})
}

func TestImageBillingSurchargeTimeoutReplay(t *testing.T) {
	for _, phase := range []string{"reserve", "commit"} {
		t.Run(phase, func(t *testing.T) {
			store, ledger := newImageBillingMemoryStore(), newImageBillingLedger()
			armed := false
			ledger.before = func(action string) error {
				// Initial reserve and commit finish first. The surcharge
				// reserve/commit then apply before their ACK is lost.
				if !armed && action == phase && len(ledger.calls) >= 3 {
					ledger.timeoutOnce = phase
					armed = true
				}
				return nil
			}
			handler := func(context.Context, Identity, map[string]any) (map[string]any, error) {
				return imageBillingResult([]map[string]any{imageBillingTestEvidence("surcharge", "1.1055")}), nil
			}
			svc := newImageTaskService(store, handler, nil, nil, nil, nil)
			svc.SetExternalBilling(ledger)
			if err := imageBillingSubmit(svc, "surcharge", util.ImageModelGPTOfficial); err != nil {
				t.Fatal(err)
			}
			waitImageBilling(t, svc, "surcharge", func(row map[string]any) bool { return row["billing_failure_code"] == "bridge_ack_unconfirmed" })
			svc.Close()
			restored := newImageTaskService(store, nil, nil, nil, nil, nil)
			defer restored.Close()
			restored.SetExternalBilling(ledger)
			row := imageBillingRecord(restored, "surcharge")
			net, calls := ledger.snapshot()
			if row["billing_state"] != "settled" || math.Abs(net-0.92862) > 1e-12 || len(calls) != 5 {
				t.Fatalf("surcharge replay duplicated or lost money: %.15f %v %#v", net, calls, row)
			}
		})
	}
}

func TestImageBillingLegacyRetentionAndUnattemptedWAL(t *testing.T) {
	t.Run("completed_legacy_archive_before_cleanup", func(t *testing.T) {
		store, ledger := newImageBillingMemoryStore(), newImageBillingLedger()
		old := map[string]any{
			"id": "old-settled", "owner_id": ownerID(imageBillingIdentity()), "mode": "generate",
			"model": util.ImageModelGPTOfficial, "status": TaskStatusSuccess, "billing_consumed_amount": 0,
			imageTaskBillingProviderKey: AuthProviderSub2API,
			"created_at":                "2000-01-01 00:00:00", "updated_at": "2000-01-01 00:00:00",
		}
		if err := store.SaveJSONDocument("image_tasks.json", map[string]any{"tasks": []map[string]any{old}}); err != nil {
			t.Fatal(err)
		}
		svc := newImageTaskService(store, nil, nil, nil, nil, nil)
		defer svc.Close()
		svc.SetExternalBilling(ledger)
		if err := imageBillingSubmit(svc, "old-settled", util.ImageModelGPTOfficial); err != nil {
			t.Fatal(err)
		}
		_, calls := ledger.snapshot()
		row := imageBillingRecord(svc, "old-settled")
		if len(calls) != 0 || util.ToInt(row["billing_consumed_amount"], -1) != 0 {
			t.Fatalf("completed zero legacy row was rebilled/lost: %v %#v", calls, row)
		}
	})
	t.Run("unattempted_wal_never_mutates_money", func(t *testing.T) {
		store, ledger := newImageBillingMemoryStore(), newImageBillingLedger()
		row := map[string]any{
			"id": "unattempted", "owner_id": ownerID(imageBillingIdentity()), "mode": "generate",
			"model": util.ImageModelGPTOfficial, "status": TaskStatusQueued,
			imageTaskBillingProviderKey: AuthProviderSub2API, imageTaskBillingChargeKey: "saved-key",
			imageTaskExternalChargedAmountKey: 0.219, imageTaskExternalModelKey: util.ImageModelGPTOfficial,
		}
		initializeImageBillingReservation(row)
		if err := store.SaveJSONDocument(imageBillingDocument, map[string]any{"records": []map[string]any{row}}); err != nil {
			t.Fatal(err)
		}
		svc := newImageTaskService(store, nil, nil, nil, nil, nil)
		defer svc.Close()
		svc.SetExternalBilling(ledger)
		row = imageBillingRecord(svc, "unattempted")
		_, calls := ledger.snapshot()
		if len(calls) != 0 || row["billing_state"] != "settled" || imageTaskFloat(row["billing_net_balance"]) != 0 {
			t.Fatalf("intent without an attempted debit must not manufacture money operations: %v %#v", calls, row)
		}
	})
	t.Run("malformed_or_duplicate_documents_fail_closed", func(t *testing.T) {
		for _, raw := range []any{
			map[string]any{"wrong": []any{}},
			map[string]any{"records": []any{map[string]any{"id": "missing-owner"}}},
			map[string]any{"records": []map[string]any{{"id": "duplicate", "owner_id": "owner"}, {"id": "duplicate", "owner_id": "owner"}}},
		} {
			store := newImageBillingMemoryStore()
			if err := store.SaveJSONDocument(imageBillingDocument, raw); err != nil {
				t.Fatal(err)
			}
			svc := newImageTaskService(store, nil, nil, nil, nil, nil)
			ledger := newImageBillingLedger()
			svc.SetExternalBilling(ledger)
			err := imageBillingSubmit(svc, "blocked", util.ImageModelGPTOfficial)
			svc.Close()
			_, calls := ledger.snapshot()
			if err == nil || len(calls) > 0 {
				t.Fatalf("invalid document caused money mutation: err=%v %v", err, calls)
			}
		}
	})
}

func TestImageBillingProvenanceSurvivesRestartAndResolverCannotRebind(t *testing.T) {
	store := newImageBillingMemoryStore()
	query := map[string]any{
		"owner_id": "credential-owner", "sub2api_user_id": "gateway-user", "gateway_base_url": "https://gateway.test",
		"api_key_id": "key-id", "group_id": "group-id", "credential_sha256": strings.Repeat("a", 64), "system_default": false,
		"api_key": "must-be-dropped", "raw_response": "must-also-be-dropped",
		"stored_binding": map[string]any{"owner_id": "credential-owner", "credential_sha256": strings.Repeat("b", 64), "session_token": "must-be-dropped"},
	}
	handler := func(context.Context, Identity, map[string]any) (map[string]any, error) {
		row := imageBillingTestEvidence("original-task", nil)
		row["cost_status"] = "pending"
		row["query_binding"] = query
		delete(row, "account_id") // The gateway user must never become account_id.
		return imageBillingResult([]map[string]any{row}), nil
	}
	ledger := newImageBillingLedger()
	svc := newImageTaskService(store, handler, nil, nil, nil, nil)
	svc.SetExternalBilling(ledger)
	if err := imageBillingSubmit(svc, "provenance", util.ImageModelGPTOfficial); err != nil {
		t.Fatal(err)
	}
	waitImageBilling(t, svc, "provenance", func(row map[string]any) bool { return row["billing_state"] == "cost_pending" })
	svc.Close()
	restored := newImageTaskService(store, nil, nil, nil, nil, nil)
	defer restored.Close()
	restored.SetExternalBilling(ledger)
	queries := 0
	restored.SetBillingCostResolver(func(_ context.Context, row map[string]any) (map[string]any, error) {
		queries++
		pinned := util.StringMap(row["query_binding"])
		if row["account_id"] != nil || pinned["credential_sha256"] != strings.Repeat("a", 64) ||
			util.StringMap(pinned["stored_binding"])["credential_sha256"] != strings.Repeat("b", 64) {
			t.Fatalf("provenance was conflated or lost: %#v", row)
		}
		row["upstream_task_id"] = "new-task-on-different-account"
		row["credits_cost"], row["cost_status"] = 0, "confirmed"
		return row, nil
	})
	restored.reconcileImageBilling(context.Background())
	row := imageBillingRecord(restored, "provenance")
	_, calls := ledger.snapshot()
	if queries != 1 || row["billing_state"] != "manual_review" || len(calls) != 1 {
		t.Fatalf("resolver re-bound provenance: %d %v %#v", queries, calls, row)
	}
	audit, _ := store.LoadJSONDocument(imageBillingDocument)
	data, _ := json.Marshal(audit)
	if strings.Contains(string(data), "must-be-dropped") || strings.Contains(string(data), "must-also-be-dropped") {
		t.Fatalf("credential/raw payload leaked into audit: %s", data)
	}
}

func TestImageBillingPendingAuditOnlyRecordResolvesAfterRetention(t *testing.T) {
	store, ledger := newImageBillingMemoryStore(), newImageBillingLedger()
	handler := func(context.Context, Identity, map[string]any) (map[string]any, error) {
		row := imageBillingTestEvidence("audit-only", nil)
		row["cost_status"] = "pending"
		return imageBillingResult([]map[string]any{row}), nil
	}
	svc := newImageTaskService(store, handler, nil, nil, nil, nil)
	svc.SetExternalBilling(ledger)
	if err := imageBillingSubmit(svc, "audit-only", util.ImageModelGPTOfficial); err != nil {
		t.Fatal(err)
	}
	waitImageBilling(t, svc, "audit-only", func(row map[string]any) bool { return row["billing_state"] == "cost_pending" })
	svc.mu.Lock()
	task := svc.tasks[taskKey(ownerID(imageBillingIdentity()), "audit-only")]
	task["updated_at"] = "2000-01-01 00:00:00"
	task["billing_execution_finished"] = false // Crash after cancellation, before handler cleanup.
	svc.cleanupLocked()
	if err := svc.saveLocked(); err != nil {
		t.Fatal(err)
	}
	svc.mu.Unlock()
	svc.Close()
	restored := newImageTaskService(store, nil, nil, nil, nil, nil)
	defer restored.Close()
	restored.SetExternalBilling(ledger)
	restored.SetBillingCostResolver(func(_ context.Context, row map[string]any) (map[string]any, error) {
		row["credits_cost"], row["cost_status"] = "1.1055", "confirmed"
		return row, nil
	})
	restored.reconcileImageBilling(context.Background())
	row := imageBillingRecord(restored, "audit-only")
	net, _ := ledger.snapshot()
	if row["billing_state"] != "settled" || math.Abs(net-0.92862) > 1e-12 {
		t.Fatalf("expired pending audit did not resolve after restart: net=%.15f %#v", net, row)
	}
}

func TestImageBillingDuplicateConsumptionIdentityCannotBeSummed(t *testing.T) {
	for _, test := range []struct {
		name, credits, firstAccount, secondAccount string
	}{
		{"identical", "0.3", "actual-upstream-account", "actual-upstream-account"},
		{"conflicting_cost", "1.1055", "actual-upstream-account", "actual-upstream-account"},
		{"first_account_missing", "0.3", "", "actual-upstream-account"},
		{"second_account_missing", "0.3", "actual-upstream-account", ""},
		{"both_accounts_missing", "0.3", "", ""},
		{"missing_account_and_conflicting_cost", "1.1055", "", "actual-upstream-account"},
	} {
		t.Run(test.name, func(t *testing.T) {
			evidence := []map[string]any{
				imageBillingTestEvidence("same-upstream-task", "0.3"),
				imageBillingTestEvidence("same-upstream-task", test.credits),
			}
			evidence[0]["account_id"], evidence[1]["account_id"] = test.firstAccount, test.secondAccount
			row := map[string]any{
				"model": util.ImageModelGPTOfficial, imageTaskExternalModelKey: util.ImageModelGPTOfficial,
				"billing_evidence": evidence,
			}
			initializeImageBillingReservation(row)
			if expected, reason := imageBillingExpected(row); expected != nil || reason != "duplicate_consumption_identity" {
				t.Fatalf("duplicate consumption was summed: expected=%v reason=%s", expected, reason)
			}
			handler := func(context.Context, Identity, map[string]any) (map[string]any, error) {
				return imageBillingResult(evidence), nil
			}
			ledger := newImageBillingLedger()
			svc := newImageTaskService(newImageBillingMemoryStore(), handler, nil, nil, nil, nil)
			defer svc.Close()
			svc.SetExternalBilling(ledger)
			if err := imageBillingSubmit(svc, "duplicate", util.ImageModelGPTOfficial); err != nil {
				t.Fatal(err)
			}
			row = waitImageBilling(t, svc, "duplicate", func(row map[string]any) bool { return row["billing_state"] == "manual_review" })
			_, calls := ledger.snapshot()
			if len(calls) != 1 || row["billing_consumed_amount"] != nil || row["billing_expected_balance"] != nil ||
				row["billing_failure_code"] != "duplicate_consumption_identity" {
				t.Fatalf("duplicate or conflicting identity reached ledger: %v %#v", calls, row)
			}
		})
	}
}

func TestImageBillingRealCreditsWithoutUpstreamTaskIDRemainManual(t *testing.T) {
	for _, failed := range []bool{false, true} {
		t.Run(fmt.Sprint(failed), func(t *testing.T) {
			handler := func(context.Context, Identity, map[string]any) (map[string]any, error) {
				row := imageBillingTestEvidence("", "1.1055")
				result := imageBillingResult([]map[string]any{row})
				result[imageTaskExternalConsumedAmountKey] = 0.11055
				result[imageTaskExternalAmountUnitKey] = imageTaskAmountUnitAPIMartCost
				if failed {
					return result, errors.New("submitted synchronous wrapper failed")
				}
				return result, nil
			}
			ledger := newImageBillingLedger()
			svc := newImageTaskService(newImageBillingMemoryStore(), handler, nil, nil, nil, nil)
			defer svc.Close()
			svc.SetExternalBilling(ledger)
			if err := imageBillingSubmit(svc, "no-upstream-id", util.ImageModelGPTOfficial); err != nil {
				t.Fatal(err)
			}
			row := waitImageBilling(t, svc, "no-upstream-id", func(row map[string]any) bool { return row["billing_state"] == "manual_review" })
			evidence := util.AsMapSlice(row["billing_evidence"])
			_, calls := ledger.snapshot()
			if len(calls) != 1 || row["billing_expected_balance"] != nil || row["billing_consumed_amount"] != nil ||
				len(evidence) != 1 || evidence[0]["credits_cost"] != "1.1055" {
				t.Fatalf("unidentified real credits must retain proof and reserve: %v %#v", calls, row)
			}
		})
	}
}
