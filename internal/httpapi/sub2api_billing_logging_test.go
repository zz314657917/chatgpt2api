package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"chatgpt2api/internal/protocol"
	"chatgpt2api/internal/service"
	"chatgpt2api/internal/util"
)

func TestSub2APIBillingAuditCaptureExcludesExecutionCallbacks(t *testing.T) {
	for _, typedNil := range []bool{false, true} {
		name := "callback"
		if typedNil {
			name = "typed nil callback"
		}
		t.Run(name, func(t *testing.T) {
			invoked := false
			var callback func([]map[string]any) error
			if !typedNil {
				callback = func([]map[string]any) error {
					invoked = true
					return nil
				}
			}
			payload := map[string]any{
				"model":                     util.ImageModelGPTOfficial,
				"n":                         1,
				"billing_evidence_callback": callback,
				"image_output_callback":     func([]map[string]any) {},
				protocol.ImageOutputSlotAcquirerPayloadKey: func(context.Context, int) (func(), error) {
					return func() {}, nil
				},
			}
			capture := payloadAuditCapture(payload)
			args := util.StringMap(capture.args)
			if len(args) != 2 || args["model"] != util.ImageModelGPTOfficial || args["n"] != 1 {
				t.Fatalf("execution callback entered audit capture or ordinary arguments disappeared: %#v", args)
			}
			encoded, err := json.Marshal(capture.args)
			if err != nil || strings.Contains(string(encoded), "callback") {
				t.Fatalf("audit capture is not safe to persist: %s err=%v", encoded, err)
			}
			if _, ok := payload["billing_evidence_callback"].(func([]map[string]any) error); !ok || invoked {
				t.Fatal("audit capture removed or invoked the execution callback")
			}
		})
	}
}

func TestSub2APIBillingCallbackDoesNotPreventCallLogPersistence(t *testing.T) {
	for _, failed := range []bool{false, true} {
		name, suffix, outcome, status := "success", "调用完成", "success", http.StatusOK
		if failed {
			name, suffix, outcome, status = "failure", "调用失败", "failed", http.StatusBadGateway
		}
		t.Run(name, func(t *testing.T) {
			app := newTestApp(t)
			defer app.Close()
			payload := map[string]any{
				"model":                     util.ImageModelGPTOfficial,
				"n":                         1,
				"billing_evidence_callback": func([]map[string]any) error { return nil },
			}
			failure := &protocol.ImageGenerationError{
				Message: "controlled image failure", StatusCode: http.StatusBadGateway,
				Type: "server_error", Code: "upstream_error",
			}
			_, err := app.runLoggedImageTask(context.Background(), service.Identity{
				ID: "logging-user", Role: service.AuthRoleUser, Name: "logging-user",
			}, payload, "/api/creation-tasks/image-generations", "文生图", func(context.Context, map[string]any) (map[string]any, error) {
				if failed {
					return nil, failure
				}
				return map[string]any{"data": []map[string]any{{"b64_json": sub2APITestPNGBase64}}}, nil
			})
			if failed && !errors.Is(err, failure) || !failed && err != nil {
				t.Fatalf("generation error changed: %v", err)
			}
			item := findLogBySummary(app.logs.Search(service.LogQuery{Limit: 10}), "文生图"+suffix)
			if item == nil {
				t.Fatal("execution callback prevented the call log from reaching SQLite storage")
			}
			detail := util.StringMap(item["detail"])
			args := util.StringMap(detail["request_args"])
			if detail["outcome"] != outcome || util.ToInt(detail["status"], 0) != status || args["model"] != util.ImageModelGPTOfficial {
				t.Fatalf("stored call log lost outcome/status/request arguments: %#v", detail)
			}
			if _, exists := args["billing_evidence_callback"]; exists {
				t.Fatalf("stored log leaked the execution callback: %#v", args)
			}
			encoded, err := json.Marshal(item)
			if err != nil || strings.Contains(string(encoded), "billing_evidence_callback") {
				t.Fatalf("stored log is not JSON-safe: %s err=%v", encoded, err)
			}
		})
	}
}
