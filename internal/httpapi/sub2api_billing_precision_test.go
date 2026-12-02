package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"chatgpt2api/internal/protocol"
	"chatgpt2api/internal/service"
	"chatgpt2api/internal/util"
)

const sub2APITestPreciseCredits = "0.123456789123456789"

func assertHTTPBillingPreciseCredits(t *testing.T, evidence map[string]any) {
	t.Helper()
	raw, ok := evidence["credits_cost"].(json.Number)
	if !ok || raw.String() != sub2APITestPreciseCredits {
		t.Fatalf("original numeric credits lost: %T %v", evidence["credits_cost"], evidence["credits_cost"])
	}
	encoded, err := json.Marshal(evidence)
	if err != nil || !strings.Contains(string(encoded), `"credits_cost":`+sub2APITestPreciseCredits) {
		t.Fatalf("serialized evidence lost precision: %s err=%v", encoded, err)
	}
}

func TestSub2APIBillingHTTPNumericCreditsPreservePrecision(t *testing.T) {
	for _, credits := range []string{
		`"credits_cost":` + sub2APITestPreciseCredits,
		`"billing":{"credits_cost":` + sub2APITestPreciseCredits + `}`,
		`"usage":{"credits_cost":` + sub2APITestPreciseCredits + `,"total_tokens":7}`,
		`"result":{"data":{"billing":{"credits_cost":` + sub2APITestPreciseCredits + `}}}`,
	} {
		t.Run(credits, func(t *testing.T) {
			gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/images/generations" {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"created":123,"data":[{"b64_json":%q,"index":2}],%s}`, sub2APITestPNGBase64, credits)
			}))
			defer gateway.Close()
			app := &App{engine: &protocol.Engine{Config: testSub2APIImageConfig{root: t.TempDir()}}}
			binding := service.Sub2APIBinding{OwnerID: "request-owner", APIKey: "key", GatewayBaseURL: gateway.URL}
			var saved map[string]any
			payload := map[string]any{"model": util.ImageModelGPTOfficial}
			payload["billing_evidence_callback"] = func(items []map[string]any) error {
				if _, exists := items[0]["credits_cost"]; exists {
					assertHTTPBillingPreciseCredits(t, items[0])
					saved = items[0]
				}
				return nil
			}
			result, err := app.callSub2APIImageBatchesWithBinding(context.Background(), service.Identity{}, payload, binding, func(ctx context.Context, request map[string]any) (map[string]any, error) {
				response, err := app.postSub2APIJSON(ctx, binding, "images/generations", map[string]any{"model": util.ImageModelGPTOfficial})
				if err == nil {
					if response["created"] != float64(123) || util.AsMapSlice(response["data"])[0]["index"] != float64(2) {
						t.Fatalf("nonbilling numeric response types changed: %#v", response)
					}
					if usage := util.StringMap(response["usage"]); len(usage) > 0 && usage["total_tokens"] != float64(7) {
						t.Fatalf("nonbilling usage number type changed: %#v", usage)
					}
				}
				return response, err
			})
			evidence := util.AsMapSlice(result["billing_evidence"])
			if err != nil || saved == nil || len(evidence) != 1 || evidence[0]["cost_status"] != "confirmed" || evidence[0]["submission_status"] != "unknown" {
				t.Fatalf("result=%#v err=%v saved=%#v", result, err, saved)
			}
			assertHTTPBillingPreciseCredits(t, evidence[0])
		})
	}
}

func TestSub2APIBillingResolverNumericCreditsPreservePrecision(t *testing.T) {
	for _, credits := range []string{
		`"credits_cost":` + sub2APITestPreciseCredits,
		`"result":{"usage":{"credits_cost":` + sub2APITestPreciseCredits + `}}`,
	} {
		t.Run(credits, func(t *testing.T) {
			gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/v1/tasks/saved-task" {
					t.Errorf("unexpected resolver request: %s %s", r.Method, r.URL)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"code":200,"data":{"id":"saved-task","status":"completed",%s}}`, credits)
			}))
			defer gateway.Close()
			binding := service.Sub2APIBinding{OwnerID: "owner", SessionToken: "session", APIKey: "key", GatewayBaseURL: gateway.URL}
			app := &App{sub2Bindings: newHTTPBillingBindingStore(t)}
			if err := app.sub2Bindings.Save(binding); err != nil {
				t.Fatal(err)
			}
			evidence := app.newImageBillingEvidence(map[string]any{"model": util.ImageModelGPTOfficial}, binding, "submitted")
			evidence["upstream_task_id"] = "saved-task"
			updated, err := app.resolveImageBillingCost(context.Background(), evidence)
			if err != nil || updated["cost_status"] != "confirmed" || updated["upstream_task_id"] != "saved-task" {
				t.Fatalf("updated=%#v err=%v", updated, err)
			}
			assertHTTPBillingPreciseCredits(t, updated)
		})
	}
}

func TestSub2APIBillingHTTPErrorNumericCreditsPreservePrecision(t *testing.T) {
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = fmt.Fprintf(w, `{"data":[{"id":"saved-task","status":"failed","credits_cost":%s,"account_id":"actual-account"}],"error":{"message":"private raw error"},"prompt":"private prompt"}`, sub2APITestPreciseCredits)
	}))
	defer gateway.Close()
	app := &App{}
	binding := service.Sub2APIBinding{OwnerID: "request-owner", APIKey: "key", GatewayBaseURL: gateway.URL}
	var saved map[string]any
	payload := map[string]any{"model": util.ImageModelGPTOfficial}
	payload["billing_evidence_callback"] = func(items []map[string]any) error {
		if _, exists := items[0]["credits_cost"]; exists {
			assertHTTPBillingPreciseCredits(t, items[0])
			saved = items[0]
		}
		return nil
	}
	result, err := app.callSub2APIImageBatchesWithBinding(context.Background(), service.Identity{}, payload, binding, func(ctx context.Context, request map[string]any) (map[string]any, error) {
		return app.postSub2APIJSON(ctx, binding, "images/generations", map[string]any{"model": util.ImageModelGPTOfficial})
	})
	evidence := util.AsMapSlice(result["billing_evidence"])
	if err == nil || saved == nil || len(evidence) != 1 || evidence[0]["upstream_task_id"] != "saved-task" || evidence[0]["account_id"] != "actual-account" || evidence[0]["cost_status"] != "confirmed" {
		t.Fatalf("error receipt result=%#v err=%v saved=%#v", result, err, saved)
	}
	assertHTTPBillingPreciseCredits(t, evidence[0])
	encoded, _ := json.Marshal(evidence)
	if strings.Contains(string(encoded), "private") {
		t.Fatalf("raw error leaked into billing evidence: %s", encoded)
	}
}

func TestSub2APIBillingHTTPNumericIDsPreserveIdentity(t *testing.T) {
	const taskID, accountID = "9007199254740993", "9007199254740995"
	for _, tc := range []struct {
		name string
		body string
		code int
	}{
		{"explicit IDs", `{"created":123,"id":42,"status":"completed","task_id":` + taskID + `,"account_id":` + accountID + `,"credits_cost":0}`, http.StatusOK},
		{"task envelope ID", `{"created":123,"id":42,"data":{"id":` + taskID + `,"status":"completed","account_id":` + accountID + `,"credits_cost":0}}`, http.StatusOK},
		{"singleton task envelope ID", `{"created":123,"id":42,"data":[{"id":` + taskID + `,"status":"completed","account_id":` + accountID + `,"credits_cost":0}]}`, http.StatusOK},
		{"error receipt IDs", `{"data":[{"id":` + taskID + `,"status":"failed","account_id":` + accountID + `,"credits_cost":0}],"error":"private raw error"}`, http.StatusBadGateway},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.code)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer gateway.Close()
			app := &App{}
			result, err := app.getSub2APIJSON(context.Background(), service.Sub2APIBinding{APIKey: "key", GatewayBaseURL: gateway.URL}, "tasks/lookup")
			if (err != nil) != (tc.code != http.StatusOK) {
				t.Fatalf("HTTP error = %v, code=%d", err, tc.code)
			}
			if tc.code == http.StatusOK {
				if result["created"] != float64(123) || result["id"] != float64(42) {
					t.Fatalf("ordinary numeric fields changed types: %#v", result)
				}
				container, idKey := result, "task_id"
				if nested := util.StringMap(result["data"]); len(nested) > 0 {
					container, idKey = nested, "id"
				} else if items := util.AsMapSlice(result["data"]); len(items) == 1 {
					container, idKey = items[0], "id"
				}
				rawTask, taskOK := container[idKey].(json.Number)
				rawAccount, accountOK := container["account_id"].(json.Number)
				if !taskOK || !accountOK || rawTask.String() != taskID || rawAccount.String() != accountID {
					t.Fatalf("numeric IDs lost original digits: %#v", container)
				}
			}
			evidence, err := sub2APIUpdateBillingEvidence(app.newImageBillingEvidence(map[string]any{"model": util.ImageModelGPTOfficial}, service.Sub2APIBinding{OwnerID: "request-owner"}, "unknown"), result)
			if err != nil || evidence["upstream_task_id"] != taskID || evidence["account_id"] != accountID || evidence["submission_status"] != "submitted" {
				t.Fatalf("identity lost in evidence: %#v err=%v", evidence, err)
			}
			saved := false
			payload := map[string]any{"billing_evidence_callback": func(items []map[string]any) error {
				saved = true
				if items[0]["upstream_task_id"] != taskID || items[0]["account_id"] != accountID {
					t.Fatalf("callback changed numeric identities: %#v", items)
				}
				return nil
			}}
			if err := sub2APIPersistBillingEvidence(payload, []map[string]any{evidence}); err != nil || !saved {
				t.Fatalf("identity receipt not persisted: %v", err)
			}
		})
	}
}

func TestSub2APIBillingHTTPOrdinaryImageIDKeepsNumberType(t *testing.T) {
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"id":9007199254740993,"billing":{"id":23,"status":"completed"},"data":[{"id":9007199254740993,"status":"completed","b64_json":%q}]}`, sub2APITestPNGBase64)
	}))
	defer gateway.Close()
	result, err := (&App{}).getSub2APIJSON(context.Background(), service.Sub2APIBinding{APIKey: "key", GatewayBaseURL: gateway.URL}, "images/lookup")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []any{result["id"], util.StringMap(result["billing"])["id"], util.AsMapSlice(result["data"])[0]["id"]} {
		if _, ok := id.(float64); !ok {
			t.Fatalf("ordinary image/metadata ID changed types: %T %v", id, id)
		}
	}
	if taskID := sub2APIImageTaskID(result); taskID != "" {
		t.Fatalf("ordinary numeric image ID became task identity: %s", taskID)
	}
}

func TestSub2APIBillingResolverNumericIDsPreserveIdentity(t *testing.T) {
	const taskID, accountID = "9007199254740993", "9007199254740995"
	for _, change := range []string{"none", "task", "account"} {
		t.Run(change, func(t *testing.T) {
			gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/v1/tasks/"+taskID {
					t.Errorf("wrong numeric task lookup identity: %s %s", r.Method, r.URL)
				}
				task, account := taskID, accountID
				if change == "task" {
					task = "9007199254740992"
				} else if change == "account" {
					account = "9007199254740996"
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"data":{"id":%s,"status":"completed","account_id":%s,"credits_cost":0}}`, task, account)
			}))
			defer gateway.Close()
			binding := service.Sub2APIBinding{OwnerID: "owner", SessionToken: "session", APIKey: "key", GatewayBaseURL: gateway.URL}
			app := &App{sub2Bindings: newHTTPBillingBindingStore(t)}
			if err := app.sub2Bindings.Save(binding); err != nil {
				t.Fatal(err)
			}
			evidence := app.newImageBillingEvidence(map[string]any{"model": util.ImageModelGPTOfficial}, binding, "submitted")
			evidence["upstream_task_id"], evidence["account_id"] = taskID, accountID
			updated, err := app.resolveImageBillingCost(context.Background(), evidence)
			if (err != nil) != (change != "none") || updated["upstream_task_id"] != taskID || updated["account_id"] != accountID {
				t.Fatalf("numeric identity verification failed: change=%s updated=%#v err=%v", change, updated, err)
			}
			if change == "none" && updated["cost_status"] != "confirmed" {
				t.Fatalf("valid exact numeric identity not confirmed: %#v", updated)
			}
		})
	}
}
