package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"chatgpt2api/internal/storage"
	"chatgpt2api/internal/util"
)

func TestImageTaskServiceIdempotencyOwnerIsolationAndCompletion(t *testing.T) {
	handlerCalls := make(chan map[string]any, 4)
	handler := func(ctx context.Context, identity Identity, payload map[string]any) (map[string]any, error) {
		handlerCalls <- payload
		return map[string]any{"data": []map[string]any{{"url": "https://example.test/image.png"}}}, nil
	}
	svc := newTestImageTaskService(t, handler, handler, handler, func() int { return 30 })

	alice := Identity{ID: "alice", Name: "Alice", Role: "user"}
	bob := Identity{ID: "bob", Name: "Bob", Role: "user"}

	first, err := svc.SubmitGeneration(context.Background(), alice, "task-1", "draw", "gpt-image-2", "1024x1024", "high", "https://base.test", 1, nil)
	if err != nil {
		t.Fatalf("SubmitGeneration() error = %v", err)
	}
	second, err := svc.SubmitGeneration(context.Background(), alice, "task-1", "different", "gpt-image-2", "1024x1024", "high", "https://base.test", 1, nil)
	if err != nil {
		t.Fatalf("second SubmitGeneration() error = %v", err)
	}
	if first["id"] != second["id"] {
		t.Fatalf("idempotent task id mismatch: %#v %#v", first, second)
	}
	waitForTaskStatus(t, svc, alice, "task-1", TaskStatusSuccess)
	select {
	case <-handlerCalls:
	default:
		t.Fatal("handler was not called")
	}
	if len(handlerCalls) != 0 {
		t.Fatalf("handler calls after duplicate = %d extra, want 0", len(handlerCalls))
	}
	if got := svc.ListTasks(bob, []string{"task-1"}); len(got["items"].([]map[string]any)) != 0 {
		t.Fatalf("bob can see alice task: %#v", got)
	}
	if got := svc.ListTasks(bob, []string{"task-1"}); len(got["missing_ids"].([]string)) != 1 {
		t.Fatalf("bob missing ids = %#v", got)
	}
}

func TestImageTaskServiceUsesOwnerIDAroundCredentialRotation(t *testing.T) {
	handlerCalls := make(chan map[string]any, 4)
	handler := func(ctx context.Context, identity Identity, payload map[string]any) (map[string]any, error) {
		handlerCalls <- payload
		return map[string]any{"data": []map[string]any{{"url": "https://example.test/image.png"}}}, nil
	}
	svc := newTestImageTaskService(t, handler, handler, handler, func() int { return 30 })
	ownerID := "linuxdo:123"
	oldKey := Identity{ID: ownerID, OwnerID: ownerID, CredentialID: "key-old", Name: "Alice", Role: "user"}
	newKey := Identity{ID: ownerID, OwnerID: ownerID, CredentialID: "key-new", Name: "Alice", Role: "user"}
	otherOwner := Identity{ID: "linuxdo:456", OwnerID: "linuxdo:456", CredentialID: "key-other", Name: "Bob", Role: "user"}

	if _, err := svc.SubmitGeneration(context.Background(), oldKey, "task-1", "draw", "gpt-image-2", "1024x1024", "high", "https://base.test", 1, nil); err != nil {
		t.Fatalf("SubmitGeneration() error = %v", err)
	}
	waitForTaskStatus(t, svc, newKey, "task-1", TaskStatusSuccess)
	if got := svc.ListTasks(newKey, []string{"task-1"}); len(got["items"].([]map[string]any)) != 1 {
		t.Fatalf("rotated credential cannot see owner task: %#v", got)
	}
	if got := svc.ListTasks(otherOwner, []string{"task-1"}); len(got["items"].([]map[string]any)) != 0 || len(got["missing_ids"].([]string)) != 1 {
		t.Fatalf("other owner should not see task: %#v", got)
	}
	if _, err := svc.SubmitGeneration(context.Background(), newKey, "task-1", "different", "gpt-image-2", "1024x1024", "high", "https://base.test", 1, nil); err != nil {
		t.Fatalf("second SubmitGeneration() error = %v", err)
	}
	if len(handlerCalls) != 1 {
		t.Fatalf("credential rotation should not create a duplicate task, handler calls = %d", len(handlerCalls))
	}
}

func TestImageTaskServiceListTasksReturnsEmptyArrays(t *testing.T) {
	svc := newTestImageTaskService(t, failingImageTaskHandler, failingImageTaskHandler, failingImageTaskHandler, func() int { return 30 })
	identity := Identity{ID: "alice", Name: "Alice", Role: "user"}

	for name, got := range map[string]map[string]any{
		"empty list":   svc.ListTasks(identity, nil),
		"missing task": svc.ListTasks(identity, []string{"missing"}),
	} {
		items, ok := got["items"].([]map[string]any)
		if !ok {
			t.Fatalf("%s items type = %T", name, got["items"])
		}
		if items == nil {
			t.Fatalf("%s items is nil", name)
		}
		missing, ok := got["missing_ids"].([]string)
		if !ok {
			t.Fatalf("%s missing_ids type = %T", name, got["missing_ids"])
		}
		if missing == nil {
			t.Fatalf("%s missing_ids is nil", name)
		}

		data, err := json.Marshal(got)
		if err != nil {
			t.Fatalf("%s Marshal() error = %v", name, err)
		}
		text := string(data)
		if strings.Contains(text, `"items":null`) || strings.Contains(text, `"missing_ids":null`) {
			t.Fatalf("%s encoded nil arrays: %s", name, text)
		}
	}
}

func TestImageTaskServicePublicTaskIncludesDurationSeconds(t *testing.T) {
	item := publicTask(map[string]any{
		"id":         "task-1",
		"status":     TaskStatusSuccess,
		"mode":       "chat",
		"model":      "gpt-5.1",
		"created_at": "2026-06-09 12:00:00",
		"updated_at": "2026-06-09 12:01:05",
	})
	if got := util.ToInt(item["duration_seconds"], -1); got != 65 {
		t.Fatalf("duration_seconds = %d, want 65 in %#v", got, item)
	}
}

func TestImageTaskServicePublicTaskIncludesPendingBillingCharge(t *testing.T) {
	item := publicTask(map[string]any{
		"id":                             "task-1",
		"status":                         TaskStatusRunning,
		"mode":                           "chat",
		"model":                          "gpt-5.1",
		imageTaskBillingChargedAmountKey: 1,
		imageTaskBillingUnitAmountKey:    1,
	})
	if got := util.ToInt(item[imageTaskBillingChargedAmountKey], -1); got != 1 {
		t.Fatalf("billing_charged_amount = %d, want 1 in %#v", got, item)
	}
	if got := util.ToInt(item["billing_consumed_amount"], -1); got != -1 {
		t.Fatalf("billing_consumed_amount = %d, want absent in %#v", got, item)
	}

	settled := publicTask(map[string]any{
		"id":                             "task-2",
		"status":                         TaskStatusSuccess,
		"mode":                           "chat",
		"model":                          "gpt-5.1",
		imageTaskBillingChargedAmountKey: 1,
		"billing_consumed_amount":        1,
	})
	if got := util.ToInt(settled["billing_consumed_amount"], -1); got != 1 {
		t.Fatalf("settled billing_consumed_amount = %d, want 1 in %#v", got, settled)
	}
	if _, ok := settled[imageTaskBillingChargedAmountKey]; ok {
		t.Fatalf("settled task should not expose pending charge: %#v", settled)
	}
}

func TestImageTaskServiceStoresResolvedModelFromHandlerResult(t *testing.T) {
	handler := func(context.Context, Identity, map[string]any) (map[string]any, error) {
		return map[string]any{
			"model":       util.ImageModelGPT55,
			"output_type": "text",
			"data":        []map[string]any{{"text_response": "hello"}},
		}, nil
	}
	svc := newTestImageTaskService(t, failingImageTaskHandler, failingImageTaskHandler, handler, func() int { return 30 })
	billing := &recordingExternalTaskBilling{}
	svc.SetExternalBilling(billing)
	identity := Identity{ID: "sub2api:42", OwnerID: "sub2api:42", Role: AuthRoleUser, Provider: AuthProviderSub2API}

	_, err := svc.SubmitChat(context.Background(), identity, "chat-resolved-model", "hello", util.ImageModelAuto, []map[string]any{{"role": "user", "content": "hello"}}, true)
	if err != nil {
		t.Fatalf("SubmitChat() error = %v", err)
	}
	waitForTaskStatus(t, svc, identity, "chat-resolved-model", TaskStatusSuccess)
	got := svc.ListTasks(identity, []string{"chat-resolved-model"})
	item := got["items"].([]map[string]any)[0]
	if model := util.Clean(item["model"]); model != util.ImageModelGPT55 {
		t.Fatalf("stored model = %q, want %q in %#v", model, util.ImageModelGPT55, item)
	}
	if !reflect.DeepEqual(billing.calls, []string{"reserve", "commit"}) {
		t.Fatalf("external billing calls = %#v", billing.calls)
	}
	if model := util.Clean(billing.commitTask["model"]); model != util.ImageModelGPT55 {
		t.Fatalf("external billing task model = %q, want %q in %#v", model, util.ImageModelGPT55, billing.commitTask)
	}
}

func TestImageTaskServiceExternalBillingMissingCreditsKeepsReservationPending(t *testing.T) {
	handler := func(context.Context, Identity, map[string]any) (map[string]any, error) {
		return map[string]any{"data": []map[string]any{{"url": "https://example.test/image.png"}}}, nil
	}
	svc := newTestImageTaskService(t, handler, handler, handler, func() int { return 30 })
	billing := &recordingExternalTaskBilling{}
	svc.SetExternalBilling(billing)
	identity := Identity{ID: "sub2api:42", OwnerID: "sub2api:42", Role: AuthRoleUser, Provider: AuthProviderSub2API}

	_, err := svc.SubmitEdit(context.Background(), identity, "official-edit-cost", "edit", util.ImageModelGPTOfficial, "16:9", "medium", "https://base.test", []any{"image"}, 1, nil)
	if err != nil {
		t.Fatalf("SubmitEdit() error = %v", err)
	}
	waitForTaskStatus(t, svc, identity, "official-edit-cost", TaskStatusSuccess)

	if len(billing.reserveAmounts) == 0 || billing.reserveAmounts[0] != 0.219 {
		t.Fatalf("first external reserve amount = %#v, want 0.219", billing.reserveAmounts)
	}
	if billing.commitAmount != 0 || billing.refundAmount != 0 {
		t.Fatalf("unconfirmed credits must retain reserve: %#v", billing)
	}
	if billing.reserveUnit != "" || billing.commitUnit != "" {
		t.Fatalf("external amount units reserve=%q commit=%q, want empty", billing.reserveUnit, billing.commitUnit)
	}
	got := svc.ListTasks(identity, []string{"official-edit-cost"})
	item := got["items"].([]map[string]any)[0]
	if util.ToInt(item["billing_consumed_amount"], -1) != -1 {
		t.Fatalf("missing credits must not invent consumed amount: %#v", item)
	}
}

func TestImageTaskServiceExternalBillingUsesTaskStatusCostOverride(t *testing.T) {
	handler := func(context.Context, Identity, map[string]any) (map[string]any, error) {
		return map[string]any{
			"external_billing_consumed_amount": 0.11055,
			"external_billing_amount_unit":     imageTaskAmountUnitAPIMartCost,
			"billing_evidence":                 []map[string]any{imageBillingTestEvidence("official-status", "1.1055")},
			"data": []map[string]any{
				{"url": "https://example.test/image.png"},
			},
		}, nil
	}
	svc := newTestImageTaskService(t, handler, handler, handler, func() int { return 30 })
	billing := &recordingExternalTaskBilling{}
	svc.SetExternalBilling(billing)
	identity := Identity{ID: "sub2api:42", OwnerID: "sub2api:42", Role: AuthRoleUser, Provider: AuthProviderSub2API}

	_, err := svc.submit(context.Background(), identity, "official-edit-status-cost", "edit", map[string]any{
		"prompt":        "edit",
		"model":         util.ImageModelGPTOfficial,
		"size":          "16:9",
		"quality":       "medium",
		"images":        []any{"image"},
		"output_format": "png",
		"base_url":      "https://base.test",
	})
	if err != nil {
		t.Fatalf("submit() error = %v", err)
	}
	waitForTaskBillingConsumed(t, svc, identity, "official-edit-status-cost", 929)

	if len(billing.commitAmounts) != 2 || billing.commitAmounts[0] != 0.219 || billing.commitAmounts[1] < 0.08447 || billing.commitAmounts[1] > 0.08449 {
		t.Fatalf("external commit amounts = %#v, want [0.219 ~0.08448]", billing.commitAmounts)
	}
	if len(billing.reserveAmounts) != 2 || billing.reserveAmounts[0] != 0.219 || billing.reserveAmounts[1] < 0.08447 || billing.reserveAmounts[1] > 0.08449 {
		t.Fatalf("external reserve amounts = %#v, want [0.219 ~0.08448]", billing.reserveAmounts)
	}
	if billing.reserveUnit != imageTaskAmountUnitAPIMartCost || billing.commitUnit != imageTaskAmountUnitAPIMartCost {
		t.Fatalf("external amount units reserve=%q commit=%q, want %q for status-cost surcharge", billing.reserveUnit, billing.commitUnit, imageTaskAmountUnitAPIMartCost)
	}
	got := svc.ListTasks(identity, []string{"official-edit-status-cost"})
	item := got["items"].([]map[string]any)[0]
	if util.ToInt(item["billing_consumed_amount"], -1) != 929 {
		t.Fatalf("local consumed amount = %#v, want 929 in %#v", item["billing_consumed_amount"], item)
	}
}

func TestImageTaskServiceExternalBillingIgnoresAPIMartCostOverrideForGPTImage2(t *testing.T) {
	tests := []struct {
		name string
		cost float64
	}{
		{name: "higher than fixed price", cost: 0.0085},
		{name: "lower than fixed price", cost: 0.004},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handler := func(context.Context, Identity, map[string]any) (map[string]any, error) {
				return map[string]any{
					"external_billing_consumed_amount": tt.cost,
					"external_billing_amount_unit":     imageTaskAmountUnitAPIMartCost,
					"data": []map[string]any{
						{"url": "https://example.test/image.png"},
					},
				}, nil
			}
			svc := newTestImageTaskService(t, handler, handler, handler, func() int { return 30 })
			billing := &recordingExternalTaskBilling{}
			svc.SetExternalBilling(billing)
			identity := Identity{ID: "sub2api:42", OwnerID: "sub2api:42", Role: AuthRoleUser, Provider: AuthProviderSub2API}
			taskID := "gpt-image-2-fixed-cost-" + strings.ReplaceAll(tt.name, " ", "-")

			_, err := svc.SubmitGeneration(context.Background(), identity, taskID, "draw", util.ImageModelGPT, "1024x1024", "high", "https://base.test", 1, nil)
			if err != nil {
				t.Fatalf("SubmitGeneration() error = %v", err)
			}
			waitForTaskBillingConsumed(t, svc, identity, taskID, 51)

			if !reflect.DeepEqual(billing.calls, []string{"reserve", "commit"}) {
				t.Fatalf("external billing calls = %#v, want reserve/commit", billing.calls)
			}
			if !reflect.DeepEqual(billing.reserveAmounts, []float64{0.051}) || !reflect.DeepEqual(billing.commitAmounts, []float64{0.051}) {
				t.Fatalf("external billing amounts reserve=%#v commit=%#v, want fixed 0.051", billing.reserveAmounts, billing.commitAmounts)
			}
			if billing.reserveUnit != "" || billing.commitUnit != "" {
				t.Fatalf("external amount units reserve=%q commit=%q, want balance units", billing.reserveUnit, billing.commitUnit)
			}
		})
	}
}

func TestImageTaskServiceExternalBillingCostOverrideSurchargesOnlyDeltaWhenStoredPrechargeMissingExternalAmount(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	handler := func(ctx context.Context, identity Identity, payload map[string]any) (map[string]any, error) {
		close(started)
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return map[string]any{
			"external_billing_consumed_amount": 0.11055,
			"external_billing_amount_unit":     imageTaskAmountUnitAPIMartCost,
			"billing_evidence":                 []map[string]any{imageBillingTestEvidence("official-legacy", "1.1055")},
			"data": []map[string]any{
				{"url": "https://example.test/image.png"},
			},
		}, nil
	}
	svc := newTestImageTaskService(t, handler, handler, handler, func() int { return 30 })
	billing := &recordingExternalTaskBilling{}
	svc.SetExternalBilling(billing)
	identity := Identity{ID: "sub2api:42", OwnerID: "sub2api:42", Role: AuthRoleUser, Provider: AuthProviderSub2API}
	taskID := "official-edit-status-cost-legacy-precharge"

	_, err := svc.submit(context.Background(), identity, taskID, "edit", map[string]any{
		"prompt":        "edit",
		"model":         util.ImageModelGPTOfficial,
		"size":          "16:9",
		"quality":       "medium",
		"images":        []any{"image"},
		"output_format": "png",
		"base_url":      "https://base.test",
	})
	if err != nil {
		t.Fatalf("submit() error = %v", err)
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for task start")
	}

	svc.mu.Lock()
	task := svc.tasks[taskKey(ownerID(identity), taskID)]
	precharged := util.ToInt(task[imageTaskBillingChargedAmountKey], 0)
	delete(task, imageTaskExternalChargedAmountKey)
	delete(task, imageTaskExternalChargedUnitKey)
	delete(task, imageTaskExternalUnitAmountKey)
	task["updated_at"] = util.NowLocal()
	_ = svc.saveLocked()
	svc.mu.Unlock()
	if precharged <= 0 {
		t.Fatalf("precharged amount = %d, want positive", precharged)
	}

	close(release)
	waitForTaskBillingConsumed(t, svc, identity, taskID, 929)

	wantSurcharge := imageTaskExternalRawAmount(
		imageTaskExternalBalanceAmount(0.11055, imageTaskAmountUnitAPIMartCost)-float64(precharged)/1000,
		imageTaskAmountUnitAPIMartCost,
	)
	if len(billing.reserveAmounts) != 2 || billing.reserveAmounts[1] < wantSurcharge-1e-9 || billing.reserveAmounts[1] > wantSurcharge+1e-9 {
		t.Fatalf("external reserve amounts = %#v, want second delta %.12f", billing.reserveAmounts, wantSurcharge)
	}
	if len(billing.commitAmounts) != 2 || billing.commitAmounts[1] < wantSurcharge-1e-9 || billing.commitAmounts[1] > wantSurcharge+1e-9 {
		t.Fatalf("external commit amounts = %#v, want second delta %.12f", billing.commitAmounts, wantSurcharge)
	}
	if wantSurcharge >= 0.11055 {
		t.Fatalf("test setup invalid: surcharge delta %.12f should be less than full cost", wantSurcharge)
	}
}

func TestImageTaskServiceExternalBillingCostOverrideDoesNotSurchargeWhenStoredPrechargeAmountsMissing(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	handler := func(ctx context.Context, identity Identity, payload map[string]any) (map[string]any, error) {
		close(started)
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return map[string]any{
			"external_billing_consumed_amount": 0.026,
			"external_billing_amount_unit":     imageTaskAmountUnitAPIMartCost,
			"billing_evidence":                 []map[string]any{imageBillingTestEvidence("official-lower", "0.26")},
			"data": []map[string]any{
				{"url": "https://example.test/image.png"},
			},
		}, nil
	}
	svc := newTestImageTaskService(t, handler, handler, handler, func() int { return 30 })
	billing := &recordingExternalTaskBilling{}
	svc.SetExternalBilling(billing)
	identity := Identity{ID: "sub2api:42", OwnerID: "sub2api:42", Role: AuthRoleUser, Provider: AuthProviderSub2API}
	taskID := "official-edit-cost-lower-legacy-precharge"

	_, err := svc.submit(context.Background(), identity, taskID, "edit", map[string]any{
		"prompt":        "edit",
		"model":         util.ImageModelGPTOfficial,
		"size":          "16:9",
		"quality":       "medium",
		"images":        []any{"image"},
		"output_format": "png",
		"base_url":      "https://base.test",
	})
	if err != nil {
		t.Fatalf("submit() error = %v", err)
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for task start")
	}

	svc.mu.Lock()
	task := svc.tasks[taskKey(ownerID(identity), taskID)]
	chargeKey := util.Clean(task[imageTaskBillingChargeKey])
	delete(task, imageTaskBillingChargedAmountKey)
	delete(task, imageTaskBillingUnitAmountKey)
	delete(task, imageTaskExternalChargedAmountKey)
	delete(task, imageTaskExternalChargedUnitKey)
	delete(task, imageTaskExternalUnitAmountKey)
	task["updated_at"] = util.NowLocal()
	_ = svc.saveLocked()
	svc.mu.Unlock()
	if chargeKey == "" {
		t.Fatal("test setup missing precharge key")
	}

	close(release)
	waitForTaskBillingConsumed(t, svc, identity, taskID, 219)

	if len(billing.reserveAmounts) != 1 || billing.reserveAmounts[0] != 0.219 {
		t.Fatalf("external reserve amounts = %#v, want only original precharge 0.219", billing.reserveAmounts)
	}
	if len(billing.commitAmounts) != 1 || billing.commitAmounts[0] != 0.219 {
		t.Fatalf("external commit amounts = %#v, want only original precharge commit 0.219", billing.commitAmounts)
	}
	wantRefund := 0.219 - imageTaskExternalBalanceAmount(0.026, imageTaskAmountUnitAPIMartCost)
	if billing.refundAmount < wantRefund-1e-9 || billing.refundAmount > wantRefund+1e-9 {
		t.Fatalf("external refund amount = %.12f, want %.12f", billing.refundAmount, wantRefund)
	}
	if !reflect.DeepEqual(billing.calls, []string{"reserve", "refund", "commit"}) {
		t.Fatalf("external billing calls = %#v, want reserve/refund/commit without surcharge", billing.calls)
	}
}

func TestImageTaskServiceExternalBillingUsesCreditsCostOverrideForOfficial2K(t *testing.T) {
	handler := func(context.Context, Identity, map[string]any) (map[string]any, error) {
		return map[string]any{
			"external_billing_consumed_amount": 0.086816,
			"external_billing_amount_unit":     imageTaskAmountUnitAPIMartCost,
			"billing_evidence":                 []map[string]any{imageBillingTestEvidence("official-2k", "0.86816")},
			"data": []map[string]any{
				{"url": "https://example.test/image.png"},
			},
		}, nil
	}
	svc := newTestImageTaskService(t, handler, handler, handler, func() int { return 30 })
	billing := &recordingExternalTaskBilling{}
	svc.SetExternalBilling(billing)
	identity := Identity{ID: "sub2api:42", OwnerID: "sub2api:42", Role: AuthRoleUser, Provider: AuthProviderSub2API}

	_, err := svc.submit(context.Background(), identity, "official-2k-credits-cost", "generate", map[string]any{
		"prompt":           "draw",
		"model":            util.ImageModelGPTOfficial,
		"size":             "auto",
		"image_resolution": "2k",
		"quality":          "auto",
		"output_format":    "png",
		"base_url":         "https://base.test",
	})
	if err != nil {
		t.Fatalf("submit() error = %v", err)
	}
	waitForTaskBillingConsumed(t, svc, identity, "official-2k-credits-cost", 730)

	if len(billing.reserveAmounts) != 2 || billing.reserveAmounts[0] != 0.721 || billing.reserveAmounts[1] < 0.000982 || billing.reserveAmounts[1] > 0.000983 {
		t.Fatalf("external reserve amounts = %#v, want [0.721 ~0.000983]", billing.reserveAmounts)
	}
	if len(billing.commitAmounts) != 2 || billing.commitAmounts[0] != 0.721 || billing.commitAmounts[1] < 0.000982 || billing.commitAmounts[1] > 0.000983 {
		t.Fatalf("external commit amounts = %#v, want [0.721 ~0.000983]", billing.commitAmounts)
	}
	got := svc.ListTasks(identity, []string{"official-2k-credits-cost"})
	item := got["items"].([]map[string]any)[0]
	if util.ToInt(item["billing_consumed_amount"], -1) != 730 {
		t.Fatalf("local consumed amount = %#v, want 730 in %#v", item["billing_consumed_amount"], item)
	}
}

func TestImageTaskServiceAutoImageModelUsesResolvedBridgeCostModel(t *testing.T) {
	handler := func(context.Context, Identity, map[string]any) (map[string]any, error) {
		return map[string]any{
			"model": util.ImageModelGPT,
			"data": []map[string]any{
				{"url": "https://example.test/image.png"},
			},
		}, nil
	}
	svc := newTestImageTaskService(t, handler, handler, handler, func() int { return 30 })
	billing := &recordingExternalTaskBilling{}
	svc.SetExternalBilling(billing)
	identity := Identity{ID: "sub2api:42", OwnerID: "sub2api:42", Role: AuthRoleUser, Provider: AuthProviderSub2API}

	_, err := svc.SubmitGeneration(context.Background(), identity, "auto-cost", "draw", util.ImageModelAuto, "1024x1024", "high", "https://base.test", 1, nil)
	if err != nil {
		t.Fatalf("SubmitGeneration() error = %v", err)
	}
	waitForTaskBillingConsumed(t, svc, identity, "auto-cost", 51)

	if len(billing.reserveAmounts) == 0 || billing.reserveAmounts[0] != 0.051 {
		t.Fatalf("external reserve amount = %#v, want 0.051", billing.reserveAmounts)
	}
	if billing.commitAmount != 0.051 {
		t.Fatalf("external commit amount = %.12f, want 0.051", billing.commitAmount)
	}
	if billing.reserveModel != util.ImageModelGPT || billing.commitModel != util.ImageModelGPT {
		t.Fatalf("external billing models reserve=%q commit=%q, want %q", billing.reserveModel, billing.commitModel, util.ImageModelGPT)
	}
	if billing.reserveUnit != "" || billing.commitUnit != "" {
		t.Fatalf("external amount units reserve=%q commit=%q, want empty", billing.reserveUnit, billing.commitUnit)
	}
	got := svc.ListTasks(identity, []string{"auto-cost"})
	item := got["items"].([]map[string]any)[0]
	if model := util.Clean(item["model"]); model != util.ImageModelGPT {
		t.Fatalf("stored model = %q, want %q", model, util.ImageModelGPT)
	}
	if util.ToInt(item["billing_consumed_amount"], -1) != 51 {
		t.Fatalf("local consumed amount = %#v, want 51 in %#v", item["billing_consumed_amount"], item)
	}
}

func TestImageTaskServiceRepairDiagnosticsRetriesPendingExternalBilling(t *testing.T) {
	handler := func(context.Context, Identity, map[string]any) (map[string]any, error) {
		return map[string]any{"data": []map[string]any{{"url": "https://example.test/image.png"}}}, nil
	}
	svc := newTestImageTaskService(t, handler, handler, handler, func() int { return 30 })
	billing := &recordingExternalTaskBilling{commitFailures: 1}
	svc.SetExternalBilling(billing)
	identity := Identity{ID: "sub2api:42", OwnerID: "sub2api:42", Role: AuthRoleUser, Provider: AuthProviderSub2API}

	_, err := svc.SubmitGeneration(context.Background(), identity, "pending-bridge-commit", "draw", util.ImageModelGPT, "1024x1024", "high", "https://base.test", 1, nil)
	if err != nil {
		t.Fatalf("SubmitGeneration() error = %v", err)
	}
	waitForTaskStatus(t, svc, identity, "pending-bridge-commit", TaskStatusSuccess)
	waitForExternalCommitAttempts(t, billing, 1)

	got := svc.ListTasks(identity, []string{"pending-bridge-commit"})
	item := got["items"].([]map[string]any)[0]
	if util.ToInt(item["billing_consumed_amount"], -1) != -1 || util.ToInt(item[imageTaskBillingChargedAmountKey], 0) != 51 {
		t.Fatalf("task should remain pending billing after failed commit: %#v", item)
	}
	summary := svc.DiagnosticsSummary()
	if summary.PendingBillingTasks != 1 || len(summary.SuspiciousTasks) != 1 || !summary.SuspiciousTasks[0].PendingBilling {
		t.Fatalf("diagnostics summary = %#v", summary)
	}

	result := svc.RepairDiagnostics(ImageTaskRepairOptions{})
	if result.RetriedBillingSettlements != 1 || result.SettledBillingSettlements != 1 || result.After.PendingBillingTasks != 0 {
		t.Fatalf("repair diagnostics result = %#v", result)
	}
	got = svc.ListTasks(identity, []string{"pending-bridge-commit"})
	item = got["items"].([]map[string]any)[0]
	if util.ToInt(item["billing_consumed_amount"], -1) != 51 {
		t.Fatalf("task should be settled after repair: %#v", item)
	}
	if !reflect.DeepEqual(billing.calls, []string{"reserve", "commit", "commit"}) {
		t.Fatalf("external billing calls = %#v", billing.calls)
	}
}

func TestImageTaskServiceDiagnosticsDetectsLegacyPendingBillingChargeKey(t *testing.T) {
	svc := newTestImageTaskService(t, failingImageTaskHandler, failingImageTaskHandler, failingImageTaskHandler, func() int { return 30 })
	billing := &recordingExternalTaskBilling{}
	svc.SetExternalBilling(billing)
	identity := Identity{ID: "sub2api:42", OwnerID: "sub2api:42", Role: AuthRoleUser, Provider: AuthProviderSub2API}
	taskID := "legacy-pending-bridge-commit"

	svc.mu.Lock()
	svc.tasks[taskKey(ownerID(identity), taskID)] = map[string]any{
		"id":                          taskID,
		"owner_id":                    ownerID(identity),
		"status":                      TaskStatusSuccess,
		"mode":                        "generate",
		"model":                       util.ImageModelGPT,
		"size":                        "1024x1024",
		"quality":                     "high",
		"count":                       1,
		"data":                        []map[string]any{{"url": "https://example.test/image.png"}},
		imageTaskBillingProviderKey:   AuthProviderSub2API,
		imageTaskBillingChargeKey:     imageTaskBillingChargeKeyFor(ownerID(identity), taskID, "precharge"),
		imageTaskBillingUnitAmountKey: 51,
		"created_at":                  util.NowLocal(),
		"updated_at":                  util.NowLocal(),
	}
	_ = svc.saveLocked()
	svc.mu.Unlock()

	summary := svc.DiagnosticsSummary()
	if summary.PendingBillingTasks != 1 {
		t.Fatalf("diagnostics summary = %#v", summary)
	}
	result := svc.RepairDiagnostics(ImageTaskRepairOptions{})
	if result.RetriedBillingSettlements != 1 || result.SettledBillingSettlements != 0 || billing.commitAmount != 0 {
		t.Fatalf("repair result = %#v billing=%#v", result, billing)
	}
	got := svc.ListTasks(identity, []string{taskID})
	item := got["items"].([]map[string]any)[0]
	if util.ToInt(item["billing_consumed_amount"], -1) != -1 {
		t.Fatalf("legacy task without historical precharge must remain pending: %#v", item)
	}
}

func TestImageTaskServiceRepairDiagnosticsCanTargetPendingBillingIDs(t *testing.T) {
	svc := newTestImageTaskService(t, failingImageTaskHandler, failingImageTaskHandler, failingImageTaskHandler, func() int { return 30 })
	billing := &recordingExternalTaskBilling{}
	svc.SetExternalBilling(billing)
	identity := Identity{ID: "sub2api:42", OwnerID: "sub2api:42", Role: AuthRoleUser, Provider: AuthProviderSub2API}

	for _, taskID := range []string{"target-pending", "other-pending"} {
		svc.mu.Lock()
		svc.tasks[taskKey(ownerID(identity), taskID)] = map[string]any{
			"id":                              taskID,
			"owner_id":                        ownerID(identity),
			"status":                          TaskStatusSuccess,
			"mode":                            "generate",
			"model":                           util.ImageModelGPT,
			"size":                            "1024x1024",
			"quality":                         "high",
			"count":                           1,
			"data":                            []map[string]any{{"url": "https://example.test/image.png"}},
			imageTaskBillingProviderKey:       AuthProviderSub2API,
			imageTaskBillingChargedAmountKey:  51,
			imageTaskBillingChargeKey:         imageTaskBillingChargeKeyFor(ownerID(identity), taskID, "precharge"),
			imageTaskBillingUnitAmountKey:     51,
			imageTaskExternalChargedAmountKey: 0.051,
			imageTaskExternalChargedUnitKey:   imageTaskExternalAmountUnitBalance,
			"created_at":                      util.NowLocal(),
			"updated_at":                      util.NowLocal(),
		}
		_ = svc.saveLocked()
		svc.mu.Unlock()
	}

	result := svc.RepairDiagnostics(ImageTaskRepairOptions{TaskIDs: []string{"target-pending"}})
	if result.RetriedBillingSettlements != 1 || result.SettledBillingSettlements != 1 || result.After.PendingBillingTasks != 1 {
		t.Fatalf("targeted repair result = %#v", result)
	}
	got := svc.ListTasks(identity, []string{"target-pending", "other-pending"})
	items := got["items"].([]map[string]any)
	for _, item := range items {
		switch item["id"] {
		case "target-pending":
			if util.ToInt(item["billing_consumed_amount"], -1) != 51 {
				t.Fatalf("target task should be settled: %#v", item)
			}
		case "other-pending":
			if util.ToInt(item["billing_consumed_amount"], -1) != -1 {
				t.Fatalf("other task should remain pending: %#v", item)
			}
		}
	}
}

func TestImageTaskServiceRejectsBlankPromptBeforeQueueing(t *testing.T) {
	svc := newTestImageTaskService(t, failingImageTaskHandler, failingImageTaskHandler, failingImageTaskHandler, func() int { return 30 })
	identity := Identity{ID: "alice", Name: "Alice", Role: "user"}

	for name, submit := range map[string]func() (map[string]any, error){
		"generation": func() (map[string]any, error) {
			return svc.SubmitGeneration(context.Background(), identity, "task-1", "  ", "gpt-image-2", "1024x1024", "high", "https://base.test", 1, nil)
		},
		"edit": func() (map[string]any, error) {
			return svc.SubmitEdit(context.Background(), identity, "task-2", "\t", "gpt-image-2", "1024x1024", "high", "https://base.test", []any{"image"}, 1, nil)
		},
		"chat": func() (map[string]any, error) {
			return svc.SubmitChat(context.Background(), identity, "task-3", " ", "auto", []map[string]any{{"role": "user", "content": "hello"}}, false)
		},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := submit(); err == nil || err.Error() != "prompt is required" {
				t.Fatalf("Submit() error = %v, want prompt is required", err)
			}
		})
	}

	got := svc.ListTasks(identity, nil)
	if len(got["items"].([]map[string]any)) != 0 {
		t.Fatalf("blank prompt should not queue tasks: %#v", got)
	}
}

func TestImageTaskServiceQueuesLocalPolicyKeywords(t *testing.T) {
	handler := func(_ context.Context, _ Identity, payload map[string]any) (map[string]any, error) {
		if payload["duration"] != nil {
			return map[string]any{"data": []map[string]any{{"video_url": "https://example.test/video.mp4"}}}, nil
		}
		return map[string]any{"data": []map[string]any{{"url": "https://example.test/image.png"}}}, nil
	}
	svc := newTestImageTaskService(t, handler, handler, handler, func() int { return 30 })
	svc.SetVideoHandler(handler)
	identity := Identity{ID: "alice", Name: "Alice", Role: "user"}
	const prompt = "premium cultural creative desktop ornament"

	tests := map[string]func() (map[string]any, error){
		"generation": func() (map[string]any, error) {
			return svc.SubmitGeneration(context.Background(), identity, "task-policy-generation", prompt, "gpt-image-2", "1024x1024", "high", "https://base.test", 1, nil)
		},
		"edit": func() (map[string]any, error) {
			return svc.SubmitEdit(context.Background(), identity, "task-policy-edit", prompt, "gpt-image-2", "1024x1024", "high", "https://base.test", []any{"image"}, 1, nil)
		},
		"chat": func() (map[string]any, error) {
			return svc.SubmitChat(context.Background(), identity, "task-policy-chat", prompt, "gpt-image-2", []map[string]any{{"role": "user", "content": prompt}}, true)
		},
		"video": func() (map[string]any, error) {
			return svc.SubmitVideo(context.Background(), identity, "task-policy-video", prompt, "seedance", nil, VideoGenerationOptions{})
		},
	}

	for name, submit := range tests {
		t.Run(name, func(t *testing.T) {
			task, err := submit()
			if err != nil {
				t.Fatalf("Submit() error = %v", err)
			}
			waitForTaskStatus(t, svc, identity, task["id"].(string), TaskStatusSuccess)
		})
	}
}

func TestImageTaskServiceAllowsTenQueuedOutputs(t *testing.T) {
	handlerCalls := make(chan map[string]any, 1)
	handler := func(ctx context.Context, identity Identity, payload map[string]any) (map[string]any, error) {
		handlerCalls <- payload
		count := imageTaskCount(payload)
		data := make([]map[string]any, 0, count)
		for index := 0; index < count; index++ {
			data = append(data, map[string]any{"url": "https://example.test/image.png"})
		}
		return map[string]any{"data": data}, nil
	}
	svc := newTestImageTaskService(t, handler, handler, handler, func() int { return 30 })
	identity := Identity{ID: "alice", Name: "Alice", Role: "user"}

	task, err := svc.SubmitGeneration(context.Background(), identity, "task-1", "draw", "gpt-image-2", "1024x1024", "high", "https://base.test", 10, nil)
	if err != nil {
		t.Fatalf("SubmitGeneration() error = %v", err)
	}
	statuses, ok := task["output_statuses"].([]string)
	if !ok || len(statuses) != 10 {
		t.Fatalf("initial output_statuses = %#v, want 10 queued statuses", task["output_statuses"])
	}
	select {
	case payload := <-handlerCalls:
		if got := imageTaskCount(payload); got != 10 {
			t.Fatalf("handler imageTaskCount = %d, want 10 in %#v", got, payload)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for handler payload")
	}
	waitForTaskStatus(t, svc, identity, "task-1", TaskStatusSuccess)
	got := svc.ListTasks(identity, []string{"task-1"})
	items := got["items"].([]map[string]any)
	if len(items) != 1 {
		t.Fatalf("ListTasks items = %#v, want one task", got)
	}
	if data := util.AsMapSlice(items[0]["data"]); len(data) != 10 {
		t.Fatalf("stored task data count = %d, want 10", len(data))
	}
}

func TestImageTaskServiceAllowsFifteenSeedreamOutputs(t *testing.T) {
	handlerCalls := make(chan map[string]any, 1)
	handler := func(ctx context.Context, identity Identity, payload map[string]any) (map[string]any, error) {
		handlerCalls <- payload
		count := imageTaskCount(payload)
		data := make([]map[string]any, 0, count)
		for index := 0; index < count; index++ {
			data = append(data, map[string]any{"url": "https://example.test/seedream.png"})
		}
		return map[string]any{"data": data}, nil
	}
	svc := newTestImageTaskService(t, handler, handler, handler, func() int { return 30 })
	identity := Identity{ID: "alice", Name: "Alice", Role: "user"}

	task, err := svc.SubmitGeneration(context.Background(), identity, "seedream-15", "draw", util.ImageModelSeedream50Lite, "1:1", "", "https://base.test", 15, nil)
	if err != nil {
		t.Fatalf("SubmitGeneration() error = %v", err)
	}
	if statuses := util.AsStringSlice(task["output_statuses"]); len(statuses) != 15 {
		t.Fatalf("initial output_statuses = %#v, want 15 queued statuses", task["output_statuses"])
	}
	select {
	case payload := <-handlerCalls:
		if got := imageTaskCount(payload); got != 15 {
			t.Fatalf("handler imageTaskCount = %d, want 15 in %#v", got, payload)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for handler payload")
	}
	waitForTaskStatus(t, svc, identity, "seedream-15", TaskStatusSuccess)
	items := svc.ListTasks(identity, []string{"seedream-15"})["items"].([]map[string]any)
	if len(items) != 1 || util.ToInt(items[0]["count"], 0) != 15 {
		t.Fatalf("listed Seedream task = %#v, want count 15", items)
	}
	if statuses := util.AsStringSlice(items[0]["output_statuses"]); len(statuses) != 15 {
		t.Fatalf("stored output_statuses = %#v, want 15 statuses", statuses)
	}
	if data := util.AsMapSlice(items[0]["data"]); len(data) != 15 {
		t.Fatalf("stored task data count = %d, want 15", len(data))
	}
}

func TestImageTaskServiceNormalizesPixelIconSizeAliases(t *testing.T) {
	handlerCalls := make(chan map[string]any, 1)
	handler := func(ctx context.Context, identity Identity, payload map[string]any) (map[string]any, error) {
		handlerCalls <- payload
		return map[string]any{"data": []map[string]any{{"url": "https://example.test/image.png"}}}, nil
	}
	svc := newTestImageTaskService(t, handler, handler, handler, func() int { return 30 })
	identity := Identity{ID: "alice", Name: "Alice", Role: "user"}

	task, err := svc.SubmitGeneration(context.Background(), identity, "pixel-icon", "draw", "gpt-image-2", "16:16", "high", "https://base.test", 1, nil)
	if err != nil {
		t.Fatalf("SubmitGeneration() error = %v", err)
	}
	if task["size"] != "16x16" {
		t.Fatalf("queued task size = %#v, want 16x16", task["size"])
	}
	select {
	case payload := <-handlerCalls:
		if payload["size"] != "16x16" {
			t.Fatalf("handler payload size = %#v, want 16x16 in %#v", payload["size"], payload)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for handler payload")
	}
	waitForTaskStatus(t, svc, identity, "pixel-icon", TaskStatusSuccess)
	got := svc.ListTasks(identity, []string{"pixel-icon"})
	item := got["items"].([]map[string]any)[0]
	if item["size"] != "16x16" {
		t.Fatalf("listed task size = %#v, want 16x16 in %#v", item["size"], item)
	}
}

func TestImageTaskServiceNormalizesRequestedPixelIconSizeAliases(t *testing.T) {
	handlerCalls := make(chan map[string]any, 1)
	handler := func(ctx context.Context, identity Identity, payload map[string]any) (map[string]any, error) {
		handlerCalls <- payload
		return map[string]any{"data": []map[string]any{{"url": "https://example.test/image.png"}}}, nil
	}
	svc := newTestImageTaskService(t, handler, handler, handler, func() int { return 30 })
	identity := Identity{ID: "alice", Name: "Alice", Role: "user"}

	metadata := map[string]any{"requested_size": "32:32"}
	if _, err := svc.SubmitGenerationWithMetadata(context.Background(), identity, "pixel-icon-requested", "draw", "gpt-image-2", "32:32", "high", "https://base.test", 1, nil, metadata); err != nil {
		t.Fatalf("SubmitGenerationWithMetadata() error = %v", err)
	}

	select {
	case payload := <-handlerCalls:
		if got := payload["size"]; got != "32x32" {
			t.Fatalf("payload size = %#v, want 32x32 in %#v", got, payload)
		}
		if got := payload["requested_size"]; got != "32x32" {
			t.Fatalf("payload requested_size = %#v, want 32x32 in %#v", got, payload)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for handler payload")
	}
	waitForTaskStatus(t, svc, identity, "pixel-icon-requested", TaskStatusSuccess)
}

func TestImageTaskServiceClampsQueuedOutputsToTen(t *testing.T) {
	handlerCalls := make(chan map[string]any, 1)
	handler := func(ctx context.Context, identity Identity, payload map[string]any) (map[string]any, error) {
		handlerCalls <- payload
		return map[string]any{"data": []map[string]any{{"url": "https://example.test/image.png"}}}, nil
	}
	svc := newTestImageTaskService(t, handler, handler, handler, func() int { return 30 })
	identity := Identity{ID: "alice", Name: "Alice", Role: "user"}

	task, err := svc.SubmitGeneration(context.Background(), identity, "task-1", "draw", "gpt-image-2", "1024x1024", "high", "https://base.test", 12, nil)
	if err != nil {
		t.Fatalf("SubmitGeneration() error = %v", err)
	}
	statuses, ok := task["output_statuses"].([]string)
	if !ok || len(statuses) != 10 {
		t.Fatalf("initial output_statuses = %#v, want 10 queued statuses", task["output_statuses"])
	}
	select {
	case payload := <-handlerCalls:
		if got := imageTaskCount(payload); got != 10 {
			t.Fatalf("handler imageTaskCount = %d, want 10 in %#v", got, payload)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for handler payload")
	}
}

func TestImageTaskServicePassesMessagesToHandler(t *testing.T) {
	handlerCalls := make(chan map[string]any, 1)
	handler := func(ctx context.Context, identity Identity, payload map[string]any) (map[string]any, error) {
		handlerCalls <- payload
		return map[string]any{"data": []map[string]any{{"url": "https://example.test/image.png"}}}, nil
	}
	svc := newTestImageTaskService(t, handler, handler, handler, func() int { return 30 })
	identity := Identity{ID: "alice", Name: "Alice", Role: "user"}
	messages := []any{
		map[string]any{"role": "user", "content": "你好，你是什么模型？"},
		map[string]any{"role": "assistant", "content": "我是 GPT-5 Mini。"},
		map[string]any{"role": "user", "content": "我之前说了什么？"},
	}

	if _, err := svc.SubmitGeneration(context.Background(), identity, "task-1", "我之前说了什么？", "auto", "", "high", "https://base.test", 1, messages); err != nil {
		t.Fatalf("SubmitGeneration() error = %v", err)
	}

	var payload map[string]any
	select {
	case payload = <-handlerCalls:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for handler payload")
	}
	if got := payload["messages"]; got == nil {
		t.Fatalf("payload messages missing: %#v", payload)
	}
	if got := payload["prompt"]; got != "我之前说了什么？" {
		t.Fatalf("payload prompt = %#v, want current prompt", got)
	}
	if got := payload["quality"]; got != "high" {
		t.Fatalf("payload quality = %#v, want high", got)
	}
	waitForTaskStatus(t, svc, identity, "task-1", TaskStatusSuccess)
}

func TestImageTaskServicePassesImageRequestMetadataToHandler(t *testing.T) {
	handlerCalls := make(chan map[string]any, 1)
	handler := func(ctx context.Context, identity Identity, payload map[string]any) (map[string]any, error) {
		handlerCalls <- payload
		return map[string]any{"data": []map[string]any{{"url": "https://example.test/image.png"}}}, nil
	}
	svc := newTestImageTaskService(t, handler, handler, handler, func() int { return 30 })
	identity := Identity{ID: "alice", Name: "Alice", Role: "user"}

	metadata := map[string]any{
		"image_resolution":         "2k",
		"requested_size":           "2048x2048",
		"frontend_conversation_id": "front-1",
		"fallback_reference_image": map[string]any{"path": "images/owner/result.png", "url": "", "b64_json": "abc", "outputFormat": "png"},
	}
	if _, err := svc.SubmitGenerationWithMetadata(context.Background(), identity, "task-1", "draw", "gpt-image-2", "2048x2048", "high", "https://base.test", 1, nil, metadata); err != nil {
		t.Fatalf("SubmitGenerationWithMetadata() error = %v", err)
	}

	select {
	case payload := <-handlerCalls:
		if got := payload["image_resolution"]; got != "2k" {
			t.Fatalf("payload image_resolution = %#v, want 2k in %#v", got, payload)
		}
		if got := payload["requested_size"]; got != "2048x2048" {
			t.Fatalf("payload requested_size = %#v, want 2048x2048 in %#v", got, payload)
		}
		if got := payload["frontend_conversation_id"]; got != "front-1" {
			t.Fatalf("payload frontend_conversation_id = %#v, want front-1 in %#v", got, payload)
		}
		fallback := util.StringMap(payload["fallback_reference_image"])
		if fallback["path"] != "images/owner/result.png" || fallback["b64_json"] != "abc" || fallback["outputFormat"] != "png" {
			t.Fatalf("payload fallback_reference_image = %#v", payload["fallback_reference_image"])
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for handler payload")
	}
	waitForTaskStatus(t, svc, identity, "task-1", TaskStatusSuccess)
}

func TestImageTaskServicePreservesProStudioMetadata(t *testing.T) {
	handlerCalls := make(chan map[string]any, 1)
	handler := func(ctx context.Context, identity Identity, payload map[string]any) (map[string]any, error) {
		handlerCalls <- payload
		return map[string]any{"data": []map[string]any{{"url": "https://example.test/pro.png"}}}, nil
	}
	svc := newTestImageTaskService(t, handler, handler, handler, func() int { return 30 })
	identity := Identity{ID: "alice", Name: "Alice", Role: "user"}
	compression := 72
	metadata := map[string]any{
		"professional_mode": true,
		"image_resolution":  "1k",
		"pro_studio": map[string]any{
			"enabled":      true,
			"mode":         "preset",
			"intent":       "product_main",
			"quality_tier": "production",
		},
		"official_settings": map[string]any{
			"model":              OfficialImageModel,
			"size":               "1:1",
			"resolution":         "1k",
			"quality":            "high",
			"output_format":      "webp",
			"output_compression": compression,
			"background":         "opaque",
			"moderation":         "low",
			"n":                  1,
		},
	}
	if _, err := svc.SubmitGenerationWithOptions(context.Background(), identity, "pro-task", "draw", OfficialImageModel, "1:1", "high", "https://base.test", 1, nil, metadata, ImageOutputOptions{Format: "webp", Compression: &compression}, ImageToolOptions{Background: "opaque", Moderation: "low"}); err != nil {
		t.Fatalf("SubmitGenerationWithOptions() error = %v", err)
	}

	select {
	case payload := <-handlerCalls:
		if payload["professional_mode"] != true || payload["image_resolution"] != "1k" || payload["output_compression"] != 72 {
			t.Fatalf("pro studio handler payload = %#v", payload)
		}
		settings := util.StringMap(payload["official_settings"])
		if settings["resolution"] != "1k" || settings["output_format"] != "webp" {
			t.Fatalf("handler official_settings = %#v", settings)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for handler payload")
	}
	waitForTaskStatus(t, svc, identity, "pro-task", TaskStatusSuccess)
	got := svc.ListTasks(identity, []string{"pro-task"})
	items := got["items"].([]map[string]any)
	if len(items) != 1 {
		t.Fatalf("ListTasks() = %#v", got)
	}
	item := items[0]
	if item["professional_mode"] != true || item["image_resolution"] != "1k" || item["output_compression"] != 72 {
		t.Fatalf("pro studio public task = %#v", item)
	}
	settings := util.StringMap(item["official_settings"])
	if settings["resolution"] != "1k" || settings["output_format"] != "webp" {
		t.Fatalf("public official_settings = %#v", settings)
	}
}

func TestGPTImage25TaskParameters(t *testing.T) {
	for _, model := range []string{util.ImageModelGPT25Flare, util.ImageModelGPT25Sunburst} {
		if normalizedImageTaskCountForModel(model, 10) != 4 {
			t.Fatal("count limit")
		}
		payload := map[string]any{"model": model}
		compression := 0
		mergeImageTaskMetadata(payload, map[string]any{"image_resolution": "1k"})
		mergeImageOutputOptions(payload, ImageOutputOptions{Format: "webp", Compression: &compression})
		if payload["image_resolution"] != "1k" || payload["output_compression"] != 0 {
			t.Fatalf("payload %#v", payload)
		}
		if publicTask(payload)["output_compression"] != 0 {
			t.Fatal("public task lost compression")
		}
	}
	if imageTaskSupportsOutputCompression(util.ImageModelGPT, "webp", false) {
		t.Fatal("old model semantics changed")
	}
}

func TestImageTaskServicePassesVideoOptionsToHandler(t *testing.T) {
	handlerCalls := make(chan map[string]any, 1)
	videoHandler := func(ctx context.Context, identity Identity, payload map[string]any) (map[string]any, error) {
		handlerCalls <- payload
		return map[string]any{"data": []map[string]any{{"video_url": "https://example.test/video.mp4"}}}, nil
	}
	svc := newTestImageTaskService(t, failingImageTaskHandler, failingImageTaskHandler, failingImageTaskHandler, func() int { return 30 })
	svc.SetVideoHandler(videoHandler)
	identity := Identity{ID: "alice", Name: "Alice", Role: "user"}

	if _, err := svc.SubmitVideo(context.Background(), identity, "video-task", "make video", "doubao-seedance-2-5-260628", nil, VideoGenerationOptions{Duration: -1, AspectRatio: "adaptive", Resolution: "720p", EnhancePrompt: true, GenerateAudio: true, OutputFormat: "mov"}); err != nil {
		t.Fatalf("SubmitVideo() error = %v", err)
	}

	select {
	case payload := <-handlerCalls:
		for key, want := range map[string]any{"client_task_id": "video-task", "duration": -1, "aspect_ratio": "adaptive", "resolution": "720p", "enhance_prompt": true, "generate_audio": true, "output_format": "mov"} {
			if got := payload[key]; got != want {
				t.Fatalf("payload[%s] = %#v, want %#v in %#v", key, got, want, payload)
			}
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for video handler payload")
	}
	waitForTaskStatus(t, svc, identity, "video-task", TaskStatusSuccess)
	got := svc.ListTasks(identity, []string{"video-task"})
	items := got["items"].([]map[string]any)
	if len(items) != 1 || items[0]["mode"] != "video" {
		t.Fatalf("video task item = %#v", items)
	}
	statuses := util.AsStringSlice(items[0]["output_statuses"])
	if len(statuses) != 1 || statuses[0] != TaskStatusSuccess {
		t.Fatalf("video output_statuses = %#v", statuses)
	}
}

func TestImageTaskBillingUnitAmountResolutionOverridesRequestedSize(t *testing.T) {
	got := imageTaskBillingUnitAmount(map[string]any{
		"model":            util.ImageModelGPT,
		"requested_size":   "16:9",
		"image_resolution": "4k",
		"quality":          "high",
	})
	if got != 152 {
		t.Fatalf("imageTaskBillingUnitAmount() = %d, want 152", got)
	}
}

func TestImageTaskBillingUnitAmountOfficialResolutionAutoUsesMediumTier(t *testing.T) {
	got := imageTaskBillingUnitAmount(map[string]any{
		"model":            util.ImageModelGPTOfficial,
		"requested_size":   "16:9",
		"image_resolution": "2k",
		"quality":          "auto",
	})
	if got != 721 {
		t.Fatalf("imageTaskBillingUnitAmount() = %d, want 721", got)
	}
}

func TestImageTaskServicePassesImageToolOptionsToHandler(t *testing.T) {
	handlerCalls := make(chan map[string]any, 1)
	handler := func(ctx context.Context, identity Identity, payload map[string]any) (map[string]any, error) {
		handlerCalls <- payload
		return map[string]any{"data": []map[string]any{{"url": "https://example.test/image.png"}}}, nil
	}
	svc := newTestImageTaskService(t, handler, handler, handler, func() int { return 30 })
	identity := Identity{ID: "alice", Name: "Alice", Role: "user"}
	partialImages := 2

	if _, err := svc.SubmitGenerationWithOptions(context.Background(), identity, "task-1", "draw", "gpt-image-2", "16:9", "high", "https://base.test", 1, nil, nil, ImageOutputOptions{Format: "webp"}, ImageToolOptions{Background: "transparent", Moderation: "auto", Style: "vivid", PartialImages: &partialImages}); err != nil {
		t.Fatalf("SubmitGenerationWithOptions() error = %v", err)
	}

	select {
	case payload := <-handlerCalls:
		for key, want := range map[string]any{"background": "transparent", "moderation": "auto", "style": "vivid", "partial_images": 2, "output_format": "webp"} {
			if got := payload[key]; got != want {
				t.Fatalf("payload[%s] = %#v, want %#v in %#v", key, got, want, payload)
			}
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for handler payload")
	}
	waitForTaskStatus(t, svc, identity, "task-1", TaskStatusSuccess)
}

func TestImageTaskServiceSubmitsChatTasks(t *testing.T) {
	handlerCalls := make(chan map[string]any, 1)
	imageHandler := func(ctx context.Context, identity Identity, payload map[string]any) (map[string]any, error) {
		return map[string]any{"data": []map[string]any{{"url": "https://example.test/image.png"}}}, nil
	}
	chatHandler := func(ctx context.Context, identity Identity, payload map[string]any) (map[string]any, error) {
		handlerCalls <- payload
		return map[string]any{"output_type": "text", "data": []map[string]any{{"text_response": "chat response"}}, "usage": map[string]any{"input_tokens": 4, "output_tokens": 6, "total_tokens": 10}}, nil
	}
	svc := newTestImageTaskService(t, imageHandler, imageHandler, chatHandler, func() int { return 30 })
	identity := Identity{ID: "alice", Name: "Alice", Role: "user"}
	messages := []map[string]any{{"role": "user", "content": "hello"}}

	if _, err := svc.SubmitChat(context.Background(), identity, "chat-1", "hello", "auto", messages, false); err != nil {
		t.Fatalf("SubmitChat() error = %v", err)
	}
	waitForTaskStatus(t, svc, identity, "chat-1", TaskStatusSuccess)
	got := svc.ListTasks(identity, []string{"chat-1"})
	item := got["items"].([]map[string]any)[0]
	if item["mode"] != "chat" {
		t.Fatalf("mode = %#v, want chat in %#v", item["mode"], item)
	}
	if item["output_type"] != "text" {
		t.Fatalf("output_type = %#v, want text in %#v", item["output_type"], item)
	}
	data := item["data"].([]map[string]any)
	if len(data) != 1 || data[0]["text_response"] != "chat response" {
		t.Fatalf("text response data = %#v", data)
	}
	usage := util.StringMap(item["usage"])
	if util.ToInt(usage["total_tokens"], 0) != 10 {
		t.Fatalf("usage = %#v, want total_tokens 10 in %#v", usage, item)
	}
	select {
	case payload := <-handlerCalls:
		if got := payload["messages"]; got == nil {
			t.Fatalf("chat payload messages missing: %#v", payload)
		}
	default:
		t.Fatal("chat handler was not called")
	}
}

func TestImageTaskServiceDoesNotLimitGlobalImageSlots(t *testing.T) {
	started := make(chan string, 2)
	release := make(chan struct{})
	handler := func(ctx context.Context, identity Identity, payload map[string]any) (map[string]any, error) {
		started <- payload["prompt"].(string)
		<-release
		return map[string]any{"data": []map[string]any{{"url": "https://example.test/image.png"}}}, nil
	}
	svc := newTestImageTaskService(t, handler, handler, handler, func() int { return 30 })
	identity := Identity{ID: "alice", Name: "Alice", Role: "user"}

	if _, err := svc.SubmitGeneration(context.Background(), identity, "task-1", "first", "gpt-image-2", "1024x1024", "high", "https://base.test", 4, nil); err != nil {
		t.Fatalf("SubmitGeneration(first) error = %v", err)
	}
	if got := waitForStartedTask(t, started); got != "first" {
		t.Fatalf("started task = %q, want first", got)
	}
	if _, err := svc.SubmitGeneration(context.Background(), identity, "task-2", "second", "gpt-image-2", "1024x1024", "high", "https://base.test", 4, nil); err != nil {
		t.Fatalf("SubmitGeneration(second) error = %v", err)
	}
	if got := waitForStartedTask(t, started); got != "second" {
		t.Fatalf("second task should not wait for global image slots, started = %q", got)
	}
	close(release)
	waitForTaskStatus(t, svc, identity, "task-1", TaskStatusSuccess)
	waitForTaskStatus(t, svc, identity, "task-2", TaskStatusSuccess)
}

func TestImageTaskServicePublishesPartialImageDataWhileRunning(t *testing.T) {
	partialPublished := make(chan struct{})
	release := make(chan struct{})
	handler := func(ctx context.Context, identity Identity, payload map[string]any) (map[string]any, error) {
		callback, ok := payload[imageOutputCallbackPayloadKey].(func([]map[string]any))
		if !ok {
			return nil, errors.New("image output callback missing")
		}
		callback([]map[string]any{
			{},
			{"url": "https://example.test/second.png"},
		})
		close(partialPublished)
		<-release
		return map[string]any{"data": []map[string]any{
			{"url": "https://example.test/first.png"},
			{"url": "https://example.test/second.png"},
		}}, nil
	}
	svc := newTestImageTaskService(t, handler, handler, handler, func() int { return 30 })
	identity := Identity{ID: "alice", Name: "Alice", Role: AuthRoleUser}

	if _, err := svc.SubmitGeneration(context.Background(), identity, "task-1", "draw", "gpt-image-2", "1024x1024", "high", "https://base.test", 2, nil); err != nil {
		t.Fatalf("SubmitGeneration() error = %v", err)
	}
	select {
	case <-partialPublished:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for partial task data")
	}
	waitForTaskData(t, svc, identity, "task-1", func(data []map[string]any) bool {
		return len(data) == 2 && len(data[0]) == 0 && data[1]["url"] == "https://example.test/second.png"
	})
	close(release)
	waitForTaskStatus(t, svc, identity, "task-1", TaskStatusSuccess)
}

func TestImageTaskServiceLimitsUserDefaultConcurrentCreationUnits(t *testing.T) {
	startedImages := make(chan int, 3)
	release := make(chan struct{})
	var mu sync.Mutex
	activeImages := 0
	maxActiveImages := 0
	imageHandler := func(ctx context.Context, identity Identity, payload map[string]any) (map[string]any, error) {
		acquire, ok := payload["image_output_slot_acquirer"].(func(context.Context, int) (func(), error))
		if !ok {
			return nil, errors.New("image output slot acquirer missing")
		}
		count := imageTaskCount(payload)
		errCh := make(chan error, count)
		var wg sync.WaitGroup
		for index := 1; index <= count; index++ {
			wg.Add(1)
			go func(index int) {
				defer wg.Done()
				releaseSlot, err := acquire(ctx, index)
				if err != nil {
					errCh <- err
					return
				}
				defer releaseSlot()
				mu.Lock()
				activeImages++
				if activeImages > maxActiveImages {
					maxActiveImages = activeImages
				}
				mu.Unlock()
				startedImages <- index
				select {
				case <-release:
				case <-ctx.Done():
					errCh <- ctx.Err()
				}
				mu.Lock()
				activeImages--
				mu.Unlock()
			}(index)
		}
		wg.Wait()
		close(errCh)
		for err := range errCh {
			if err != nil {
				return nil, err
			}
		}
		data := make([]map[string]any, 0, count)
		for index := 1; index <= count; index++ {
			data = append(data, map[string]any{"url": "https://example.test/image.png"})
		}
		return map[string]any{"data": data}, nil
	}
	chatHandler := func(context.Context, Identity, map[string]any) (map[string]any, error) {
		return map[string]any{"output_type": "text", "data": []map[string]any{{"text_response": "chat response"}}}, nil
	}
	svc := newTestImageTaskService(t, imageHandler, imageHandler, chatHandler, func() int { return 30 }, func() int { return 2 })
	alice := Identity{ID: "alice", Name: "Alice", Role: AuthRoleUser}

	if _, err := svc.SubmitGeneration(context.Background(), alice, "task-1", "draw", "gpt-image-2", "1024x1024", "high", "https://base.test", 3, nil); err != nil {
		t.Fatalf("SubmitGeneration() error = %v", err)
	}
	seen := map[int]bool{}
	seen[waitForStartedImageIndex(t, startedImages)] = true
	seen[waitForStartedImageIndex(t, startedImages)] = true
	if len(seen) != 2 {
		t.Fatalf("started image indexes = %#v, want two distinct images", seen)
	}
	select {
	case index := <-startedImages:
		t.Fatalf("third image output started before a user slot was released: %d", index)
	case <-time.After(120 * time.Millisecond):
	}
	mu.Lock()
	gotMaxActive := maxActiveImages
	mu.Unlock()
	if gotMaxActive != 2 {
		t.Fatalf("max active image outputs = %d, want 2", gotMaxActive)
	}
	waitForTaskStatus(t, svc, alice, "task-1", TaskStatusRunning)
	waitForTaskOutputStatusCounts(t, svc, alice, "task-1", map[string]int{"running": 2, "queued": 1})
	close(release)
	seen[waitForStartedImageIndex(t, startedImages)] = true
	waitForTaskStatus(t, svc, alice, "task-1", TaskStatusSuccess)
	if len(seen) != 3 {
		t.Fatalf("started image indexes after release = %#v, want three images", seen)
	}
	started := make(chan string, 3)
	releaseImage := make(chan struct{})
	releaseChat := make(chan struct{})
	imageHandler = func(ctx context.Context, identity Identity, payload map[string]any) (map[string]any, error) {
		acquire, ok := payload["image_output_slot_acquirer"].(func(context.Context, int) (func(), error))
		if !ok {
			return nil, errors.New("image output slot acquirer missing")
		}
		count := imageTaskCount(payload)
		errCh := make(chan error, count)
		var wg sync.WaitGroup
		for index := 1; index <= count; index++ {
			wg.Add(1)
			go func(index int) {
				defer wg.Done()
				releaseSlot, err := acquire(ctx, index)
				if err != nil {
					errCh <- err
					return
				}
				defer releaseSlot()
				started <- "image"
				select {
				case <-releaseImage:
				case <-ctx.Done():
					errCh <- ctx.Err()
				}
			}(index)
		}
		wg.Wait()
		close(errCh)
		for err := range errCh {
			if err != nil {
				return nil, err
			}
		}
		return map[string]any{"data": []map[string]any{{"url": "https://example.test/first.png"}, {"url": "https://example.test/second.png"}}}, nil
	}
	chatHandler = func(ctx context.Context, identity Identity, payload map[string]any) (map[string]any, error) {
		started <- "chat"
		select {
		case <-releaseChat:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return map[string]any{"output_type": "text", "data": []map[string]any{{"text_response": "chat response"}}}, nil
	}
	svc = newTestImageTaskService(t, imageHandler, imageHandler, chatHandler, func() int { return 30 }, func() int { return 2 })
	messages := []map[string]any{{"role": "user", "content": "hello"}}

	if _, err := svc.SubmitEdit(context.Background(), alice, "edit-1", "edit", "gpt-image-2", "1024x1024", "high", "https://base.test", []any{"image"}, 2, nil); err != nil {
		t.Fatalf("SubmitEdit(edit-1) error = %v", err)
	}
	if got := waitForStartedTask(t, started); got != "image" {
		t.Fatalf("started task = %q, want image", got)
	}
	if got := waitForStartedTask(t, started); got != "image" {
		t.Fatalf("started task = %q, want image", got)
	}
	if _, err := svc.SubmitChat(context.Background(), alice, "chat-1", "hello", "auto", messages, false); err != nil {
		t.Fatalf("SubmitChat(chat-1) error = %v", err)
	}
	waitForTaskStatus(t, svc, alice, "chat-1", TaskStatusQueued)
	select {
	case item := <-started:
		t.Fatalf("chat task started before an image slot was released: %s", item)
	case <-time.After(120 * time.Millisecond):
	}
	close(releaseImage)
	if got := waitForStartedTask(t, started); got != "chat" {
		t.Fatalf("started task = %q, want chat", got)
	}
	waitForTaskStatus(t, svc, alice, "chat-1", TaskStatusRunning)
	close(releaseChat)
	waitForTaskStatus(t, svc, alice, "edit-1", TaskStatusSuccess)
	waitForTaskStatus(t, svc, alice, "chat-1", TaskStatusSuccess)
}

func TestImageTaskServicePassesUserConcurrentLimitAsOutputBatchLimit(t *testing.T) {
	gotLimit := make(chan int, 1)
	handler := func(ctx context.Context, identity Identity, payload map[string]any) (map[string]any, error) {
		gotLimit <- ImageOutputBatchLimit(payload)
		return map[string]any{"data": []map[string]any{{"url": "https://example.test/image.png"}}}, nil
	}
	svc := newTestImageTaskService(t, handler, handler, handler, func() int { return 30 }, func() int { return 2 })
	alice := Identity{ID: "alice", Name: "Alice", Role: AuthRoleUser}
	if _, err := svc.SubmitGeneration(context.Background(), alice, "task-1", "draw", "gpt-image-2-official", "1024x1024", "high", "https://base.test", 1, nil); err != nil {
		t.Fatalf("SubmitGeneration() error = %v", err)
	}
	select {
	case limit := <-gotLimit:
		if limit != 2 {
			t.Fatalf("ImageOutputBatchLimit() = %d, want 2", limit)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for image handler")
	}
	waitForTaskStatus(t, svc, alice, "task-1", TaskStatusSuccess)
}

func TestImageTaskServiceBatchedHandlerRespectsUserConcurrentLimit(t *testing.T) {
	var mu sync.Mutex
	active := 0
	maxActive := 0
	var acquired []int
	handler := func(ctx context.Context, identity Identity, payload map[string]any) (map[string]any, error) {
		acquire, ok := payload["image_output_slot_acquirer"].(func(context.Context, int) (func(), error))
		if !ok {
			return nil, errors.New("image output slot acquirer missing")
		}
		count := imageTaskCount(payload)
		batchLimit := ImageOutputBatchLimit(payload)
		if batchLimit < 1 {
			batchLimit = count
		}
		data := make([]map[string]any, 0, count)
		for start := 1; start <= count; start += batchLimit {
			end := start + batchLimit - 1
			if end > count {
				end = count
			}
			releases := make([]func(), 0, end-start+1)
			for index := start; index <= end; index++ {
				release, err := acquire(ctx, index)
				if err != nil {
					for releaseIndex := len(releases) - 1; releaseIndex >= 0; releaseIndex-- {
						releases[releaseIndex]()
					}
					return nil, err
				}
				releases = append(releases, release)
				mu.Lock()
				active++
				if active > maxActive {
					maxActive = active
				}
				acquired = append(acquired, index)
				mu.Unlock()
			}
			for index := start; index <= end; index++ {
				data = append(data, map[string]any{"url": "https://example.test/image.png"})
			}
			mu.Lock()
			active -= len(releases)
			mu.Unlock()
			for releaseIndex := len(releases) - 1; releaseIndex >= 0; releaseIndex-- {
				releases[releaseIndex]()
			}
		}
		return map[string]any{"data": data}, nil
	}
	svc := newTestImageTaskService(t, handler, handler, handler, func() int { return 30 }, func() int { return 2 })
	alice := Identity{ID: "alice", Name: "Alice", Role: AuthRoleUser}

	if _, err := svc.SubmitGeneration(context.Background(), alice, "task-batched", "draw", "gpt-image-2", "1024x1024", "high", "https://base.test", 5, nil); err != nil {
		t.Fatalf("SubmitGeneration() error = %v", err)
	}
	waitForTaskStatus(t, svc, alice, "task-batched", TaskStatusSuccess)
	mu.Lock()
	gotMaxActive := maxActive
	gotAcquired := append([]int(nil), acquired...)
	mu.Unlock()
	if gotMaxActive != 2 {
		t.Fatalf("max active outputs = %d, want 2", gotMaxActive)
	}
	if len(gotAcquired) != 5 {
		t.Fatalf("acquired slots = %#v, want five slots", gotAcquired)
	}
	for index, got := range gotAcquired {
		if got != index+1 {
			t.Fatalf("acquired slots = %#v, want sequential indexes 1..5", gotAcquired)
		}
	}
	item, ok := svc.GetTask(alice, "task-batched")
	if !ok {
		t.Fatal("task-batched not found")
	}
	if data := util.AsMapSlice(item["data"]); len(data) != 5 {
		t.Fatalf("data len = %d, want 5: %#v", len(data), data)
	}
}

func TestImageTaskServiceCancelQueuedTaskWaitingForCreationUnit(t *testing.T) {
	enteredQueued := make(chan struct{})
	queuedStarted := make(chan struct{}, 1)
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var queuedOnce sync.Once
	var firstOnce sync.Once
	handler := func(ctx context.Context, identity Identity, payload map[string]any) (map[string]any, error) {
		acquire, ok := payload["image_output_slot_acquirer"].(func(context.Context, int) (func(), error))
		if !ok {
			return nil, errors.New("image output slot acquirer missing")
		}
		prompt := util.Clean(payload["prompt"])
		if prompt == "queued" {
			queuedOnce.Do(func() { close(enteredQueued) })
		}
		releaseSlot, err := acquire(ctx, 1)
		if err != nil {
			return nil, err
		}
		defer releaseSlot()
		if prompt == "queued" {
			queuedStarted <- struct{}{}
			return map[string]any{"data": []map[string]any{{"url": "https://example.test/queued.png"}}}, nil
		}
		firstOnce.Do(func() { close(firstStarted) })
		select {
		case <-releaseFirst:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return map[string]any{"data": []map[string]any{{"url": "https://example.test/first.png"}}}, nil
	}
	svc := newTestImageTaskService(t, handler, handler, handler, func() int { return 30 }, func() int { return 1 })
	alice := Identity{ID: "alice", Name: "Alice", Role: AuthRoleUser}

	if _, err := svc.SubmitGeneration(context.Background(), alice, "task-1", "first", "gpt-image-2", "1024x1024", "high", "https://base.test", 1, nil); err != nil {
		t.Fatalf("SubmitGeneration(task-1) error = %v", err)
	}
	select {
	case <-firstStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for first image output to hold creation unit")
	}
	if _, err := svc.SubmitGeneration(context.Background(), alice, "task-2", "queued", "gpt-image-2", "1024x1024", "high", "https://base.test", 1, nil); err != nil {
		t.Fatalf("SubmitGeneration(task-2) error = %v", err)
	}
	select {
	case <-enteredQueued:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for second task to wait for creation unit")
	}

	cancelled, err := svc.CancelTask(alice, "task-2")
	if err != nil {
		t.Fatalf("CancelTask(task-2) error = %v", err)
	}
	if cancelled["status"] != TaskStatusCancelled {
		t.Fatalf("cancelled task status = %#v", cancelled)
	}
	waitForTaskStatus(t, svc, alice, "task-2", TaskStatusCancelled)
	got := svc.ListTasks(alice, []string{"task-2"})
	item := got["items"].([]map[string]any)[0]
	statuses := util.AsStringSlice(item["output_statuses"])
	if len(statuses) != 1 || statuses[0] != TaskStatusCancelled {
		t.Fatalf("cancelled queued output_statuses = %#v, want cancelled", statuses)
	}
	close(releaseFirst)
	waitForTaskStatus(t, svc, alice, "task-1", TaskStatusSuccess)
	select {
	case <-queuedStarted:
		t.Fatal("cancelled queued task acquired a creation unit after the first task finished")
	case <-time.After(150 * time.Millisecond):
	}
}

func TestImageTaskServiceLimitsUserDefaultRPM(t *testing.T) {
	handler := func(ctx context.Context, identity Identity, payload map[string]any) (map[string]any, error) {
		return map[string]any{"data": []map[string]any{{"url": "https://example.test/image.png"}}}, nil
	}
	svc := newTestImageTaskService(t, handler, handler, handler, func() int { return 30 }, nil, func() int { return 1 })
	user := Identity{ID: "alice", Name: "Alice", Role: AuthRoleUser}
	admin := Identity{ID: "admin", Name: "Admin", Role: AuthRoleAdmin}

	if _, err := svc.SubmitGeneration(context.Background(), user, "task-1", "first", "gpt-image-2", "1024x1024", "high", "https://base.test", 1, nil); err != nil {
		t.Fatalf("SubmitGeneration(first) error = %v", err)
	}
	waitForTaskStatus(t, svc, user, "task-1", TaskStatusSuccess)
	if _, err := svc.SubmitGeneration(context.Background(), user, "task-2", "second", "gpt-image-2", "1024x1024", "high", "https://base.test", 1, nil); err == nil {
		t.Fatal("SubmitGeneration(second) error = nil, want RPM limit")
	} else {
		var limitErr ImageTaskLimitError
		if !errors.As(err, &limitErr) {
			t.Fatalf("SubmitGeneration(second) error = %T %v, want ImageTaskLimitError", err, err)
		}
	}
	if _, err := svc.SubmitGeneration(context.Background(), admin, "task-1", "admin first", "gpt-image-2", "1024x1024", "high", "https://base.test", 1, nil); err != nil {
		t.Fatalf("admin should bypass user RPM limit: %v", err)
	}
	if _, err := svc.SubmitGeneration(context.Background(), admin, "task-2", "admin second", "gpt-image-2", "1024x1024", "high", "https://base.test", 1, nil); err != nil {
		t.Fatalf("admin should bypass user RPM limit on second request: %v", err)
	}
	waitForTaskStatus(t, svc, admin, "task-1", TaskStatusSuccess)
	waitForTaskStatus(t, svc, admin, "task-2", TaskStatusSuccess)
}

func TestImageTaskServiceCancelsRunningTask(t *testing.T) {
	started := make(chan struct{})
	handlerDone := make(chan error, 1)
	handler := func(ctx context.Context, identity Identity, payload map[string]any) (map[string]any, error) {
		close(started)
		<-ctx.Done()
		handlerDone <- ctx.Err()
		return nil, ctx.Err()
	}
	svc := newTestImageTaskService(t, handler, handler, handler, func() int { return 30 })
	identity := Identity{ID: "alice", Name: "Alice", Role: "user"}

	if _, err := svc.SubmitGeneration(context.Background(), identity, "task-1", "draw", "gpt-image-2", "1024x1024", "high", "https://base.test", 1, nil); err != nil {
		t.Fatalf("SubmitGeneration() error = %v", err)
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for task handler to start")
	}

	cancelled, err := svc.CancelTask(identity, "task-1")
	if err != nil {
		t.Fatalf("CancelTask() error = %v", err)
	}
	if cancelled["status"] != TaskStatusCancelled {
		t.Fatalf("cancelled task status = %#v", cancelled)
	}
	select {
	case err := <-handlerDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("handler ctx err = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("task handler did not observe cancellation")
	}
	waitForTaskStatus(t, svc, identity, "task-1", TaskStatusCancelled)
	got := svc.ListTasks(identity, []string{"task-1"})
	item := got["items"].([]map[string]any)[0]
	statuses := util.AsStringSlice(item["output_statuses"])
	if len(statuses) != 1 || statuses[0] != TaskStatusCancelled {
		t.Fatalf("cancelled output_statuses = %#v, want cancelled", statuses)
	}
}

func TestImageTaskServicePreservesPartialDataOnFailure(t *testing.T) {
	handler := func(ctx context.Context, identity Identity, payload map[string]any) (map[string]any, error) {
		return map[string]any{"data": []map[string]any{{"url": "https://example.test/first.png"}}}, errors.New("second image failed")
	}
	svc := newTestImageTaskService(t, handler, handler, handler, func() int { return 30 })
	identity := Identity{ID: "alice", Name: "Alice", Role: "user"}

	if _, err := svc.SubmitGeneration(context.Background(), identity, "task-1", "draw", "gpt-image-2", "1024x1024", "high", "https://base.test", 2, nil); err != nil {
		t.Fatalf("SubmitGeneration() error = %v", err)
	}
	waitForTaskStatus(t, svc, identity, "task-1", TaskStatusError)
	got := svc.ListTasks(identity, []string{"task-1"})
	item := got["items"].([]map[string]any)[0]
	data := item["data"].([]map[string]any)
	if len(data) != 1 || data[0]["url"] != "https://example.test/first.png" {
		t.Fatalf("partial data was not preserved: %#v", item)
	}
	if item["error"] != "second image failed" {
		t.Fatalf("partial failure error = %#v", item)
	}
	statuses := util.AsStringSlice(item["output_statuses"])
	if len(statuses) != 2 || statuses[0] != "success" || statuses[1] != "error" {
		t.Fatalf("output_statuses = %#v, want partial success and failed remainder", statuses)
	}
}

func TestImageTaskServiceBillingSuccessFailureCancelAndTextOutput(t *testing.T) {
	operator := Identity{ID: "admin", Name: "Admin", Role: AuthRoleAdmin}
	user := Identity{ID: "alice", Name: "Alice", Role: AuthRoleUser}
	newBilling := func(t *testing.T, defaults testBillingDefaults) *BillingService {
		t.Helper()
		billing := newTestBillingService(t, defaults)
		billing.InitializeUserDefaults("alice")
		return billing
	}

	t.Run("partial success consumes actual outputs", func(t *testing.T) {
		svc := newTestImageTaskService(t,
			func(context.Context, Identity, map[string]any) (map[string]any, error) {
				return map[string]any{"data": []map[string]any{
					{"url": "https://example.test/first.png"},
					{"url": "https://example.test/second.png"},
				}}, nil
			},
			failingImageTaskHandler,
			failingImageTaskHandler,
			func() int { return 30 },
		)
		billing := newBilling(t, testBillingDefaults{standardBalance: 400})
		svc.SetBillingService(billing)
		if _, err := svc.SubmitGeneration(context.Background(), user, "success", "draw", "gpt-image-2", "1024x1024", "high", "https://base.test", 4, nil); err != nil {
			t.Fatalf("SubmitGeneration() error = %v", err)
		}
		waitForTaskStatus(t, svc, user, "success", TaskStatusSuccess)
		got := svc.ListTasks(user, []string{"success"})
		item := got["items"].([]map[string]any)[0]
		if util.ToInt(item["billing_consumed_amount"], -1) != 102 {
			t.Fatalf("task billing = %#v", item)
		}
		state := billing.Get("alice")
		standard := util.StringMap(state["standard"])
		if util.ToInt(standard["balance"], -1) != 298 || util.ToInt(standard["lifetime_consumed"], -1) != 102 || util.ToInt(state["available"], -1) != 298 {
			t.Fatalf("billing state after partial success = %#v", state)
		}
	})

	t.Run("handler failure consumes zero", func(t *testing.T) {
		svc := newTestImageTaskService(t,
			func(context.Context, Identity, map[string]any) (map[string]any, error) {
				return map[string]any{"data": []map[string]any{{"url": "https://example.test/first.png"}}}, errors.New("upstream failed")
			},
			failingImageTaskHandler,
			failingImageTaskHandler,
			func() int { return 30 },
		)
		billing := newBilling(t, testBillingDefaults{standardBalance: 102})
		svc.SetBillingService(billing)
		if _, err := svc.SubmitGeneration(context.Background(), user, "failed", "draw", "gpt-image-2", "1024x1024", "high", "https://base.test", 2, nil); err != nil {
			t.Fatalf("SubmitGeneration() error = %v", err)
		}
		waitForTaskStatus(t, svc, user, "failed", TaskStatusError)
		state := billing.Get("alice")
		standard := util.StringMap(state["standard"])
		if util.ToInt(standard["balance"], -1) != 102 || util.ToInt(standard["lifetime_consumed"], -1) != 0 {
			t.Fatalf("billing state after failure = %#v", state)
		}
	})

	t.Run("cancel consumes zero", func(t *testing.T) {
		started := make(chan struct{})
		release := make(chan struct{})
		svc := newTestImageTaskService(t,
			func(ctx context.Context, identity Identity, payload map[string]any) (map[string]any, error) {
				close(started)
				select {
				case <-release:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				return map[string]any{"data": []map[string]any{{"url": "https://example.test/image.png"}}}, nil
			},
			failingImageTaskHandler,
			failingImageTaskHandler,
			func() int { return 30 },
		)
		billing := newBilling(t, testBillingDefaults{standardBalance: 102})
		svc.SetBillingService(billing)
		if _, err := svc.SubmitGeneration(context.Background(), user, "cancel", "draw", "gpt-image-2", "1024x1024", "high", "https://base.test", 2, nil); err != nil {
			t.Fatalf("SubmitGeneration() error = %v", err)
		}
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for task start")
		}
		cancelled, err := svc.CancelTask(user, "cancel")
		if err != nil {
			t.Fatalf("CancelTask() error = %v", err)
		}
		close(release)
		if cancelled["status"] != TaskStatusCancelled {
			t.Fatalf("cancelled task = %#v", cancelled)
		}
		got := svc.ListTasks(user, []string{"cancel"})
		item := got["items"].([]map[string]any)[0]
		if util.ToInt(item["billing_consumed_amount"], -1) != 0 {
			t.Fatalf("settled cancelled task = %#v", item)
		}
		state := billing.Get("alice")
		standard := util.StringMap(state["standard"])
		if util.ToInt(standard["balance"], -1) != 102 || util.ToInt(standard["lifetime_consumed"], -1) != 0 {
			t.Fatalf("billing state after cancel = %#v", state)
		}
	})

	t.Run("diagnostics finalize refunds stale running task", func(t *testing.T) {
		started := make(chan struct{})
		svc := newTestImageTaskService(t,
			func(ctx context.Context, identity Identity, payload map[string]any) (map[string]any, error) {
				close(started)
				<-ctx.Done()
				return nil, ctx.Err()
			},
			failingImageTaskHandler,
			failingImageTaskHandler,
			func() int { return 30 },
		)
		billing := newBilling(t, testBillingDefaults{standardBalance: 102})
		svc.SetBillingService(billing)
		if _, err := svc.SubmitGeneration(context.Background(), user, "diagnostics-finalize", "draw", "gpt-image-2", "1024x1024", "high", "https://base.test", 2, nil); err != nil {
			t.Fatalf("SubmitGeneration() error = %v", err)
		}
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for task start")
		}
		state := billing.Get("alice")
		standard := util.StringMap(state["standard"])
		if util.ToInt(standard["balance"], -1) != 0 || util.ToInt(standard["lifetime_consumed"], -1) != 102 {
			t.Fatalf("billing state after precharge = %#v", state)
		}

		svc.mu.Lock()
		task := svc.tasks[taskKey("alice", "diagnostics-finalize")]
		task["updated_at"] = time.Now().Add(-20 * time.Minute).Format("2006-01-02 15:04:05")
		_ = svc.saveLocked()
		svc.mu.Unlock()

		result := svc.RepairDiagnostics(ImageTaskRepairOptions{FinalizeActive: true, StaleThreshold: 10 * time.Minute})
		if result.FinalizedActiveTasks != 1 || result.SkippedActiveTasks != 0 || result.RetriedBillingSettlements != 1 || result.SettledBillingSettlements != 1 {
			t.Fatalf("repair diagnostics result = %#v", result)
		}
		got := svc.ListTasks(user, []string{"diagnostics-finalize"})
		item := got["items"].([]map[string]any)[0]
		if item["status"] != TaskStatusError || util.ToInt(item["billing_consumed_amount"], -1) != 0 {
			t.Fatalf("settled diagnostics task = %#v", item)
		}
		state = billing.Get("alice")
		standard = util.StringMap(state["standard"])
		if util.ToInt(standard["balance"], -1) != 102 || util.ToInt(standard["lifetime_consumed"], -1) != 0 {
			t.Fatalf("billing state after diagnostics finalize = %#v", state)
		}
	})

	t.Run("image task returning text consumes zero", func(t *testing.T) {
		svc := newTestImageTaskService(t,
			func(context.Context, Identity, map[string]any) (map[string]any, error) {
				return map[string]any{"message": "text response", "output_type": "text"}, nil
			},
			failingImageTaskHandler,
			failingImageTaskHandler,
			func() int { return 30 },
		)
		billing := newBilling(t, testBillingDefaults{standardBalance: 51})
		svc.SetBillingService(billing)
		if _, err := svc.SubmitGeneration(context.Background(), user, "text", "who are you", "gpt-image-2", "1024x1024", "high", "https://base.test", 1, nil); err != nil {
			t.Fatalf("SubmitGeneration() error = %v", err)
		}
		waitForTaskStatus(t, svc, user, "text", TaskStatusError)
		got := svc.ListTasks(user, []string{"text"})
		item := got["items"].([]map[string]any)[0]
		if item["status"] != TaskStatusError {
			t.Fatalf("text task status = %#v, want error", item)
		}
		if len(item["data"].([]map[string]any)) != 1 || item["data"].([]map[string]any)[0]["text_response"] != "text response" {
			t.Fatalf("text task diagnostic = %#v, want preserved text response", item["data"])
		}
		state := billing.Get("alice")
		standard := util.StringMap(state["standard"])
		if util.ToInt(standard["balance"], -1) != 51 || util.ToInt(standard["lifetime_consumed"], -1) != 0 {
			t.Fatalf("billing state after text output = %#v", state)
		}
	})

	t.Run("subscription task consumes used quota", func(t *testing.T) {
		svc := newTestImageTaskService(t,
			func(context.Context, Identity, map[string]any) (map[string]any, error) {
				return map[string]any{"data": []map[string]any{{"url": "https://example.test/image.png"}}}, nil
			},
			failingImageTaskHandler,
			failingImageTaskHandler,
			func() int { return 30 },
		)
		billing := newBilling(t, testBillingDefaults{standardBalance: 0})
		if _, err := billing.ApplyAdjustment("alice", operator, map[string]any{"type": "switch_to_subscription", "quota_limit": 102, "quota_period": BillingPeriodMonthly, "reason": "test"}); err != nil {
			t.Fatalf("switch_to_subscription error = %v", err)
		}
		svc.SetBillingService(billing)
		if _, err := svc.SubmitGeneration(context.Background(), user, "subscription", "draw", "gpt-image-2", "1024x1024", "high", "https://base.test", 2, nil); err != nil {
			t.Fatalf("SubmitGeneration() error = %v", err)
		}
		waitForTaskStatus(t, svc, user, "subscription", TaskStatusSuccess)
		state := billing.Get("alice")
		sub := util.StringMap(state["subscription"])
		if util.ToInt(sub["quota_used"], -1) != 51 || util.ToInt(state["available"], -1) != 51 {
			t.Fatalf("billing state after subscription task = %#v", state)
		}
	})

	t.Run("precharge protects running task from delivery-time drain", func(t *testing.T) {
		started := make(chan struct{})
		release := make(chan struct{})
		svc := newTestImageTaskService(t,
			func(ctx context.Context, identity Identity, payload map[string]any) (map[string]any, error) {
				close(started)
				select {
				case <-release:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				return map[string]any{"data": []map[string]any{
					{"url": "https://example.test/first.png"},
					{"url": "https://example.test/second.png"},
				}}, nil
			},
			failingImageTaskHandler,
			failingImageTaskHandler,
			func() int { return 30 },
		)
		billing := newBilling(t, testBillingDefaults{standardBalance: 153})
		svc.SetBillingService(billing)
		if _, err := svc.SubmitGeneration(context.Background(), user, "delivery-drain-protected", "draw", "gpt-image-2", "1024x1024", "high", "https://base.test", 2, nil); err != nil {
			t.Fatalf("SubmitGeneration() error = %v", err)
		}
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for task start")
		}
		if err := billing.Charge(user, 51, BillingReference{ChargeKey: "external:drain:partial"}); err != nil {
			t.Fatalf("external Charge() error = %v", err)
		}
		close(release)
		waitForTaskStatus(t, svc, user, "delivery-drain-protected", TaskStatusSuccess)
		got := svc.ListTasks(user, []string{"delivery-drain-protected"})
		item := got["items"].([]map[string]any)[0]
		data := item["data"].([]map[string]any)
		if len(data) != 2 || data[0]["url"] != "https://example.test/first.png" || data[1]["url"] != "https://example.test/second.png" {
			t.Fatalf("task lost prepaid outputs = %#v", item)
		}
		if util.ToInt(item["billing_consumed_amount"], -1) != 102 {
			t.Fatalf("task billing = %#v", item)
		}
		statuses := util.AsStringSlice(item["output_statuses"])
		if len(statuses) != 2 || statuses[0] != TaskStatusSuccess || statuses[1] != TaskStatusSuccess {
			t.Fatalf("output_statuses = %#v, want both prepaid outputs successful", statuses)
		}
		state := billing.Get("alice")
		standard := util.StringMap(state["standard"])
		if util.ToInt(standard["balance"], -1) != 0 || util.ToInt(standard["lifetime_consumed"], -1) != 153 || util.ToInt(state["available"], -1) != 0 {
			t.Fatalf("billing state after delivery-time drain = %#v", state)
		}
	})

	t.Run("insufficient balance rejects before queueing", func(t *testing.T) {
		handlerCalled := false
		svc := newTestImageTaskService(t,
			func(context.Context, Identity, map[string]any) (map[string]any, error) {
				handlerCalled = true
				return map[string]any{"data": []map[string]any{{"url": "https://example.test/unpaid.png"}}}, nil
			},
			failingImageTaskHandler,
			failingImageTaskHandler,
			func() int { return 30 },
		)
		billing := newBilling(t, testBillingDefaults{standardBalance: 0})
		svc.SetBillingService(billing)
		_, err := svc.SubmitGeneration(context.Background(), user, "delivery-drain-empty", "draw", "gpt-image-2", "1024x1024", "high", "https://base.test", 1, nil)
		var limitErr BillingLimitError
		if !errors.As(err, &limitErr) || limitErr.Code != "user_balance_insufficient" {
			t.Fatalf("SubmitGeneration() error = %#v", err)
		}
		if handlerCalled {
			t.Fatal("handler was called for rejected image task")
		}
		got := svc.ListTasks(user, []string{"delivery-drain-empty"})
		if len(got["items"].([]map[string]any)) != 0 || len(got["missing_ids"].([]string)) != 1 {
			t.Fatalf("rejected image task should not be queued: %#v", got)
		}
		state := billing.Get("alice")
		standard := util.StringMap(state["standard"])
		if util.ToInt(standard["balance"], -1) != 0 || util.ToInt(standard["lifetime_consumed"], -1) != 0 {
			t.Fatalf("billing state after rejected task = %#v", state)
		}
	})
}

func TestImageTaskServiceBillingChatEquivalenceClasses(t *testing.T) {
	user := Identity{ID: "alice", Name: "Alice", Role: AuthRoleUser}
	messages := []map[string]any{{"role": "user", "content": "hello"}}
	newBilling := func(t *testing.T, defaults testBillingDefaults) *BillingService {
		t.Helper()
		billing := newTestBillingService(t, defaults)
		billing.InitializeUserDefaults("alice")
		return billing
	}

	t.Run("pure text chat does not require billing", func(t *testing.T) {
		svc := newTestImageTaskService(t,
			failingImageTaskHandler,
			failingImageTaskHandler,
			func(context.Context, Identity, map[string]any) (map[string]any, error) {
				return map[string]any{"output_type": "text", "data": []map[string]any{{"text_response": "hello"}}}, nil
			},
			func() int { return 30 },
		)
		billing := newBilling(t, testBillingDefaults{})
		svc.SetBillingService(billing)
		if _, err := svc.SubmitChat(context.Background(), user, "text-chat", "hello", "auto", messages, false); err != nil {
			t.Fatalf("SubmitChat() error = %v", err)
		}
		waitForTaskStatus(t, svc, user, "text-chat", TaskStatusSuccess)
		state := billing.Get("alice")
		if util.ToInt(state["available"], -1) != 0 {
			t.Fatalf("text chat should not change default zero billing state = %#v", state)
		}
	})

	t.Run("billable chat consumes actual image outputs", func(t *testing.T) {
		svc := newTestImageTaskService(t,
			failingImageTaskHandler,
			failingImageTaskHandler,
			func(context.Context, Identity, map[string]any) (map[string]any, error) {
				return map[string]any{"data": []map[string]any{{"url": "https://example.test/image.png"}}}, nil
			},
			func() int { return 30 },
		)
		billing := newBilling(t, testBillingDefaults{standardBalance: 102})
		svc.SetBillingService(billing)
		if _, err := svc.SubmitChat(context.Background(), user, "image-chat", "draw", "auto", messages, true, 2); err != nil {
			t.Fatalf("SubmitChat() error = %v", err)
		}
		waitForTaskStatus(t, svc, user, "image-chat", TaskStatusSuccess)
		state := billing.Get("alice")
		standard := util.StringMap(state["standard"])
		if util.ToInt(standard["balance"], -1) != 51 || util.ToInt(standard["lifetime_consumed"], -1) != 51 {
			t.Fatalf("image chat billing = %#v", state)
		}
	})

	t.Run("billable chat insufficient balance rejects before queueing", func(t *testing.T) {
		handlerCalled := false
		svc := newTestImageTaskService(t,
			failingImageTaskHandler,
			failingImageTaskHandler,
			func(context.Context, Identity, map[string]any) (map[string]any, error) {
				handlerCalled = true
				return map[string]any{"data": []map[string]any{{"url": "https://example.test/image.png"}}}, nil
			},
			func() int { return 30 },
		)
		billing := newBilling(t, testBillingDefaults{standardBalance: 51})
		svc.SetBillingService(billing)
		_, err := svc.SubmitChat(context.Background(), user, "image-chat-rejected", "draw", "auto", messages, true, 2)
		var limitErr BillingLimitError
		if !errors.As(err, &limitErr) || limitErr.Code != "user_balance_insufficient" {
			t.Fatalf("SubmitChat() error = %#v", err)
		}
		if handlerCalled {
			t.Fatal("handler was called for rejected billable chat")
		}
		got := svc.ListTasks(user, []string{"image-chat-rejected"})
		if len(got["items"].([]map[string]any)) != 0 || len(got["missing_ids"].([]string)) != 1 {
			t.Fatalf("rejected billable chat should not be queued: %#v", got)
		}
	})
}

func TestImageTaskServiceMarksTimedOutTaskAsError(t *testing.T) {
	handler := func(ctx context.Context, identity Identity, payload map[string]any) (map[string]any, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	svc := newTestImageTaskService(t, handler, handler, handler, func() int { return 30 })
	svc.SetTaskTimeoutGetter(func() time.Duration { return 20 * time.Millisecond })
	identity := Identity{ID: "alice", Name: "Alice", Role: "user"}

	if _, err := svc.SubmitGeneration(context.Background(), identity, "task-1", "draw", "gpt-image-2", "1024x1024", "high", "https://base.test", 1, nil); err != nil {
		t.Fatalf("SubmitGeneration() error = %v", err)
	}
	waitForTaskStatus(t, svc, identity, "task-1", TaskStatusError)
	got := svc.ListTasks(identity, []string{"task-1"})
	item := got["items"].([]map[string]any)[0]
	if item["error"] != "图片生成超时，请稍后重试或降低分辨率" {
		t.Fatalf("timeout error = %#v", item)
	}
	statuses := util.AsStringSlice(item["output_statuses"])
	if len(statuses) != 1 || statuses[0] != TaskStatusError {
		t.Fatalf("timeout output_statuses = %#v, want error", statuses)
	}
}

func TestImageTaskServiceMarksNoOutputTaskStatusesAsError(t *testing.T) {
	handler := func(ctx context.Context, identity Identity, payload map[string]any) (map[string]any, error) {
		return map[string]any{"data": []map[string]any{}}, nil
	}
	svc := newTestImageTaskService(t, handler, handler, handler, func() int { return 30 })
	identity := Identity{ID: "alice", Name: "Alice", Role: "user"}

	if _, err := svc.SubmitGeneration(context.Background(), identity, "task-1", "draw", "gpt-image-2", "1024x1024", "high", "https://base.test", 2, nil); err != nil {
		t.Fatalf("SubmitGeneration() error = %v", err)
	}
	waitForTaskStatus(t, svc, identity, "task-1", TaskStatusError)
	got := svc.ListTasks(identity, []string{"task-1"})
	item := got["items"].([]map[string]any)[0]
	statuses := util.AsStringSlice(item["output_statuses"])
	if len(statuses) != 2 || statuses[0] != TaskStatusError || statuses[1] != TaskStatusError {
		t.Fatalf("no-output output_statuses = %#v, want all error", statuses)
	}
}

func TestImageTaskServicePreservesTextOutputType(t *testing.T) {
	handler := func(ctx context.Context, identity Identity, payload map[string]any) (map[string]any, error) {
		return map[string]any{"message": "text response", "output_type": "text"}, nil
	}
	svc := newTestImageTaskService(t, handler, handler, handler, func() int { return 30 })
	identity := Identity{ID: "alice", Name: "Alice", Role: "user"}

	if _, err := svc.SubmitGeneration(context.Background(), identity, "task-1", "who are you", "gpt-image-2", "1024x1024", "high", "https://base.test", 1, nil); err != nil {
		t.Fatalf("SubmitGeneration() error = %v", err)
	}
	waitForTaskStatus(t, svc, identity, "task-1", TaskStatusError)
	got := svc.ListTasks(identity, []string{"task-1"})
	item := got["items"].([]map[string]any)[0]
	if item["output_type"] != "text" {
		t.Fatalf("output_type = %#v, want text in %#v", item["output_type"], item)
	}
	data := item["data"].([]map[string]any)
	if len(data) != 1 || data[0]["text_response"] != "text response" {
		t.Fatalf("text response data = %#v", data)
	}
}

func TestImageTaskServiceStoresTextOutputFromHandlerError(t *testing.T) {
	handler := func(ctx context.Context, identity Identity, payload map[string]any) (map[string]any, error) {
		return map[string]any{"message": "text response", "output_type": "text"}, errors.New("text response")
	}
	svc := newTestImageTaskService(t, handler, handler, handler, func() int { return 30 })
	identity := Identity{ID: "alice", Name: "Alice", Role: "user"}

	if _, err := svc.SubmitGeneration(context.Background(), identity, "task-1", "who are you", "gpt-image-2", "1024x1024", "high", "https://base.test", 1, nil); err != nil {
		t.Fatalf("SubmitGeneration() error = %v", err)
	}
	waitForTaskStatus(t, svc, identity, "task-1", TaskStatusError)
	got := svc.ListTasks(identity, []string{"task-1"})
	item := got["items"].([]map[string]any)[0]
	if util.Clean(item["error"]) == "" {
		t.Fatalf("error = %#v, want preserved failure diagnostic in %#v", item["error"], item)
	}
	if item["output_type"] != "text" {
		t.Fatalf("output_type = %#v, want text in %#v", item["output_type"], item)
	}
	data := item["data"].([]map[string]any)
	if len(data) != 1 || data[0]["text_response"] != "text response" {
		t.Fatalf("text response data = %#v", data)
	}
	statuses := item["output_statuses"].([]string)
	if len(statuses) != 1 || statuses[0] != TaskStatusError {
		t.Fatalf("output_statuses = %#v, want error", statuses)
	}
}

func TestImageTaskServiceTextOnlyExternalImageRefundsOnce(t *testing.T) {
	handler := func(context.Context, Identity, map[string]any) (map[string]any, error) {
		return map[string]any{"message": "威海旅游攻略", "output_type": "text"}, nil
	}
	svc := newTestImageTaskService(t, handler, handler, failingImageTaskHandler, func() int { return 30 })
	billing := &recordingExternalTaskBilling{}
	svc.SetExternalBilling(billing)
	identity := Identity{ID: "sub2api:42", OwnerID: "sub2api:42", Role: AuthRoleUser, Provider: AuthProviderSub2API}

	if _, err := svc.SubmitGeneration(context.Background(), identity, "text-external", "who are you", "gpt-image-2", "1024x1024", "high", "https://base.test", 1, nil); err != nil {
		t.Fatalf("SubmitGeneration() error = %v", err)
	}
	waitForTaskStatus(t, svc, identity, "text-external", TaskStatusError)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && len(billing.calls) < 2 {
		time.Sleep(10 * time.Millisecond)
	}
	if !reflect.DeepEqual(billing.calls, []string{"reserve", "refund"}) {
		t.Fatalf("external billing calls = %#v, want one reserve and one refund", billing.calls)
	}
	item := svc.ListTasks(identity, []string{"text-external"})["items"].([]map[string]any)[0]
	if item["status"] != TaskStatusError || util.ToInt(item["billing_consumed_amount"], -1) != 0 {
		t.Fatalf("text-only external task = %#v, want error with zero consumption", item)
	}
	if svc.settleTaskBilling(taskKey(ownerID(identity), "text-external")) {
		t.Fatal("settleTaskBilling() returned true after completed refund")
	}
	if !reflect.DeepEqual(billing.calls, []string{"reserve", "refund"}) {
		t.Fatalf("external billing calls after duplicate settlement = %#v, want unchanged", billing.calls)
	}
}

func TestImageTaskServiceNormalizesUpstreamContentPolicyError(t *testing.T) {
	const upstreamMessage = "内容不合规：「a painting of a woman wearing a yellow dress」，请修改提示词后重试"
	handler := func(ctx context.Context, identity Identity, payload map[string]any) (map[string]any, error) {
		return nil, errors.New(upstreamMessage)
	}
	svc := newTestImageTaskService(t, handler, handler, handler, func() int { return 30 })
	identity := Identity{ID: "alice", Name: "Alice", Role: "user"}

	if _, err := svc.SubmitGeneration(context.Background(), identity, "task-policy-upstream", "draw", "gpt-image-2", "1024x1024", "high", "https://base.test", 1, nil); err != nil {
		t.Fatalf("SubmitGeneration() error = %v", err)
	}
	waitForTaskStatus(t, svc, identity, "task-policy-upstream", TaskStatusError)
	got := svc.ListTasks(identity, []string{"task-policy-upstream"})
	item := got["items"].([]map[string]any)[0]
	if item["error"] != upstreamMessage {
		t.Fatalf("error = %#v, want original message", item["error"])
	}
	if item["error_code"] != "content_policy_violation" || item["error_type"] != "invalid_request_error" || item["error_param"] != "prompt" {
		t.Fatalf("error fields = %#v", item)
	}
	details := util.StringMap(item["error_details"])
	if details["source"] != "upstream" {
		t.Fatalf("error_details = %#v, want upstream source", details)
	}
}

func TestImageTaskServiceNormalizesUpstreamImageTooLargeError(t *testing.T) {
	handler := func(ctx context.Context, identity Identity, payload map[string]any) (map[string]any, error) {
		return nil, errors.New("status_code=400, Part exceeded maximum size of 1024KB.")
	}
	svc := newTestImageTaskService(t, handler, handler, handler, func() int { return 30 })
	identity := Identity{ID: "alice", Name: "Alice", Role: "user"}

	if _, err := svc.SubmitGeneration(context.Background(), identity, "task-large-image", "draw", "gpt-image-2", "1024x1024", "high", "https://base.test", 1, nil); err != nil {
		t.Fatalf("SubmitGeneration() error = %v", err)
	}
	waitForTaskStatus(t, svc, identity, "task-large-image", TaskStatusError)
	got := svc.ListTasks(identity, []string{"task-large-image"})
	item := got["items"].([]map[string]any)[0]
	if item["error"] != imageTooLargeMessage {
		t.Fatalf("error = %#v, want image too large message", item["error"])
	}
	if item["error_code"] != "image_too_large" || item["error_type"] != "invalid_request_error" || item["error_param"] != "image" {
		t.Fatalf("error fields = %#v", item)
	}
	details := util.StringMap(item["error_details"])
	if details["source"] != "upstream" || details["limit"] != "1024KB" {
		t.Fatalf("error_details = %#v, want upstream 1024KB limit", details)
	}
}

func TestImageTaskServiceRestoresUnfinishedTasksAsErrors(t *testing.T) {
	backend := newTestStorageBackend(t)
	raw := map[string]any{"tasks": []map[string]any{
		{"id": "queued", "owner_id": "alice", "status": TaskStatusQueued, "mode": "generate", "count": 2, "output_statuses": []any{TaskStatusQueued, TaskStatusRunning}, "created_at": "2026-01-01 00:00:00", "updated_at": "2026-01-01 00:00:00"},
		{"id": "running", "owner_id": "alice", "status": TaskStatusRunning, "mode": "edit", "count": 3, "data": []any{map[string]any{"url": "https://example.test/first.png"}}, "output_statuses": []any{TaskStatusSuccess, TaskStatusRunning, TaskStatusQueued}, "created_at": "2026-01-01 00:00:00", "updated_at": "2026-01-01 00:00:00"},
	}}
	store, ok := backend.(storage.JSONDocumentBackend)
	if !ok {
		t.Fatalf("storage backend %T does not implement JSONDocumentBackend", backend)
	}
	if err := store.SaveJSONDocument("image_tasks.json", raw); err != nil {
		t.Fatalf("SaveJSONDocument() error = %v", err)
	}

	svc := NewStoredImageTaskService(backend, failingImageTaskHandler, failingImageTaskHandler, failingImageTaskHandler, func() int { return 30 })
	got := svc.ListTasks(Identity{ID: "alice"}, []string{"queued", "running"})
	items := got["items"].([]map[string]any)
	if len(items) != 2 {
		t.Fatalf("items = %#v", items)
	}
	for _, item := range items {
		if item["status"] != TaskStatusError {
			t.Fatalf("unfinished task was not restored as error: %#v", item)
		}
		if item["error"] == nil {
			t.Fatalf("restored task missing error text: %#v", item)
		}
		statuses := util.AsStringSlice(item["output_statuses"])
		switch item["id"] {
		case "queued":
			if len(statuses) != 2 || statuses[0] != TaskStatusError || statuses[1] != TaskStatusError {
				t.Fatalf("restored queued output_statuses = %#v, want all error", statuses)
			}
		case "running":
			if len(statuses) != 3 || statuses[0] != TaskStatusSuccess || statuses[1] != TaskStatusError || statuses[2] != TaskStatusError {
				t.Fatalf("restored running output_statuses = %#v, want success then errors", statuses)
			}
		}
	}
}

func TestImageTaskServiceNormalizesTerminalOutputStatusesOnLoad(t *testing.T) {
	backend := newTestStorageBackend(t)
	now := util.NowLocal()
	raw := map[string]any{"tasks": []map[string]any{
		{"id": "error", "owner_id": "alice", "status": TaskStatusError, "mode": "generate", "count": 3, "data": []any{map[string]any{"url": "https://example.test/first.png"}}, "output_statuses": []any{TaskStatusSuccess, TaskStatusRunning, TaskStatusQueued}, "created_at": now, "updated_at": now},
		{"id": "cancelled", "owner_id": "alice", "status": TaskStatusCancelled, "mode": "edit", "count": 2, "output_statuses": []any{TaskStatusRunning, TaskStatusQueued}, "created_at": now, "updated_at": now},
		{"id": "success", "owner_id": "alice", "status": TaskStatusSuccess, "mode": "generate", "count": 2, "data": []any{map[string]any{"url": "https://example.test/first.png"}, map[string]any{"url": "https://example.test/second.png"}}, "output_statuses": []any{TaskStatusRunning, TaskStatusQueued}, "created_at": now, "updated_at": now},
		{"id": "video", "owner_id": "alice", "status": TaskStatusSuccess, "mode": "video", "count": 1, "data": []any{map[string]any{"video_url": "https://example.test/video.mp4"}}, "output_statuses": []any{TaskStatusRunning}, "created_at": now, "updated_at": now},
	}}
	store, ok := backend.(storage.JSONDocumentBackend)
	if !ok {
		t.Fatalf("storage backend %T does not implement JSONDocumentBackend", backend)
	}
	if err := store.SaveJSONDocument("image_tasks.json", raw); err != nil {
		t.Fatalf("SaveJSONDocument() error = %v", err)
	}

	svc := NewStoredImageTaskService(backend, failingImageTaskHandler, failingImageTaskHandler, failingImageTaskHandler, func() int { return 30 })
	got := svc.ListTasks(Identity{ID: "alice"}, []string{"error", "cancelled", "success", "video"})
	items := got["items"].([]map[string]any)
	if len(items) != 4 {
		t.Fatalf("items = %#v", items)
	}
	for _, item := range items {
		statuses := util.AsStringSlice(item["output_statuses"])
		for _, status := range statuses {
			if status == TaskStatusQueued || status == TaskStatusRunning {
				t.Fatalf("terminal task kept active output status: %#v", item)
			}
		}
		switch item["id"] {
		case "error":
			if len(statuses) != 3 || statuses[0] != TaskStatusSuccess || statuses[1] != TaskStatusError || statuses[2] != TaskStatusError {
				t.Fatalf("error output_statuses = %#v, want success,error,error", statuses)
			}
		case "cancelled":
			if len(statuses) != 2 || statuses[0] != TaskStatusCancelled || statuses[1] != TaskStatusCancelled {
				t.Fatalf("cancelled output_statuses = %#v, want all cancelled", statuses)
			}
		case "success":
			if len(statuses) != 2 || statuses[0] != TaskStatusSuccess || statuses[1] != TaskStatusSuccess {
				t.Fatalf("success output_statuses = %#v, want all success", statuses)
			}
		case "video":
			if item["mode"] != "video" {
				t.Fatalf("video task mode = %#v, want video in %#v", item["mode"], item)
			}
			if len(statuses) != 1 || statuses[0] != TaskStatusSuccess {
				t.Fatalf("video output_statuses = %#v, want success", statuses)
			}
		}
	}
}

func TestImageTaskServiceDiagnosticsAndRepair(t *testing.T) {
	svc := newTestImageTaskService(t, failingImageTaskHandler, failingImageTaskHandler, failingImageTaskHandler, func() int { return 30 })
	now := util.NowLocal()
	stale := time.Now().Add(-20 * time.Minute).Format("2006-01-02 15:04:05")
	svc.mu.Lock()
	svc.tasks[taskKey("alice", "queued")] = map[string]any{"id": "queued", "owner_id": "alice", "status": TaskStatusQueued, "mode": "generate", "count": 1, "output_statuses": []string{TaskStatusQueued}, "created_at": now, "updated_at": now}
	svc.tasks[taskKey("alice", "stale-running")] = map[string]any{"id": "stale-running", "owner_id": "alice", "status": TaskStatusRunning, "mode": "generate", "count": 1, "output_statuses": []string{TaskStatusRunning}, "created_at": stale, "updated_at": stale}
	svc.tasks[taskKey("alice", "error")] = map[string]any{"id": "error", "owner_id": "alice", "status": TaskStatusError, "mode": "generate", "count": 2, "data": []map[string]any{{"url": "https://example.test/first.png"}}, "output_statuses": []string{TaskStatusSuccess, TaskStatusRunning}, "created_at": now, "updated_at": now}
	svc.tasks[taskKey("alice", "success")] = map[string]any{"id": "success", "owner_id": "alice", "status": TaskStatusSuccess, "mode": "edit", "count": 1, "data": []map[string]any{{"url": "https://example.test/success.png"}}, "output_statuses": []string{TaskStatusSuccess}, "created_at": now, "updated_at": now}
	_ = svc.saveLocked()
	svc.mu.Unlock()

	summary := svc.DiagnosticsSummary(10 * time.Minute)
	if summary.TotalTasks != 4 || summary.ActiveTasks != 2 || summary.StaleActiveTasks != 1 || summary.DirtyTerminalTasks != 1 || summary.DirtyTerminalOutputStatuses != 1 {
		t.Fatalf("diagnostics summary = %#v", summary)
	}
	if len(summary.SuspiciousTasks) != 2 || summary.SuspiciousTasks[0].ID != "stale-running" || !summary.SuspiciousTasks[0].Stale {
		t.Fatalf("diagnostics suspicious tasks = %#v", summary.SuspiciousTasks)
	}

	result := svc.RepairDiagnostics(ImageTaskRepairOptions{})
	if result.RepairedTerminalTasks != 1 || result.FinalizedActiveTasks != 0 {
		t.Fatalf("repair result = %#v", result)
	}
	if result.After.ActiveTasks != 2 || result.After.StaleActiveTasks != 1 || result.After.DirtyTerminalTasks != 0 || result.After.DirtyTerminalOutputStatuses != 0 {
		t.Fatalf("repair after = %#v", result.After)
	}

	result = svc.RepairDiagnostics(ImageTaskRepairOptions{FinalizeActive: true, StaleThreshold: 10 * time.Minute})
	if result.FinalizedActiveTasks != 1 || result.SkippedActiveTasks != 1 || result.After.ActiveTasks != 1 || result.After.StaleActiveTasks != 0 {
		t.Fatalf("finalize active result = %#v", result)
	}
	got := svc.ListTasks(Identity{ID: "alice"}, []string{"queued", "stale-running", "error"})
	items := got["items"].([]map[string]any)
	if len(items) != 3 {
		t.Fatalf("items = %#v", items)
	}
	for _, item := range items {
		switch item["id"] {
		case "queued":
			if item["status"] != TaskStatusQueued {
				t.Fatalf("queued task = %#v, want queued", item)
			}
			if statuses := util.AsStringSlice(item["output_statuses"]); len(statuses) != 1 || statuses[0] != TaskStatusQueued {
				t.Fatalf("queued output_statuses = %#v, want queued", statuses)
			}
		case "stale-running":
			if item["status"] != TaskStatusError {
				t.Fatalf("stale-running task = %#v, want error", item)
			}
			if statuses := util.AsStringSlice(item["output_statuses"]); len(statuses) != 1 || statuses[0] != TaskStatusError {
				t.Fatalf("stale-running output_statuses = %#v, want error", statuses)
			}
		case "error":
			if statuses := util.AsStringSlice(item["output_statuses"]); len(statuses) != 2 || statuses[0] != TaskStatusSuccess || statuses[1] != TaskStatusError {
				t.Fatalf("error output_statuses = %#v, want success,error", statuses)
			}
		}
	}
}

func TestImageTaskServiceDoesNotReserveWhenTaskSaveFails(t *testing.T) {
	backend := newTestStorageBackend(t)
	store := &failingJSONDocumentStore{base: backend.(storage.JSONDocumentBackend), failName: "image_tasks.json"}
	svc := newImageTaskService(store, failingImageTaskHandler, failingImageTaskHandler, failingImageTaskHandler, failingImageTaskHandler, func() int { return 30 })
	billing := &recordingExternalTaskBilling{}
	svc.SetExternalBilling(billing)

	identity := Identity{Role: AuthRoleUser, Provider: AuthProviderSub2API, OwnerID: "sub2api:42", Name: "Alice"}
	_, err := svc.SubmitGeneration(context.Background(), identity, "save-fails", "draw", "gpt-image-2", "1024x1024", "high", "https://base.test", 1, nil)
	if err == nil || !strings.Contains(err.Error(), "forced save failure") {
		t.Fatalf("SubmitGeneration() error = %v, want forced save failure", err)
	}
	if len(billing.calls) != 0 {
		t.Fatalf("external billing calls = %#v", billing.calls)
	}
	if billing.refundAmount != billing.reserveAmount {
		t.Fatalf("refund amount = %v, reserve amount = %v", billing.refundAmount, billing.reserveAmount)
	}
	if got := svc.ListTasks(identity, []string{"save-fails"}); len(got["items"].([]map[string]any)) != 0 {
		t.Fatalf("failed save task should not remain visible: %#v", got)
	}
}

func newTestImageTaskService(t *testing.T, generation ImageTaskHandler, edit ImageTaskHandler, chat ImageTaskHandler, retentionGetter func() int, limitGetters ...func() int) *ImageTaskService {
	t.Helper()
	return NewStoredImageTaskService(newTestStorageBackend(t), generation, edit, chat, retentionGetter, limitGetters...)
}

type failingJSONDocumentStore struct {
	base     storage.JSONDocumentBackend
	failName string
}

func (s *failingJSONDocumentStore) LoadJSONDocument(name string) (any, error) {
	return s.base.LoadJSONDocument(name)
}

func (s *failingJSONDocumentStore) SaveJSONDocument(name string, value any) error {
	if name == s.failName {
		return fmt.Errorf("forced save failure")
	}
	return s.base.SaveJSONDocument(name, value)
}

func (s *failingJSONDocumentStore) DeleteJSONDocument(name string) error {
	return s.base.DeleteJSONDocument(name)
}

type recordingExternalTaskBilling struct {
	calls          []string
	reserveAmount  float64
	reserveAmounts []float64
	reserveModel   string
	reserveUnit    string
	refundAmount   float64
	commitAmount   float64
	commitAmounts  []float64
	commitModel    string
	commitUnit     string
	commitTask     map[string]any
	commitFailures int
}

func (b *recordingExternalTaskBilling) ReserveTask(_ context.Context, _ Identity, _ map[string]any, amount float64, ref BillingReference) error {
	b.calls = append(b.calls, "reserve")
	b.reserveAmount = amount
	b.reserveAmounts = append(b.reserveAmounts, amount)
	b.reserveModel = ref.Model
	b.reserveUnit = ref.AmountUnit
	return nil
}

func (b *recordingExternalTaskBilling) CommitTask(_ context.Context, _ Identity, task map[string]any, amount float64, ref BillingReference) error {
	b.calls = append(b.calls, "commit")
	if b.commitFailures > 0 {
		b.commitFailures--
		return errors.New("forced commit failure")
	}
	b.commitAmount = amount
	b.commitAmounts = append(b.commitAmounts, amount)
	b.commitModel = ref.Model
	b.commitUnit = ref.AmountUnit
	b.commitTask = publicTask(task)
	return nil
}

func (b *recordingExternalTaskBilling) RefundTask(_ context.Context, _ Identity, _ map[string]any, amount float64, _ BillingReference) error {
	b.calls = append(b.calls, "refund")
	b.refundAmount = amount
	return nil
}

func waitForStartedTask(t *testing.T, started <-chan string) string {
	t.Helper()
	select {
	case prompt := <-started:
		return prompt
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for task handler to start")
	}
	return ""
}

func waitForStartedImageIndex(t *testing.T, started <-chan int) int {
	t.Helper()
	select {
	case index := <-started:
		return index
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for image output to start")
	}
	return 0
}

func failingImageTaskHandler(context.Context, Identity, map[string]any) (map[string]any, error) {
	return nil, errors.New("unexpected handler call")
}

func waitForTaskStatus(t *testing.T, svc *ImageTaskService, identity Identity, taskID, want string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		got := svc.ListTasks(identity, []string{taskID})
		items := got["items"].([]map[string]any)
		if len(items) == 1 && items[0]["status"] == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("task %s did not reach status %s", taskID, want)
}

func waitForTaskBillingConsumed(t *testing.T, svc *ImageTaskService, identity Identity, taskID string, want int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		got := svc.ListTasks(identity, []string{taskID})
		items := got["items"].([]map[string]any)
		if len(items) == 1 && items[0]["status"] == TaskStatusSuccess && util.ToInt(items[0]["billing_consumed_amount"], -1) == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("task %s did not settle billing_consumed_amount=%d", taskID, want)
}

func waitForExternalCommitAttempts(t *testing.T, billing *recordingExternalTaskBilling, want int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		count := 0
		for _, call := range billing.calls {
			if call == "commit" {
				count++
			}
		}
		if count >= want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("external commit attempts = %#v, want at least %d", billing.calls, want)
}

func waitForTaskData(t *testing.T, svc *ImageTaskService, identity Identity, taskID string, ok func([]map[string]any) bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		got := svc.ListTasks(identity, []string{taskID})
		items := got["items"].([]map[string]any)
		if len(items) == 1 {
			if data, _ := items[0]["data"].([]map[string]any); ok(data) {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("task %s did not publish expected data", taskID)
}

func waitForTaskOutputStatusCounts(t *testing.T, svc *ImageTaskService, identity Identity, taskID string, want map[string]int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		got := svc.ListTasks(identity, []string{taskID})
		items := got["items"].([]map[string]any)
		if len(items) == 1 {
			counts := map[string]int{}
			for _, status := range util.AsStringSlice(items[0]["output_statuses"]) {
				counts[status]++
			}
			matches := true
			for status, count := range want {
				if counts[status] != count {
					matches = false
					break
				}
			}
			if matches {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("task %s output status counts did not reach %#v", taskID, want)
}
