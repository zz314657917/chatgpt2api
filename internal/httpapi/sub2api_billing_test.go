package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"chatgpt2api/internal/protocol"
	"chatgpt2api/internal/service"
	"chatgpt2api/internal/storage"
	"chatgpt2api/internal/util"
)

func newHTTPBillingBindingStore(t *testing.T) *service.Sub2APIBindingStore {
	t.Helper()
	t.Setenv("STORAGE_BACKEND", "sqlite")
	t.Setenv("DATABASE_URL", "")
	backend, err := storage.NewBackendFromEnv(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if closer, ok := backend.(interface{ Close() error }); ok {
		t.Cleanup(func() { _ = closer.Close() })
	}
	store, ok := backend.(storage.JSONDocumentBackend)
	if !ok {
		t.Fatal("test backend has no JSON document storage")
	}
	return service.NewSub2APIBindingStore(store)
}

func TestSub2APIBillingCreditsProof(t *testing.T) {
	tests := []struct {
		name   string
		result map[string]any
		want   float64
		ok     bool
	}{
		{"missing", nil, 0, false},
		{"generic cost", map[string]any{"cost": 1.5}, 0, false},
		{"nested generic cost", map[string]any{"data": map[string]any{"billing": map[string]any{"cost": 1.5}}}, 0, false},
		{"zero", map[string]any{"credits_cost": 0.0, "cost": 99}, 0, true},
		{"string zero", map[string]any{"credits_cost": "0"}, 0, true},
		{"number", map[string]any{"credits_cost": 1.1055}, .11055, true},
		{"string", map[string]any{"credits_cost": " 0.86816 "}, .086816, true},
		{"json number", map[string]any{"credits_cost": json.Number("1.5")}, .15, true},
		{"nested billing", map[string]any{"data": map[string]any{"billing": map[string]any{"credits_cost": "0"}}}, 0, true},
		{"nested result usage", map[string]any{"data": map[string]any{"result": map[string]any{"usage": map[string]any{"credits_cost": "2.5"}}}}, .25, true},
		{"single task array", map[string]any{"data": []any{map[string]any{"credits_cost": 2.5}}}, .25, true},
		{"multiple tasks are ambiguous", map[string]any{"data": []any{map[string]any{"credits_cost": 1}, map[string]any{"credits_cost": 2}}}, 0, false},
		{"null overrides nested", map[string]any{"credits_cost": nil, "billing": map[string]any{"credits_cost": 5}}, 0, false},
	}
	invalid := []any{nil, "", " ", "invalid", "NaN", "+Inf", "-Inf", "Infinity", "1e9999", "-0.1", -1, -.01, true, []any{0}, map[string]any{"cost": 0}, math.NaN(), math.Inf(1), math.Inf(-1), float32(math.Inf(1)), json.Number("NaN"), json.Number("+Inf"), json.Number("-1"), json.Number("bad")}
	for i, value := range invalid {
		tests = append(tests, struct {
			name   string
			result map[string]any
			want   float64
			ok     bool
		}{fmt.Sprintf("invalid %d", i), map[string]any{"credits_cost": value, "cost": 5}, 0, false})
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := sub2APITaskCost(tc.result)
			if ok != tc.ok || math.Abs(got-tc.want) > 1e-12 || math.IsNaN(got) || math.IsInf(got, 0) {
				t.Fatalf("cost = %v, %v; want %v, %v", got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestSub2APIBillingFormatPreservesRawZeroAndUnknown(t *testing.T) {
	for _, raw := range []any{0.0, "0", "0.86816", nil} {
		t.Run(fmt.Sprintf("%T %v", raw, raw), func(t *testing.T) {
			app := &App{}
			response := map[string]any{"status": "completed", "credits_cost": raw, "cost": 99, "prompt": "private prompt", "api_key": "private key"}
			result, err := app.formatSub2APIImageResult(context.Background(), response, service.Identity{}, map[string]any{"model": util.ImageModelGPTOfficial}, service.Sub2APIBinding{OwnerID: "actual-request-owner"})
			if err != nil {
				t.Fatal(err)
			}
			evidence := util.AsMapSlice(result["billing_evidence"])
			if len(evidence) != 1 || evidence[0]["binding_owner_id"] != "actual-request-owner" || evidence[0]["submission_status"] != "unknown" || evidence[0]["upstream_task_id"] != "" {
				t.Fatalf("evidence = %#v", evidence)
			}
			if _, exists := evidence[0]["account_id"]; exists {
				t.Fatalf("invented upstream account = %#v", evidence[0])
			}
			cost, known := sub2APITaskCost(response)
			got, exists := result["external_billing_consumed_amount"]
			if exists != known || (known && got != cost) {
				t.Fatalf("amount = %v exists=%v, cost=%v known=%v", got, exists, cost, known)
			}
			if known && !reflect.DeepEqual(evidence[0]["credits_cost"], raw) {
				t.Fatalf("raw credits changed: %#v", evidence[0])
			}
			encoded, err := json.Marshal(evidence)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(encoded), "private") {
				t.Fatalf("private response leaked: %s", encoded)
			}
		})
	}
}

func TestSub2APIBillingBatchesRequireEveryCost(t *testing.T) {
	for _, values := range [][]any{{0, "0", 0.0}, {"1.5", nil, 2.0}, {1.5, "0", 2.0}} {
		t.Run(fmt.Sprint(values), func(t *testing.T) {
			app := &App{}
			calls := 0
			result, err := app.callSub2APIImageBatches(context.Background(), service.Identity{}, map[string]any{"model": util.ImageModelGPTOfficial, "n": 3, "image_output_batch_limit": 1}, func(context.Context, map[string]any) (map[string]any, error) {
				raw := values[calls]
				calls++
				return map[string]any{"status": "completed", "credits_cost": raw}, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			evidence := util.AsMapSlice(result["billing_evidence"])
			if calls != 3 || len(evidence) != 3 {
				t.Fatalf("calls=%d evidence=%#v", calls, evidence)
			}
			amount, exists := result["external_billing_consumed_amount"]
			if values[1] == nil {
				if exists || evidence[0]["cost_status"] != "confirmed" || evidence[1]["cost_status"] != "pending" || evidence[2]["cost_status"] != "confirmed" {
					t.Fatalf("partial costs = %#v", result)
				}
			} else {
				want := 0.0
				for _, raw := range values {
					n, _ := sub2APINumber(raw)
					want += n / 10
				}
				if !exists || math.Abs(amount.(float64)-want) > 1e-12 || result["external_billing_amount_unit"] != service.ImageTaskAmountUnitAPIMartCost {
					t.Fatalf("confirmed costs = %#v, want %v", result, want)
				}
			}
		})
	}
}

func TestSub2APIBillingPartialErrorKeepsSubmittedUnknownAndUnsubmitted(t *testing.T) {
	for _, withReceipt := range []bool{false, true} {
		t.Run(fmt.Sprint(withReceipt), func(t *testing.T) {
			app := &App{}
			calls := 0
			var persisted []map[string]any
			payload := map[string]any{
				"model": util.ImageModelGPTOfficial, "n": 3, "image_output_batch_limit": 1,
				"payer_user_id": "payer-is-not-credential-owner",
				"billing_evidence_callback": func(items []map[string]any) error {
					persisted = sub2APICloneBillingEvidence(items)
					return nil
				},
			}
			upstreamErr := errors.New("private full upstream response")
			binding := service.Sub2APIBinding{OwnerID: "request-owner", Sub2APIUserID: "gateway-user"}
			result, err := app.callSub2APIImageBatchesWithBinding(context.Background(), service.Identity{}, payload, binding, func(context.Context, map[string]any) (map[string]any, error) {
				calls++
				if calls == 1 {
					return map[string]any{"status": "completed", "credits_cost": 0}, nil
				}
				if withReceipt {
					return map[string]any{"task_id": "actual-task", "account_id": "actual-upstream-account", "credits_cost": "1.5", "raw": "private"}, upstreamErr
				}
				return nil, upstreamErr
			})
			if !errors.Is(err, upstreamErr) || calls != 2 {
				t.Fatalf("calls=%d err=%v", calls, err)
			}
			evidence := util.AsMapSlice(result["billing_evidence"])
			if len(evidence) != 3 || !reflect.DeepEqual(evidence, persisted) || evidence[0]["credits_cost"] != 0 || evidence[2]["submission_status"] != "unsubmitted" {
				t.Fatalf("partial evidence = %#v, persisted=%#v", evidence, persisted)
			}
			status := "unknown"
			if withReceipt {
				status = "submitted"
				if evidence[1]["account_id"] != "actual-upstream-account" {
					t.Fatalf("account = %#v", evidence[1])
				}
			} else if _, exists := evidence[1]["account_id"]; exists {
				t.Fatalf("invented account = %#v", evidence[1])
			}
			if evidence[1]["submission_status"] != status || evidence[1]["binding_owner_id"] != "request-owner" {
				t.Fatalf("failed batch = %#v", evidence[1])
			}
			if _, exists := result["external_billing_consumed_amount"]; exists {
				t.Fatalf("partial total must remain unknown: %#v", result)
			}
			raw, _ := json.Marshal(evidence)
			if strings.Contains(string(raw), "private") || strings.Contains(string(raw), "payer-is-not") {
				t.Fatalf("unexpected private/account evidence: %s", raw)
			}
		})
	}
}

func TestSub2APIBillingPersistenceFailureStopsRemoteWork(t *testing.T) {
	for _, failAt := range []string{"plan", "before submit", "receipt", "poll"} {
		t.Run(failAt, func(t *testing.T) {
			var posts, gets atomic.Int32
			var receiptSaved atomic.Bool
			gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gets.Add(1)
				if !receiptSaved.Load() || r.Method != http.MethodGet || r.URL.Path != "/v1/tasks/saved-task" {
					t.Errorf("poll before durable receipt or unexpected request: %s %s", r.Method, r.URL.Path)
				}
				util.WriteJSON(w, http.StatusOK, map[string]any{"status": "processing", "credits_cost": 0})
			}))
			defer gateway.Close()
			app := &App{}
			saveErr := errors.New("storage unavailable")
			saves := 0
			payload := map[string]any{"model": util.ImageModelGPTOfficial, "n": 2, "image_output_batch_limit": 1}
			payload["billing_evidence_callback"] = func(items []map[string]any) error {
				saves++
				item := items[0]
				_, creditsSeen := item["credits_cost"]
				shouldFail := failAt == "plan" && saves == 1 ||
					failAt == "before submit" && item["submission_status"] == "unknown" ||
					failAt == "receipt" && item["submission_status"] == "submitted" ||
					failAt == "poll" && creditsSeen
				if shouldFail {
					return saveErr
				}
				if item["upstream_task_id"] == "saved-task" {
					receiptSaved.Store(true)
				}
				return nil
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			result, err := app.callSub2APIImageBatchesWithBinding(ctx, service.Identity{}, payload, service.Sub2APIBinding{OwnerID: "request-owner", SessionToken: "session", GatewayBaseURL: gateway.URL, APIKey: "key"}, func(context.Context, map[string]any) (map[string]any, error) {
				posts.Add(1)
				return map[string]any{"task_id": "saved-task"}, nil
			})
			if !errors.Is(err, saveErr) || len(util.AsMapSlice(result["billing_evidence"])) != 2 {
				t.Fatalf("err=%v result=%#v", err, result)
			}
			wantPosts, wantGets := int32(1), int32(0)
			if failAt == "plan" || failAt == "before submit" {
				wantPosts = 0
			}
			if failAt == "poll" {
				wantGets = 1
			}
			if posts.Load() != wantPosts || gets.Load() != wantGets {
				t.Fatalf("posts=%d gets=%d, want %d %d", posts.Load(), gets.Load(), wantPosts, wantGets)
			}
		})
	}
}

func TestSub2APIBillingPersistsCompletedCostBeforeNextSubmit(t *testing.T) {
	var savedFirst atomic.Bool
	var polls atomic.Int32
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		polls.Add(1)
		util.WriteJSON(w, http.StatusOK, map[string]any{"status": "completed", "credits_cost": "0", "result": map[string]any{"images": []map[string]any{{"b64_json": sub2APITestPNGBase64}}}})
	}))
	defer gateway.Close()
	app := &App{engine: &protocol.Engine{Config: testSub2APIImageConfig{root: t.TempDir()}}}
	payload := map[string]any{"model": util.ImageModelGPTOfficial, "n": 2, "image_output_batch_limit": 1}
	payload["billing_evidence_callback"] = func(items []map[string]any) error {
		if items[0]["cost_status"] == "confirmed" {
			savedFirst.Store(true)
		}
		return nil
	}
	calls := 0
	result, err := app.callSub2APIImageBatchesWithBinding(context.Background(), service.Identity{}, payload, service.Sub2APIBinding{OwnerID: "owner", SessionToken: "session", GatewayBaseURL: gateway.URL, APIKey: "key"}, func(context.Context, map[string]any) (map[string]any, error) {
		calls++
		if calls == 2 {
			if !savedFirst.Load() {
				t.Fatal("next submit preceded durable completed credits")
			}
			return map[string]any{"credits_cost": 0, "data": []map[string]any{{"b64_json": sub2APITestPNGBase64}}}, nil
		}
		return map[string]any{"task_id": "first-task"}, nil
	})
	if err != nil || calls != 2 || polls.Load() != 1 || result["external_billing_consumed_amount"] != 0.0 {
		t.Fatalf("calls=%d polls=%d err=%v result=%#v", calls, polls.Load(), err, result)
	}
}

func TestSub2APIBillingResolverUsesSavedIdentityOnly(t *testing.T) {
	var requests atomic.Int32
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != http.MethodGet || r.URL.Path != "/v1/tasks/saved-task" || r.Header.Get("Authorization") != "Bearer original-key" || r.URL.Query().Get("language") != "zh" {
			t.Errorf("unexpected lookup: %s %s auth=%q", r.Method, r.URL, r.Header.Get("Authorization"))
		}
		util.WriteJSON(w, http.StatusOK, map[string]any{"task_id": "saved-task", "status": "completed", "account_id": "upstream-account", "data": map[string]any{"billing": map[string]any{"credits_cost": "0"}}, "prompt": "private", "api_key": "private"})
	}))
	defer gateway.Close()
	binding := service.Sub2APIBinding{OwnerID: "request-owner", Sub2APIUserID: "gateway-user", SessionToken: "session", GatewayBaseURL: gateway.URL, APIKeyID: "original-key-id", APIKey: "original-key", GroupID: "original-group"}
	app := &App{sub2Bindings: newHTTPBillingBindingStore(t)}
	if err := app.sub2Bindings.Save(binding); err != nil {
		t.Fatal(err)
	}
	evidence := app.newImageBillingEvidence(map[string]any{"model": util.ImageModelGPTOfficial}, binding, "submitted")
	evidence["upstream_task_id"] = "saved-task"
	evidence["account_id"] = "upstream-account"
	evidence["prompt"] = "private"
	updated, err := app.resolveImageBillingCost(context.Background(), evidence)
	if err != nil || requests.Load() != 1 || updated["credits_cost"] != "0" || updated["cost_status"] != "confirmed" || updated["account_id"] != "upstream-account" {
		t.Fatalf("updated=%#v err=%v requests=%d", updated, err, requests.Load())
	}
	raw, _ := json.Marshal(updated)
	if strings.Contains(string(raw), "private") || strings.Contains(string(raw), "original-key\"") || strings.Contains(string(raw), "session\"") {
		t.Fatalf("private resolver evidence: %s", raw)
	}
	if _, exists := evidence["credits_cost"]; exists {
		t.Fatal("resolver mutated its input")
	}
}

func TestSub2APIBillingResolverRejectsMissingOrChangedIdentity(t *testing.T) {
	var requests atomic.Int32
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		util.WriteJSON(w, http.StatusOK, map[string]any{"credits_cost": 1})
	}))
	defer gateway.Close()
	for _, change := range []string{"task missing", "owner missing", "query missing", "unknown submission", "key rotation", "key id", "group", "gateway", "owner", "model missing"} {
		t.Run(change, func(t *testing.T) {
			binding := service.Sub2APIBinding{OwnerID: "owner", SessionToken: "session", GatewayBaseURL: gateway.URL, APIKey: "original-key", APIKeyID: "key-id", GroupID: "original-group"}
			app := &App{sub2Bindings: newHTTPBillingBindingStore(t)}
			if err := app.sub2Bindings.Save(binding); err != nil {
				t.Fatal(err)
			}
			evidence := app.newImageBillingEvidence(map[string]any{"model": util.ImageModelGPTOfficial}, binding, "submitted")
			evidence["upstream_task_id"] = "saved-task"
			switch change {
			case "task missing":
				delete(evidence, "upstream_task_id")
			case "owner missing":
				delete(evidence, "binding_owner_id")
			case "query missing":
				delete(evidence, "query_binding")
			case "unknown submission":
				evidence["submission_status"] = "unknown"
			case "key rotation":
				binding.APIKey = "rotated-key"
			case "key id":
				binding.APIKeyID = "another-key"
			case "group":
				binding.GroupID = "another-group"
			case "gateway":
				binding.GatewayBaseURL += "/another-gateway"
			case "owner":
				evidence["binding_owner_id"] = "payer"
			case "model missing":
				delete(evidence, "model")
			}
			if err := app.sub2Bindings.Save(binding); err != nil {
				t.Fatal(err)
			}
			if _, err := app.resolveImageBillingCost(context.Background(), evidence); err == nil {
				t.Fatalf("accepted identity change %s", change)
			}
		})
	}
	if requests.Load() != 0 {
		t.Fatalf("invalid identity performed %d queries", requests.Load())
	}
}

func TestSub2APIBillingResolverRejectsTaskOrAccountMismatch(t *testing.T) {
	for _, change := range []string{"task", "account"} {
		t.Run(change, func(t *testing.T) {
			gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				result := map[string]any{"task_id": "saved-task", "account_id": "original-account", "credits_cost": 1}
				result[map[string]string{"task": "task_id", "account": "account_id"}[change]] = "different-identity"
				util.WriteJSON(w, http.StatusOK, result)
			}))
			defer gateway.Close()
			binding := service.Sub2APIBinding{OwnerID: "owner", SessionToken: "session", GatewayBaseURL: gateway.URL, APIKey: "key"}
			app := &App{sub2Bindings: newHTTPBillingBindingStore(t)}
			if err := app.sub2Bindings.Save(binding); err != nil {
				t.Fatal(err)
			}
			evidence := app.newImageBillingEvidence(map[string]any{"model": util.ImageModelGPTOfficial}, binding, "submitted")
			evidence["upstream_task_id"], evidence["account_id"] = "saved-task", "original-account"
			updated, err := app.resolveImageBillingCost(context.Background(), evidence)
			if err == nil || updated["cost_status"] != "pending" {
				t.Fatalf("mismatch accepted: %#v err=%v", updated, err)
			}
		})
	}
}

func TestSub2APIBillingHTTPTimeoutRetainsUnknownReceipt(t *testing.T) {
	var posts atomic.Int32
	release := make(chan struct{})
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		posts.Add(1)
		<-release
	}))
	defer gateway.Close()
	app := &App{}
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	result, err := app.callSub2APIImageBatchesWithBinding(ctx, service.Identity{}, map[string]any{"model": util.ImageModelGPTOfficial, "n": 3, "image_output_batch_limit": 1}, service.Sub2APIBinding{OwnerID: "request-owner", GatewayBaseURL: gateway.URL, APIKey: "key"}, func(ctx context.Context, payload map[string]any) (map[string]any, error) {
		return app.postSub2APIJSON(ctx, service.Sub2APIBinding{GatewayBaseURL: gateway.URL, APIKey: "key"}, "images/generations", map[string]any{"model": util.ImageModelGPTOfficial})
	})
	close(release)
	evidence := util.AsMapSlice(result["billing_evidence"])
	if err == nil || posts.Load() != 1 || len(evidence) != 3 || evidence[0]["submission_status"] != "unknown" || evidence[0]["upstream_task_id"] != "" || evidence[1]["submission_status"] != "unsubmitted" || evidence[2]["submission_status"] != "unsubmitted" {
		t.Fatalf("timeout posts=%d result=%#v err=%v", posts.Load(), result, err)
	}
}

func TestSub2APIBillingResolverSystemDefaultUsesFrozenGroup(t *testing.T) {
	var requests atomic.Int32
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != http.MethodGet || r.URL.Path != "/v1/tasks/saved-task" || r.Header.Get("X-Sub2API-Group-ID") != "image-group" || r.Header.Get("X-Sub2API-Studio-User-ID") != "actual-user" || r.Header.Get("X-Sub2API-Studio-Secret") != "studio-secret" || r.Header.Get("Authorization") != "" {
			t.Errorf("unexpected frozen system request: %s %s", r.Method, r.URL)
		}
		util.WriteJSON(w, http.StatusOK, map[string]any{"status": "completed", "credits_cost": 0})
	}))
	defer gateway.Close()
	app := newIndependentTestApp(t, "", "studio-secret", gateway.URL)
	defer app.Close()
	binding := service.Sub2APIBinding{OwnerID: "actual-owner", Sub2APIUserID: "actual-user", SessionToken: "session", GatewayBaseURL: gateway.URL, APIKeyID: "saved-key-id", APIKey: "saved-key", GroupID: "key-group"}
	if err := app.sub2Bindings.Save(binding); err != nil {
		t.Fatal(err)
	}
	requestBinding := binding
	requestBinding.SystemDefault, requestBinding.GroupID = true, "image-group"
	requestBinding.APIKey, requestBinding.APIKeyID = "", ""
	evidence := app.newImageBillingEvidence(map[string]any{"model": util.ImageModelGPTOfficial}, requestBinding, "submitted")
	evidence["upstream_task_id"] = "saved-task"
	updated, err := app.resolveImageBillingCost(context.Background(), evidence)
	if err != nil || updated["cost_status"] != "confirmed" || requests.Load() != 1 {
		t.Fatalf("system lookup err=%v requests=%d result=%#v", err, requests.Load(), updated)
	}
	t.Setenv("CHATGPT2API_SUB2API_DEFAULT_IMAGE_GROUP_ID", "changed-group")
	if _, err := app.resolveImageBillingCost(context.Background(), evidence); err == nil || requests.Load() != 1 {
		t.Fatalf("changed group queried another account: requests=%d err=%v", requests.Load(), err)
	}
}

func TestSub2APIBillingOriginalTicketMultiTask(t *testing.T) {
	var calls atomic.Int32
	g := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		if json.NewDecoder(r.Body).Decode(&req) != nil || r.Method != "POST" || r.URL.Path != "/v1/images/billing-receipts/lookup" || req["receipt"] != "signed-test-ticket" || req["task_id"] != "two" || r.Header.Get("X-Sub2API-Group-ID") != "image-group" || r.Header.Get("X-Sub2API-Studio-User-ID") != "5" || r.Header.Get("X-Sub2API-Studio-Secret") != "studio-secret" {
			t.Error("wrong private receipt request")
		}
		n := calls.Add(1)
		if n == 1 {
			w.WriteHeader(404)
			return
		}
		account := "17"
		if n == 2 {
			account = "18"
		}
		util.WriteJSON(w, 200, map[string]any{"task_id": "two", "account_id": account, "status": "completed", "credits_cost": 3})
	}))
	defer g.Close()
	a := newIndependentTestApp(t, "", "studio-secret", g.URL)
	defer a.Close()
	b := service.Sub2APIBinding{OwnerID: "saved-owner", Sub2APIUserID: "5", SessionToken: "session", GatewayBaseURL: g.URL, GroupID: "original", APIKeyID: "key", APIKey: "fake"}
	if err := a.sub2Bindings.Save(b); err != nil {
		t.Fatal(err)
	}
	b.SystemDefault = true
	b.GroupID = "image-group"
	b.APIKey = ""
	b.APIKeyID = ""
	ctx := context.Background()
	result, err := a.callSub2APIImageBatchesWithBinding(ctx, service.Identity{}, map[string]any{"model": util.ImageModelGPTOfficial}, b, func(context.Context, map[string]any) (map[string]any, error) {
		return map[string]any{"studio_receipt": "apimart.image.v1", "data": []map[string]any{{"b64_json": sub2APITestPNGBase64}}, "studio_tasks": []map[string]any{{"task_id": "one", "account_id": 17, "status": "completed", "credits_cost": 1.25}, {"task_id": "two", "account_id": 17, "status": "failed", "studio_receipt_token": "signed-test-ticket"}}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	rows := util.AsMapSlice(result["billing_evidence"])
	if len(rows) != 2 || rows[0]["upstream_task_id"] != "one" || rows[0]["cost_status"] != "confirmed" || rows[1]["cost_status"] != "pending" || result["external_billing_consumed_amount"] != nil {
		t.Fatalf("partial submit evidence lost: %#v", rows)
	}
	for n := 0; n < 3; n++ {
		row, err := a.resolveImageBillingCost(ctx, rows[1])
		if n < 2 && (err == nil || row["cost_status"] == "confirmed") {
			t.Fatal("accepted missing or mismatched receipt")
		}
		if n == 2 && (err != nil || row["cost_status"] != "confirmed" || row["account_id"] != "17") {
			t.Fatalf("late receipt: %v %#v", err, row)
		}
	}
}

func TestSub2APIBillingResolverRejectsBindingChangedDuringGET(t *testing.T) {
	store := newHTTPBillingBindingStore(t)
	binding := service.Sub2APIBinding{OwnerID: "owner", SessionToken: "session", APIKey: "original"}
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		changed := binding
		changed.APIKey = "rotated"
		if err := store.Save(changed); err != nil {
			t.Error(err)
		}
		util.WriteJSON(w, http.StatusOK, map[string]any{"credits_cost": 5})
	}))
	defer gateway.Close()
	binding.GatewayBaseURL = gateway.URL
	if err := store.Save(binding); err != nil {
		t.Fatal(err)
	}
	app := &App{sub2Bindings: store}
	evidence := app.newImageBillingEvidence(map[string]any{"model": util.ImageModelGPTOfficial}, binding, "submitted")
	evidence["upstream_task_id"] = "saved-task"
	updated, err := app.resolveImageBillingCost(context.Background(), evidence)
	if err == nil || updated["cost_status"] != "pending" {
		t.Fatalf("accepted rotated credential during query: %#v err=%v", updated, err)
	}
}

func TestSub2APIBillingHTTPErrorPreservesMinimalReceipt(t *testing.T) {
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		util.WriteJSON(w, http.StatusBadGateway, map[string]any{"task_id": "actual-task", "account_id": "actual-account", "credits_cost": "0", "error": "private raw response", "prompt": "private prompt", "token": "private token"})
	}))
	defer gateway.Close()
	app := &App{}
	binding := service.Sub2APIBinding{OwnerID: "actual-owner", GatewayBaseURL: gateway.URL, APIKey: "key"}
	result, err := app.callSub2APIImageBatchesWithBinding(context.Background(), service.Identity{}, map[string]any{"model": util.ImageModelGPTOfficial}, binding, func(ctx context.Context, _ map[string]any) (map[string]any, error) {
		return app.postSub2APIJSON(ctx, binding, "images/generations", map[string]any{"model": util.ImageModelGPTOfficial})
	})
	evidence := util.AsMapSlice(result["billing_evidence"])
	if err == nil || len(evidence) != 1 || evidence[0]["upstream_task_id"] != "actual-task" || evidence[0]["account_id"] != "actual-account" || evidence[0]["credits_cost"] != "0" {
		t.Fatalf("HTTP error receipt: %#v err=%v", result, err)
	}
	raw, _ := json.Marshal(evidence)
	if strings.Contains(string(raw), "private") {
		t.Fatalf("raw upstream error entered evidence: %s", raw)
	}
}

func TestSub2APIBillingCallbackCannotMutateFrozenIdentity(t *testing.T) {
	app := &App{}
	evidence := app.newImageBillingEvidence(map[string]any{"model": util.ImageModelGPTOfficial}, service.Sub2APIBinding{OwnerID: "original-owner"}, "unknown")
	payload := map[string]any{"billing_evidence_callback": func(items []map[string]any) error {
		items[0]["binding_owner_id"] = "mutated-owner"
		util.StringMap(items[0]["query_binding"])["owner_id"] = "mutated-owner"
		return nil
	}}
	if err := sub2APIPersistBillingEvidence(payload, []map[string]any{evidence}); err != nil {
		t.Fatal(err)
	}
	if evidence["binding_owner_id"] != "original-owner" || util.StringMap(evidence["query_binding"])["owner_id"] != "original-owner" {
		t.Fatalf("callback mutated frozen identity: %#v", evidence)
	}
}
