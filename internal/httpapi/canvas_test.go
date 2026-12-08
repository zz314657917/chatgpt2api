package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"chatgpt2api/internal/backend"
	"chatgpt2api/internal/protocol"
	"chatgpt2api/internal/service"
	"chatgpt2api/internal/util"
)

func TestCanvasModelOptionsHideCodexImageRoute(t *testing.T) {
	catalogItems := canvasModelOptionsFromCatalog(map[string]any{
		"items": []map[string]any{
			{"id": util.ImageModelCodex, "name": util.ImageModelCodex, "capabilities": []string{"image"}, "enabled": true},
			{"id": util.ImageModelGPT, "name": util.ImageModelGPT, "capabilities": []string{"image"}, "enabled": true},
		},
	})
	assertCanvasModelIDs(t, catalogItems, map[string]bool{
		util.ImageModelCodex: false,
		util.ImageModelGPT:   true,
	})

	modelListItems := canvasModelOptionsFromModelList(map[string]any{
		"data": []map[string]any{
			{"id": util.ImageModelCodex},
			{"id": "remote-image"},
		},
	}, true, false)
	assertCanvasModelIDs(t, modelListItems, map[string]bool{
		util.ImageModelCodex: false,
		util.ImageModelGPT:   true,
		"remote-image":       true,
	})
}

func TestCanvasModelOptionsUseAdvertisedImageCapability(t *testing.T) {
	items := canvasModelOptionsFromCatalog(map[string]any{"items": []map[string]any{
		{"id": "remote-image-shaped", "capabilities": []string{"chat"}, "input_modalities": []string{"image"}, "enabled": true},
		{"id": "gpt-unknown-image", "enabled": true},
		{"id": "remote-renderer", "capabilities": []string{"image"}, "enabled": false},
		{"id": "remote-renderer", "capabilities": []string{"image"}, "enabled": true},
	}})
	byID := map[string]canvasModelOption{}
	for _, item := range items {
		byID[item.ID] = item
		if canvasModelAllowedForGroupMode(item, "image") {
			t.Fatalf("non-image or disabled model became selectable: %#v", item)
		}
	}
	if byID["remote-renderer"].Enabled || !canvasModelHasCapability(byID["remote-renderer"].Capabilities, "image") {
		t.Fatalf("disabled catalog model metadata was lost: %#v", byID["remote-renderer"])
	}
}

func TestSub2APICanvasImageAutoRequiresAdvertisedConcreteModel(t *testing.T) {
	for _, tc := range []struct {
		name      string
		mapped    map[string]any
		wantImage bool
	}{
		{name: "missing"},
		{name: "disabled", mapped: map[string]any{"id": util.ImageModelGPT, "capabilities": []string{"image"}, "enabled": false}},
		{name: "advertised", mapped: map[string]any{"id": util.ImageModelGPT, "capabilities": []string{"image"}, "enabled": true}, wantImage: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items := sub2APIImageCatalogOptions(canvasModelOptionsFromCatalog(map[string]any{"items": []map[string]any{
				{"id": util.ImageModelAuto, "capabilities": []string{"chat", "image"}, "enabled": true},
				tc.mapped,
			}}))
			for _, item := range items {
				if item.ID == util.ImageModelAuto {
					if got := canvasModelAllowedForGroupMode(item, "image"); got != tc.wantImage {
						t.Fatalf("auto image availability = %t, want %t: %#v", got, tc.wantImage, item)
					}
					return
				}
			}
			t.Fatal("auto chat capability should remain advertised")
		})
	}
}

func TestCanvasModelsBoundKeyCatalogStates(t *testing.T) {
	for _, tc := range []struct {
		name          string
		catalogStatus int
		catalogBody   string
		listStatus    int
		wantStatus    int
		wantError     bool
		wantItems     map[string]bool
	}{
		{name: "empty", catalogStatus: 200, catalogBody: `{"items":[]}`, listStatus: 200, wantStatus: 200, wantItems: map[string]bool{"legacy-chat": true}},
		{name: "empty null array", catalogStatus: 200, catalogBody: `{"object":"model_catalog","items":null}`, listStatus: 200, wantStatus: 200, wantItems: map[string]bool{"legacy-chat": true}},
		{name: "disabled remains disabled despite model list", catalogStatus: 200, catalogBody: `{"items":[{"id":"remote-image","capabilities":["image"],"enabled":false}]}`, listStatus: 200, wantStatus: 200, wantItems: map[string]bool{"remote-image": false, "legacy-chat": true}},
		{name: "temporary failure retains only non-image models", catalogStatus: 503, listStatus: 200, wantStatus: 200, wantError: true, wantItems: map[string]bool{"legacy-chat": true}},
		{name: "invalid catalog is not an empty success", catalogStatus: 200, catalogBody: `{"items":"wrong"}`, listStatus: 200, wantStatus: 200, wantError: true, wantItems: map[string]bool{"legacy-chat": true}},
		{name: "no readable catalog", catalogStatus: 503, listStatus: 503, wantStatus: 502, wantError: true},
		{name: "unselected key", wantStatus: 200, wantItems: map[string]bool{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := newTestApp(t)
			defer app.Close()
			var gatewayCalls int
			gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gatewayCalls++
				if r.Header.Get("Authorization") != "Bearer catalog-test-key" {
					t.Errorf("gateway request used the wrong key")
				}
				switch r.URL.Path {
				case "/model-catalog":
					w.WriteHeader(tc.catalogStatus)
					_, _ = w.Write([]byte(tc.catalogBody))
				case "/models":
					w.WriteHeader(tc.listStatus)
					_, _ = w.Write([]byte(`{"data":[{"id":"remote-image"},{"id":"unadvertised-image"},{"id":"legacy-chat"}]}`))
				case "/v1/sub2api/video/prices":
					w.WriteHeader(http.StatusNotFound)
				default:
					t.Errorf("unexpected gateway request: %s", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer gateway.Close()
			owner := service.AuthOwner{ID: "sub2api:catalog-test", Name: "Catalog Test", Provider: service.AuthProviderSub2API}
			_, token, err := app.auth.UpsertSub2APISession(owner)
			if err != nil {
				t.Fatal(err)
			}
			if tc.catalogStatus != 0 {
				binding := service.Sub2APIBinding{OwnerID: owner.ID, Sub2APIUserID: "catalog-test", SessionToken: "catalog-test-session", APIKey: "catalog-test-key", GroupID: "image-group", GatewayBaseURL: gateway.URL}
				if err := app.sub2Bindings.Save(binding); err != nil {
					t.Fatal(err)
				}
			}
			req := httptest.NewRequest(http.MethodGet, "/api/canvas/models", nil)
			req.Header.Set("Authorization", "Bearer "+token)
			res := httptest.NewRecorder()
			app.Handler().ServeHTTP(res, req)
			if res.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d: %s", res.Code, tc.wantStatus, res.Body.String())
			}
			if res.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("catalog response must not be cached: %v", res.Header())
			}
			if tc.catalogStatus == 0 && gatewayCalls != 0 {
				t.Fatalf("gateway was queried without a selected key")
			}
			if res.Code == http.StatusBadGateway {
				if !strings.Contains(res.Body.String(), canvasImageCatalogError) {
					t.Fatalf("catalog failure message missing: %s", res.Body.String())
				}
				return
			}
			assertCanvasCatalogItems(t, res, tc.wantError, tc.wantItems)
		})
	}
}

func TestLuoyeIndependentCanvasModelsDoNotBorrowImageModels(t *testing.T) {
	for _, tc := range []struct {
		name        string
		imageGroup  string
		imageStatus int
		imageItems  []map[string]any
		wantError   bool
	}{
		{name: "missing group"},
		{name: "empty group", imageGroup: "image-group", imageStatus: 200, imageItems: []map[string]any{}},
		{name: "disabled group model", imageGroup: "image-group", imageStatus: 200, imageItems: []map[string]any{{"id": "image-model", "capabilities": []string{"image"}, "enabled": false}}},
		{name: "failed group", imageGroup: "image-group", imageStatus: 503, wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				group := r.Header.Get("X-Sub2API-Group-ID")
				if group == "image-group" {
					if r.URL.Path != "/model-catalog" || tc.imageGroup == "" {
						t.Errorf("unexpected image group request: %s", r.URL.Path)
						w.WriteHeader(http.StatusNotFound)
						return
					}
					util.WriteJSON(w, tc.imageStatus, map[string]any{"items": tc.imageItems})
					return
				}
				if group != "chat-group" && group != "video-group" {
					t.Errorf("unexpected request outside configured groups: %s %s", group, r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if r.URL.Path == "/models" {
					util.WriteJSON(w, http.StatusOK, map[string]any{"data": []any{}})
					return
				}
				items := []map[string]any{
					{"id": "remote-chat", "capabilities": []string{"chat"}, "enabled": true},
					{"id": "remote-video", "capabilities": []string{"video"}, "enabled": true},
					{"id": "cross-group-image", "capabilities": []string{"image"}, "enabled": true},
				}
				util.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
			}))
			defer gateway.Close()
			bridge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/internal/redeem":
					util.WriteJSON(w, http.StatusOK, map[string]any{"code": 0, "data": map[string]any{
						"user_id": 42, "email": "catalog@example.com", "username": "Catalog Test",
						"default_chat_group": "chat-group", "default_image_group": tc.imageGroup,
						"default_video_group": "video-group", "gateway_base_url": gateway.URL,
					}})
				case "/internal/user-summary":
					util.WriteJSON(w, http.StatusOK, map[string]any{"code": 0, "data": map[string]any{"user_id": 42, "balance": 99}})
				default:
					t.Errorf("unexpected bridge request: %s", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer bridge.Close()
			app := newIndependentTestApp(t, bridge.URL+"/internal/redeem", "secret", gateway.URL)
			defer app.Close()
			t.Setenv("CHATGPT2API_SUB2API_DEFAULT_IMAGE_GROUP_ID", tc.imageGroup)
			token := launchIndependentSub2APITestSession(t, app, "launch-token")
			req := httptest.NewRequest(http.MethodGet, "/api/canvas/models", nil)
			req.Header.Set("Authorization", "Bearer "+token)
			res := httptest.NewRecorder()
			app.Handler().ServeHTTP(res, req)
			if res.Code != http.StatusOK {
				t.Fatalf("status = %d: %s", res.Code, res.Body.String())
			}
			assertCanvasCatalogItems(t, res, tc.wantError, map[string]bool{"remote-chat": true, "remote-video": true})
		})
	}
}

func assertCanvasCatalogItems(t *testing.T, res *httptest.ResponseRecorder, wantError bool, wantItems map[string]bool) {
	t.Helper()
	var catalog canvasModelCatalogResponse
	if err := json.Unmarshal(res.Body.Bytes(), &catalog); err != nil {
		t.Fatal(err)
	}
	if catalog.Items == nil || (catalog.ImageError == canvasImageCatalogError) != wantError {
		t.Fatalf("unexpected catalog: %s", res.Body.String())
	}
	if len(catalog.Items) != len(wantItems) {
		t.Fatalf("unexpected items, want %v: %s", wantItems, res.Body.String())
	}
	for _, item := range catalog.Items {
		if enabled, ok := wantItems[item.ID]; !ok || item.Enabled != enabled {
			t.Fatalf("unexpected item: %#v", item)
		}
		delete(wantItems, item.ID)
	}
}

func TestCanvasModelOptionsDoNotExposeVideoWithoutSub2APIBinding(t *testing.T) {
	modelListItems := canvasModelOptionsFromModelList(map[string]any{
		"data": []map[string]any{
			{"id": "sora-2"},
			{"id": "kling-v3-omni"},
		},
	}, true, false)

	kinds := map[string]string{}
	capabilities := map[string][]string{}
	for _, item := range modelListItems {
		kinds[item.ID] = item.Kind
		capabilities[item.ID] = item.Capabilities
	}
	for _, id := range []string{"sora-2", "kling-v3-omni"} {
		if kinds[id] == "video" {
			t.Fatalf("model %q kind = video, want non-video in %#v", id, modelListItems)
		}
		if hasCanvasTestCapability(capabilities[id], "video") {
			t.Fatalf("model %q capabilities = %#v, want no video", id, capabilities[id])
		}
	}
}

func TestCanvasModelOptionsAllowVideoForSub2APIModelList(t *testing.T) {
	modelListItems := canvasModelOptionsFromModelList(map[string]any{
		"data": []map[string]any{
			{"id": "sora-2"},
		},
	}, false, true)

	if len(modelListItems) != 1 {
		t.Fatalf("model list items = %#v", modelListItems)
	}
	if modelListItems[0].Kind != "video" || !hasCanvasTestCapability(modelListItems[0].Capabilities, "video") {
		t.Fatalf("model option = %#v, want video capability", modelListItems[0])
	}
}

func TestCanvasModelOptionsDetectVideoFromCatalogMetadata(t *testing.T) {
	catalogItems := canvasModelOptionsFromCatalog(map[string]any{
		"items": []map[string]any{
			{"id": "remote-veo", "name": "Remote VEO", "category": "video", "enabled": true},
			{"id": "remote-seedance", "name": "Remote Seedance", "mode": "text-to-video", "enabled": true},
			{"id": "remote-kling", "name": "Remote Kling", "task_types": []string{"image-to-video"}, "enabled": true},
			{"id": "remote-image", "name": "Remote Image", "type": "image_generation", "enabled": true},
			{"id": "remote-chat", "name": "Remote Chat", "model_type": "chat", "enabled": true},
		},
	})

	assertCanvasModelCapabilities(t, catalogItems, "remote-veo", "video")
	assertCanvasModelCapabilities(t, catalogItems, "remote-seedance", "video")
	assertCanvasModelCapabilities(t, catalogItems, "remote-kling", "video")
	assertCanvasModelCapabilities(t, catalogItems, "remote-image", "image")
	assertCanvasModelCapabilities(t, catalogItems, "remote-chat", "chat")
}

func TestCanvasGenerationNodeUsesMaskAsInputImageMask(t *testing.T) {
	app := newTestApp(t)
	defer app.Close()
	requests := make(chan protocol.ConversationRequest, 1)
	installHTTPTestImageStreamFunc(t, app, func(ctx context.Context, client *backend.Client, request protocol.ConversationRequest, index, total int) (<-chan protocol.ImageOutput, <-chan error) {
		requests <- request
		return httpTestImageOutputStream(request, index)
	})

	identity := service.Identity{ID: "admin", Name: "Admin", Role: service.AuthRoleAdmin, OwnerID: "admin"}
	var original bytes.Buffer
	if err := encodeHTTPTestPNG(&original); err != nil {
		t.Fatalf("encode original: %v", err)
	}
	originalItem, err := app.images.StoreUploadedImage("http://127.0.0.1:8000", service.UploadedManagedImage{
		Filename:    "source.png",
		ContentType: "image/png",
		Data:        original.Bytes(),
	}, identity.OwnerID, identity.Name, service.ImageVisibilityPrivate)
	if err != nil {
		t.Fatalf("StoreUploadedImage(original) error = %v", err)
	}
	var mask bytes.Buffer
	if err := encodeHTTPTestPNG(&mask); err != nil {
		t.Fatalf("encode mask: %v", err)
	}
	maskItem, err := app.images.StoreUploadedImage("http://127.0.0.1:8000", service.UploadedManagedImage{
		Filename:    "source_mask.png",
		ContentType: "image/png",
		Data:        mask.Bytes(),
	}, identity.OwnerID, identity.Name, service.ImageVisibilityPrivate)
	if err != nil {
		t.Fatalf("StoreUploadedImage(mask) error = %v", err)
	}

	out, err := app.ExecuteCanvasNode(context.Background(), identity, service.CanvasNodeExecution{
		RunID:    "run-mask",
		CanvasID: "canvas-mask",
		Node: service.CanvasNode{
			ID:   "generator",
			Type: service.CanvasNodeTypeImageCreate,
			Data: map[string]any{"prompt": "replace the selected area", "model": util.ImageModelGPT},
		},
		Inputs: []service.CanvasNodeInput{{
			NodeID: "mask-node",
			Output: service.CanvasNodeOutput{Images: []service.CanvasImageRef{
				{Path: util.Clean(originalItem["path"]), Name: "source.png"},
				{Path: util.Clean(maskItem["path"]), Name: "source_mask.png", Role: "mask"},
			}},
		}},
	})
	if err != nil {
		t.Fatalf("ExecuteCanvasNode() error = %v", err)
	}
	if len(out.Images) == 0 {
		t.Fatalf("ExecuteCanvasNode() output = %#v", out)
	}
	var request protocol.ConversationRequest
	select {
	case request = <-requests:
	default:
		t.Fatal("image request was not captured")
	}
	if len(request.Images) != 1 {
		t.Fatalf("request.Images length = %d, want 1", len(request.Images))
	}
	if !strings.HasPrefix(request.InputImageMask, "data:image/png;base64,") {
		t.Fatalf("InputImageMask = %q, want image data URL", request.InputImageMask)
	}
}

func assertCanvasModelIDs(t *testing.T, items []canvasModelOption, wants map[string]bool) {
	t.Helper()
	seen := map[string]bool{}
	for _, item := range items {
		seen[item.ID] = true
	}
	for id, want := range wants {
		if seen[id] != want {
			t.Fatalf("model %q presence = %v, want %v in %#v", id, seen[id], want, items)
		}
	}
}

func assertCanvasModelCapabilities(t *testing.T, items []canvasModelOption, id string, capability string) {
	t.Helper()
	for _, item := range items {
		if item.ID == id {
			if !hasCanvasTestCapability(item.Capabilities, capability) {
				t.Fatalf("model %q capabilities = %#v, want %q in %#v", id, item.Capabilities, capability, items)
			}
			return
		}
	}
	t.Fatalf("model %q not found in %#v", id, items)
}

func hasCanvasTestCapability(capabilities []string, want string) bool {
	for _, item := range capabilities {
		if item == want {
			return true
		}
	}
	return false
}
