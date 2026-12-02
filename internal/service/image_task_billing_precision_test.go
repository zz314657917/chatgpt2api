package service

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"sync"
	"testing"

	"chatgpt2api/internal/util"
)

// This deterministic fixture models decimal(20,8) and raw %.8f fingerprints.
// It is not a PostgreSQL integration test. Monetary assertions use integer
// decimal units, not float tolerances.
type imageBillingDecimalCharge struct {
	fingerprint string
	amount      int64
	refunded    int64
	status      string
}

type imageBillingDecimalLedger struct {
	mu      sync.Mutex
	charges map[string]*imageBillingDecimalCharge
	net     int64
	calls   int
}

func imageBillingDecimalUnits(amount float64) int64 {
	value, ok := new(big.Rat).SetString(strconv.FormatFloat(amount, 'g', -1, 64))
	if !ok || value.Sign() <= 0 {
		return 0
	}
	value.Mul(value, big.NewRat(100000000, 1))
	whole, rest := new(big.Int), new(big.Int)
	whole.QuoRem(value.Num(), value.Denom(), rest)
	if new(big.Int).Lsh(rest, 1).Cmp(value.Denom()) >= 0 {
		whole.Add(whole, big.NewInt(1))
	}
	return whole.Int64()
}

func (b *imageBillingDecimalLedger) apply(ctx context.Context, action string, amount float64, ref BillingReference) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	b.calls++
	if b.charges == nil {
		b.charges = map[string]*imageBillingDecimalCharge{}
	}
	fingerprint := fmt.Sprintf("%s|%s|%.8f|%s", ref.ChargeKey, ref.RefundForKey, amount, ref.AmountUnit)
	balance := amount
	if ref.AmountUnit == imageTaskAmountUnitAPIMartCost {
		balance *= 7 * 1.2
	}
	units := imageBillingDecimalUnits(balance)
	if units <= 0 {
		return errors.New("decimal amount positive constraint")
	}
	existing := b.charges[ref.ChargeKey]
	if existing != nil && existing.fingerprint != fingerprint {
		return errors.New("decimal ledger fingerprint conflict")
	}
	switch action {
	case "reserve":
		if existing == nil {
			b.charges[ref.ChargeKey] = &imageBillingDecimalCharge{fingerprint: fingerprint, amount: units, status: "reserved"}
			b.net += units
		}
	case "commit":
		if existing == nil {
			return errors.New("decimal ledger missing reservation")
		}
		if existing.status == "reserved" {
			existing.status = "committed"
		}
	case "refund":
		if existing != nil {
			return nil
		}
		original := b.charges[ref.RefundForKey]
		if original == nil || original.status != "reserved" || units+original.refunded > original.amount {
			return errors.New("decimal ledger invalid refund")
		}
		original.refunded += units
		if original.refunded == original.amount {
			original.status = "refunded"
		}
		b.net -= units
		b.charges[ref.ChargeKey] = &imageBillingDecimalCharge{fingerprint: fingerprint, amount: units, status: "refunded"}
	}
	return nil
}

func (b *imageBillingDecimalLedger) ReserveTask(ctx context.Context, _ Identity, _ map[string]any, amount float64, ref BillingReference) error {
	return b.apply(ctx, "reserve", amount, ref)
}

func (b *imageBillingDecimalLedger) CommitTask(ctx context.Context, _ Identity, _ map[string]any, amount float64, ref BillingReference) error {
	return b.apply(ctx, "commit", amount, ref)
}

func (b *imageBillingDecimalLedger) RefundTask(ctx context.Context, _ Identity, _ map[string]any, amount float64, ref BillingReference) error {
	return b.apply(ctx, "refund", amount, ref)
}

func (b *imageBillingDecimalLedger) snapshot() (string, int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return big.NewRat(b.net, 100000000).FloatString(8), b.calls
}

func imageBillingAssertExactDecimal(t *testing.T, actual any, expected string) {
	t.Helper()
	got, valid := new(big.Rat).SetString(fmt.Sprint(actual))
	want, wantValid := new(big.Rat).SetString(expected)
	if !valid || !wantValid || got.Cmp(want) != 0 {
		t.Fatalf("exact decimal = %v, want %s", actual, expected)
	}
}

func TestImageBillingReceiverDecimalPrecision(t *testing.T) {
	for _, test := range []struct {
		name, credits, balance string
		manual                 bool
	}{
		{"normal_surcharge", "1.1055", "0.92862000", false},
		{"normal_refund", "0.1", "0.08400000", false},
		{"exact_eight_places", "0.0000002500", "0.00000021", false},
		{"explicit_zero", "0", "0", false},
		{"tiny_credit", "0.000000001", "0.00000000084", true},
		{"long_credit", "0.123456789123", "0.10370370286332", true},
		{"qa_old_normal", "0.12345678", "0.1037036952", true},
		{"tiny_surcharge", "0.26071429", "0.2190000036", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			store, ledger := newImageBillingMemoryStore(), &imageBillingDecimalLedger{}
			handler := func(context.Context, Identity, map[string]any) (map[string]any, error) {
				return imageBillingResult([]map[string]any{imageBillingTestEvidence("decimal-upstream", test.credits)}), nil
			}
			svc := newImageTaskService(store, handler, nil, nil, nil, nil)
			defer svc.Close()
			svc.SetExternalBilling(ledger)
			if err := imageBillingSubmit(svc, "decimal", util.ImageModelGPTOfficial); err != nil {
				t.Fatal(err)
			}
			state := "settled"
			if test.manual {
				state = "manual_review"
			}
			row := waitImageBilling(t, svc, "decimal", func(row map[string]any) bool { return row["billing_state"] == state })
			net, calls := ledger.snapshot()
			imageBillingAssertExactDecimal(t, row["billing_mathematical_balance"], test.balance)
			if test.manual {
				if calls != 1 || row["billing_failure_code"] != "unsupported_receiver_precision" ||
					row["billing_expected_balance"] != nil || row["billing_consumed_amount"] != nil || row["billing_plan"] != nil {
					t.Fatalf("unrepresentable amount reached final ledger: %s calls=%d row=%#v", net, calls, row)
				}
				reservation := util.StringMap(row["billing_reservation"])
				imageBillingAssertExactDecimal(t, net, fmt.Sprint(reservation["amount"]))
			} else {
				imageBillingAssertExactDecimal(t, net, test.balance)
				imageBillingAssertExactDecimal(t, row["billing_expected_balance"], net)
				imageBillingAssertExactDecimal(t, row["billing_net_balance"], net)
			}
			if got := util.AsMapSlice(row["billing_evidence"])[0]["credits_cost"]; got != test.credits {
				t.Fatalf("raw credits changed: got=%v want=%s", got, test.credits)
			}
			restored := newImageTaskService(store, nil, nil, nil, nil, nil)
			defer restored.Close()
			restored.SetExternalBilling(ledger)
			restored.settleTaskBilling(taskKey(ownerID(imageBillingIdentity()), "decimal"))
			retained := imageBillingRecord(restored, "decimal")
			afterNet, afterCalls := ledger.snapshot()
			if retained["billing_state"] != state || afterNet != net || afterCalls != calls {
				t.Fatalf("restart changed decimal disposition: net=%s calls=%d row=%#v", afterNet, afterCalls, retained)
			}
		})
	}
}

func TestImageBillingDecimalGuardRejectsUnsafeSavedPlan(t *testing.T) {
	store, ledger := newImageBillingMemoryStore(), &imageBillingDecimalLedger{}
	svc := newImageTaskService(store, nil, nil, nil, nil, nil)
	defer svc.Close()
	svc.SetExternalBilling(ledger)
	row := map[string]any{
		"id": "old-plan", "owner_id": ownerID(imageBillingIdentity()), "status": TaskStatusSuccess,
		"billing_provider": AuthProviderSub2API, "billing_reserve_ack": true,
		"billing_reservation": map[string]any{"amount": 0.219, "amount_unit": "", "charge_key": "original"},
		"billing_plan":        map[string]any{"expected_balance": "0.1037036952", "steps": []map[string]any{}},
	}
	svc.mu.Lock()
	svc.tasks[taskKey(ownerID(imageBillingIdentity()), "old-plan")] = row
	ok := svc.freezeImageBillingPlanLocked(row)
	svc.mu.Unlock()
	_, calls := ledger.snapshot()
	if ok || calls != 0 || row["billing_state"] != "manual_review" || row["billing_failure_code"] != "unsupported_receiver_precision" {
		t.Fatalf("unsafe saved plan replayed: %#v", row)
	}
}

func TestImageBillingDecimalBalanceRangeAndTransport(t *testing.T) {
	for _, text := range []string{"0.000000001", "1000000000000", "999999999999.99999999"} {
		t.Run(strings.ReplaceAll(text, ".", "_"), func(t *testing.T) {
			amount, ok := new(big.Rat).SetString(text)
			if !ok || imageBillingSupportedBalance(amount) {
				t.Fatalf("unsupported decimal/transport amount accepted: %s", text)
			}
		})
	}
}
