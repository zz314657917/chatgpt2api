package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"chatgpt2api/internal/protocol"
	"chatgpt2api/internal/service"
	"chatgpt2api/internal/util"
)

func TestSub2APIBillingTaskEnvelopeID(t *testing.T) {
	tests := []struct {
		name   string
		result map[string]any
		want   string
	}{
		{"explicit task", map[string]any{"task_id": "actual-task"}, "actual-task"},
		{"data envelope processing", map[string]any{"data": map[string]any{"id": "actual-task", "status": "processing"}}, "actual-task"},
		{"data envelope completed", map[string]any{"code": 200, "data": map[string]any{"id": "actual-task", "status": "completed", "result": map[string]any{"images": []map[string]any{{"url": "https://example.invalid/output.png"}}}}}, "actual-task"},
		{"singleton submitted envelope", map[string]any{"data": []map[string]any{{"id": "actual-task", "status": "submitted"}}}, "actual-task"},
		{"nested task envelope", map[string]any{"result": map[string]any{"data": map[string]any{"id": "actual-task", "state": "running"}}}, "actual-task"},
		{"plain top id", map[string]any{"id": "image-id"}, ""},
		{"plain image array id", map[string]any{"data": []map[string]any{{"id": "image-id", "b64_json": sub2APITestPNGBase64}}}, ""},
		{"image id with status", map[string]any{"data": []map[string]any{{"id": "image-id", "status": "completed", "b64_json": sub2APITestPNGBase64}}}, ""},
		{"image url id with status", map[string]any{"data": map[string]any{"id": "image-id", "status": "completed", "url": "https://example.invalid/image.png"}}, ""},
		{"top image response id", map[string]any{"id": "image-response", "status": "completed", "data": []map[string]any{{"b64_json": sub2APITestPNGBase64}}}, ""},
		{"untyped data id", map[string]any{"data": map[string]any{"id": "image-id"}}, ""},
		{"unknown envelope state", map[string]any{"data": map[string]any{"id": "image-id", "status": "unknown"}}, ""},
		{"multiple envelopes", map[string]any{"data": []map[string]any{{"id": "task-a", "status": "running"}, {"id": "task-b", "status": "running"}}}, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := sub2APIImageTaskID(tc.result); got != tc.want {
				t.Fatalf("task ID = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSub2APIBillingAsyncCreditsNeedTerminalReceipt(t *testing.T) {
	for _, state := range []string{"submitted", "queued", "pending", "processing", "running", "in_progress"} {
		t.Run(state, func(t *testing.T) {
			app := &App{}
			evidence := app.newImageBillingEvidence(map[string]any{"model": util.ImageModelGPTOfficial}, service.Sub2APIBinding{OwnerID: "owner"}, "submitted")
			evidence["upstream_task_id"] = "saved-task"
			initial, err := sub2APIUpdateBillingEvidence(evidence, map[string]any{"data": map[string]any{"id": "saved-task", "status": state, "credits_cost": 0}})
			if err != nil || initial["cost_status"] != "pending" || initial["credits_cost"] != 0 {
				t.Fatalf("nonterminal credits became proof: %#v err=%v", initial, err)
			}
			final, err := sub2APIUpdateBillingEvidence(initial, map[string]any{"data": map[string]any{"id": "saved-task", "status": "completed", "cost": 99}})
			if err != nil || final["cost_status"] != "pending" {
				t.Fatalf("missing final credits became confirmed: %#v err=%v", final, err)
			}
			if _, exists := final["credits_cost"]; exists {
				t.Fatalf("final receipt retained provisional credits: %#v", final)
			}
			out := map[string]any{}
			sub2APIAttachBillingEvidence(out, []map[string]any{final})
			if _, exists := out["external_billing_consumed_amount"]; exists {
				t.Fatalf("missing final credits produced total: %#v", out)
			}
		})
	}
	for _, state := range []string{"completed", "succeeded", "success", "failed", "error", "cancelled", "canceled"} {
		t.Run("terminal "+state, func(t *testing.T) {
			app := &App{}
			evidence := app.newImageBillingEvidence(map[string]any{"model": util.ImageModelGPTOfficial}, service.Sub2APIBinding{}, "submitted")
			evidence["upstream_task_id"] = "saved-task"
			final, err := sub2APIUpdateBillingEvidence(evidence, map[string]any{"status": state, "credits_cost": "0"})
			if err != nil || final["cost_status"] != "confirmed" || final["credits_cost"] != "0" {
				t.Fatalf("terminal zero rejected: %#v err=%v", final, err)
			}
		})
	}
}

func TestSub2APIBillingSavedTaskWithoutStatusCannotConfirm(t *testing.T) {
	app := &App{}
	evidence := app.newImageBillingEvidence(map[string]any{"model": util.ImageModelGPTOfficial}, service.Sub2APIBinding{}, "submitted")
	evidence["upstream_task_id"] = "saved-task"
	updated, err := sub2APIUpdateBillingEvidence(evidence, map[string]any{"credits_cost": 0, "data": []map[string]any{{"b64_json": sub2APITestPNGBase64}}})
	if err != nil || updated["cost_status"] != "pending" {
		t.Fatalf("saved task without terminal state became confirmed: %#v err=%v", updated, err)
	}
}

func TestSub2APIBillingNestedTaskStateOverridesWrapperSuccess(t *testing.T) {
	for _, state := range []string{"processing", ""} {
		t.Run("task state "+state, func(t *testing.T) {
			app := &App{}
			evidence := app.newImageBillingEvidence(map[string]any{"model": util.ImageModelGPTOfficial}, service.Sub2APIBinding{}, "submitted")
			evidence["upstream_task_id"] = "saved-task"
			result := map[string]any{"status": "success", "data": map[string]any{"task_id": "saved-task", "status": state, "credits_cost": 0}}
			updated, err := sub2APIUpdateBillingEvidence(evidence, result)
			if err != nil || updated["cost_status"] != "pending" || sub2APIImageTaskStatus(result) != state {
				t.Fatalf("wrapper success overrode running/unknown task state: %#v err=%v", updated, err)
			}
		})
	}
}

func TestSub2APIBillingResolverProcessingZeroThenCompletedMissing(t *testing.T) {
	var requests atomic.Int32
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/tasks/saved-task" {
			t.Errorf("unexpected resolver request: %s %s", r.Method, r.URL)
		}
		task := map[string]any{"id": "saved-task", "status": "completed"}
		if requests.Add(1) == 1 {
			task["status"], task["credits_cost"] = "processing", 0
		}
		util.WriteJSON(w, http.StatusOK, map[string]any{"code": 200, "data": task})
	}))
	defer gateway.Close()
	binding := service.Sub2APIBinding{OwnerID: "owner", SessionToken: "session", APIKey: "key", GatewayBaseURL: gateway.URL}
	app := &App{sub2Bindings: newHTTPBillingBindingStore(t)}
	if err := app.sub2Bindings.Save(binding); err != nil {
		t.Fatal(err)
	}
	evidence := app.newImageBillingEvidence(map[string]any{"model": util.ImageModelGPTOfficial}, binding, "submitted")
	evidence["upstream_task_id"] = "saved-task"
	for attempt := 0; attempt < 2; attempt++ {
		var err error
		evidence, err = app.resolveImageBillingCost(context.Background(), evidence)
		if err != nil || evidence["cost_status"] != "pending" {
			t.Fatalf("attempt %d confirmed provisional/missing zero: %#v err=%v", attempt, evidence, err)
		}
	}
	if _, exists := evidence["credits_cost"]; exists || requests.Load() != 2 {
		t.Fatalf("resolver retained provisional zero: %#v requests=%d", evidence, requests.Load())
	}
}

func TestSub2APIBillingPollProcessingZeroThenCompletedMissing(t *testing.T) {
	var gets atomic.Int32
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/tasks/actual-task" {
			t.Errorf("unexpected poll: %s %s", r.Method, r.URL)
		}
		task := map[string]any{"id": "actual-task", "status": "completed", "result": map[string]any{"images": []map[string]any{{"b64_json": sub2APITestPNGBase64}}}}
		if gets.Add(1) == 1 {
			task["status"], task["credits_cost"] = "processing", 0
			delete(task, "result")
		}
		util.WriteJSON(w, http.StatusOK, map[string]any{"code": 200, "data": task})
	}))
	defer gateway.Close()
	app := &App{engine: &protocol.Engine{Config: testSub2APIImageConfig{root: t.TempDir()}}}
	payload := map[string]any{"model": util.ImageModelGPTOfficial}
	pendingZeroSeen := false
	payload["billing_evidence_callback"] = func(items []map[string]any) error {
		if items[0]["cost_status"] == "confirmed" {
			t.Error("provisional/missing cost was persisted as confirmed")
		}
		if credits, ok := sub2APINumber(items[0]["credits_cost"]); ok && credits == 0 {
			pendingZeroSeen = true
		}
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	result, err := app.callSub2APIImageBatchesWithBinding(ctx, service.Identity{}, payload, service.Sub2APIBinding{OwnerID: "owner", SessionToken: "session", APIKey: "key", GatewayBaseURL: gateway.URL}, func(context.Context, map[string]any) (map[string]any, error) {
		return map[string]any{"data": []map[string]any{{"id": "actual-task", "status": "submitted"}}}, nil
	})
	evidence := util.AsMapSlice(result["billing_evidence"])
	if err != nil || gets.Load() != 2 || !pendingZeroSeen || len(evidence) != 1 || evidence[0]["upstream_task_id"] != "actual-task" || evidence[0]["cost_status"] != "pending" {
		t.Fatalf("poll result=%#v err=%v gets=%d pendingZero=%v", result, err, gets.Load(), pendingZeroSeen)
	}
	if _, exists := evidence[0]["credits_cost"]; exists {
		t.Fatalf("terminal missing cost retained provisional zero: %#v", evidence)
	}
	if _, exists := result["external_billing_consumed_amount"]; exists {
		t.Fatalf("terminal missing cost produced total: %#v", result)
	}
}

func TestSub2APIBridgeTerminalImageUsesReceiptWithoutPolling(t *testing.T) {
	app := &App{engine: &protocol.Engine{Config: testSub2APIImageConfig{root: t.TempDir()}}}
	for _, tc := range []struct {
		name    string
		credits any
		status  string
	}{{"confirmed", "1.5", "confirmed"}, {"pending", nil, "pending"}} {
		t.Run(tc.name, func(t *testing.T) {
			body := map[string]any{"studio_receipt": "apimart.image.v1", "task_id": "upstream-task", "account_id": "17", "status": "completed", "data": []map[string]any{{"b64_json": sub2APITestPNGBase64}}}
			if tc.credits != nil {
				body["credits_cost"] = tc.credits
			}
			result, err := app.formatSub2APIImageResult(context.Background(), body, service.Identity{}, map[string]any{"model": util.ImageModelGPTOfficial}, service.Sub2APIBinding{SystemDefault: true, OwnerID: "owner"})
			if err != nil {
				t.Fatal(err)
			}
			rows := util.AsMapSlice(result["billing_evidence"])
			if len(rows) != 1 || rows[0]["upstream_task_id"] != "upstream-task" || rows[0]["account_id"] != "17" || rows[0]["cost_status"] != tc.status {
				t.Fatalf("wrong evidence: %#v", rows)
			}
		})
	}
}

func TestSub2APIBillingSynchronousImageCreditsStillConfirmed(t *testing.T) {
	for _, raw := range []any{0.0, "1.5"} {
		t.Run(fmt.Sprint(raw), func(t *testing.T) {
			app := &App{engine: &protocol.Engine{Config: testSub2APIImageConfig{root: t.TempDir()}}}
			result, err := app.formatSub2APIImageResult(context.Background(), map[string]any{"credits_cost": raw, "data": []map[string]any{{"id": "plain-image-id", "b64_json": sub2APITestPNGBase64}}}, service.Identity{}, map[string]any{"model": util.ImageModelGPTOfficial}, service.Sub2APIBinding{})
			evidence := util.AsMapSlice(result["billing_evidence"])
			if err != nil || len(evidence) != 1 || evidence[0]["upstream_task_id"] != "" || evidence[0]["cost_status"] != "confirmed" || evidence[0]["submission_status"] != "unknown" {
				t.Fatalf("synchronous image result=%#v err=%v", result, err)
			}
			if _, exists := result["external_billing_consumed_amount"]; !exists {
				t.Fatalf("synchronous confirmed credits lost: %#v", result)
			}
		})
	}
}
