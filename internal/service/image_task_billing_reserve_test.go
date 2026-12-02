package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"chatgpt2api/internal/util"
)

func TestImageBillingReserveFailurePreservesErrorAndControlledAudit(t *testing.T) {
	private := "private raw response and prompt must not enter billing audit"
	balanceErr := BillingLimitError{BillingType: BillingTypeStandard, Code: "user_balance_insufficient", Message: private}
	for _, test := range []struct {
		name     string
		err      error
		rejected bool
	}{
		{"typed_balance_rejection", balanceErr, true},
		{"wrapped_balance_rejection", fmt.Errorf("private wrapper: %w", balanceErr), true},
		{"deadline_ambiguous", context.DeadlineExceeded, false},
		{"balance_words_are_not_proof", errors.New("user balance insufficient: " + private), false},
	} {
		t.Run(test.name, func(t *testing.T) {
			store, ledger := newImageBillingMemoryStore(), newImageBillingLedger()
			ledger.before = func(action string) error {
				if action == "reserve" {
					return test.err
				}
				return nil
			}
			var generated atomic.Int32
			handler := func(context.Context, Identity, map[string]any) (map[string]any, error) {
				generated.Add(1)
				return nil, errors.New("must not generate after failed reserve")
			}
			svc := newImageTaskService(store, handler, nil, nil, nil, nil)
			defer svc.Close()
			svc.SetExternalBilling(ledger)
			err := imageBillingSubmit(svc, "rejected", util.ImageModelGPTOfficial)
			if !errors.Is(err, test.err) {
				t.Fatalf("reserve error chain lost: got=%v want=%v", err, test.err)
			}
			var creditErr BillingLimitError
			if got := errors.As(err, &creditErr); got != test.rejected ||
				(got && (creditErr.Code != balanceErr.Code || creditErr.Message != private)) {
				t.Fatalf("handler billing classification changed: got=%#v err=%v", creditErr, err)
			}
			row := imageBillingRecord(svc, "rejected")
			_, calls := ledger.snapshot()
			if generated.Load() != 0 || len(calls) != 1 || row["billing_consumed_amount"] != nil ||
				row["billing_plan"] != nil || row["billing_expected_balance"] != nil {
				t.Fatalf("failed reserve allowed generation/settlement: calls=%v row=%#v", calls, row)
			}
			wantState, wantCode, wantNet := "reserve_pending", "reserve_unconfirmed", "unknown"
			if test.rejected {
				wantState, wantCode, wantNet = "reserve_rejected", "reserve_balance_insufficient", "confirmed"
				imageBillingAssertExactDecimal(t, row["billing_net_balance"], "0")
			}
			if row["billing_state"] != wantState || row["billing_failure_code"] != wantCode ||
				row["billing_net_status"] != wantNet || util.ToBool(row["billing_reserve_ack"]) {
				t.Fatalf("reserve rejection/ambiguity conflated: %#v", row)
			}
			doc, loadErr := store.LoadJSONDocument(imageBillingDocument)
			if loadErr != nil {
				t.Fatal(loadErr)
			}
			raw, marshalErr := json.Marshal(doc)
			if marshalErr != nil || strings.Contains(string(raw), private) || strings.Contains(string(raw), "private wrapper") {
				t.Fatalf("original diagnostic leaked into audit: error=%v audit=%s", marshalErr, raw)
			}
			if test.rejected {
				svc.settleTaskBilling(taskKey(ownerID(imageBillingIdentity()), "rejected"))
				restored := newImageTaskService(store, handler, nil, nil, nil, nil)
				defer restored.Close()
				restored.SetExternalBilling(ledger)
				restored.settleTaskBilling(taskKey(ownerID(imageBillingIdentity()), "rejected"))
				_, after := ledger.snapshot()
				if generated.Load() != 0 || len(after) != 1 || pendingTaskBillingSettlementRequired(row) {
					t.Fatalf("known rejection was replayed after restart: %v", after)
				}
			}
		})
	}
}

func TestImageBillingReserveReplayRejectionKeepsPriorAmbiguity(t *testing.T) {
	store, ledger := newImageBillingMemoryStore(), newImageBillingLedger()
	ledger.timeoutOnce = "reserve"
	svc := newImageTaskService(store, nil, nil, nil, nil, nil)
	defer svc.Close()
	svc.SetExternalBilling(ledger)
	if err := imageBillingSubmit(svc, "ambiguous-rejection", util.ImageModelGPTOfficial); err == nil {
		t.Fatal("ambiguous first reserve unexpectedly succeeded")
	}
	ledger.before = func(action string) error {
		if action == "reserve" {
			return fmt.Errorf("private later rejection: %w", NewBillingLimitError(BillingTypeStandard))
		}
		return nil
	}
	if svc.settleTaskBilling(taskKey(ownerID(imageBillingIdentity()), "ambiguous-rejection")) {
		t.Fatal("later rejection falsely settled an earlier ambiguous debit")
	}
	row := imageBillingRecord(svc, "ambiguous-rejection")
	net, calls := ledger.snapshot()
	if net <= 0 || len(calls) != 2 || row["billing_state"] != "manual_review" ||
		row["billing_failure_code"] != "reserve_replay_rejected" || row["billing_net_status"] != "unknown" ||
		row["billing_consumed_amount"] != nil || row["billing_plan"] != nil {
		t.Fatalf("later rejection erased earlier unknown reserve: net=%v calls=%v row=%#v", net, calls, row)
	}
}
