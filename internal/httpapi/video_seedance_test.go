package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"chatgpt2api/internal/imagestore"
	"chatgpt2api/internal/protocol"
	"chatgpt2api/internal/service"
	"chatgpt2api/internal/util"
)

func TestSub2APISeedancePayloadContracts(t *testing.T) {
	image := protocol.UploadedImage{ContentType: "image/png", Data: []byte("data")}
	for _, tc := range []struct {
		model, resolution string
		duration          int
		v2                bool
	}{
		{"doubao-seedance-2-0-260128", "4k", 4, false},
		{"doubao-seedance-2-0-fast-260128", "480p", -1, false},
		{"doubao-seedance-2-0-mini-260615", "720p", 15, false},
		{"doubao-seedance-2-5-260628", "1080p", 30, false},
		{"sd_2.0_special", "2k", 4, true},
		{"sd_2.0_fast_special", "720p", 5, true},
		{"sd_2.0_mini_special", "720p", 5, true},
		{"sd_2.5_flash_special", "720p", 15, true},
		{"sd_2.5_special_v1", "1080p", 15, true},
		{"sd_2.5_ORelay_special", "1080p", 15, true},
	} {
		t.Run(tc.model, func(t *testing.T) {
			input := map[string]any{"model": tc.model, "prompt": "waves", "duration": tc.duration, "resolution": tc.resolution, "aspect_ratio": "21:9", "output_format": "mov", "enhance_prompt": true}
			want := map[string]any{"model": tc.model, "duration": tc.duration, "resolution": tc.resolution, "generate_audio": false}
			if tc.v2 {
				refs := []string{"https://cdn.example/one?a=b", "https://cdn.example/two?a=b"}
				input["video_reference_image_urls"] = refs
				want["prompt"], want["aspect_ratio"], want["reference_images"] = "waves", "21:9", refs
			} else {
				input["images"] = []protocol.UploadedImage{image}
				want["ratio"] = "21:9"
				want["content"] = []map[string]any{{"type": "text", "text": "waves"}, {"type": "image_url", "role": "reference_image", "image_url": map[string]string{"url": "data:image/png;base64,ZGF0YQ=="}}}
				if tc.model == "doubao-seedance-2-5-260628" {
					want["output_format"] = "mov"
				}
			}
			got, err := sub2APIVideoPayload(input)
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("payload = %#v, %v; want %#v", got, err, want)
			}
		})
	}
	for _, input := range []map[string]any{
		{"model": "sd_2.5_flash_special", "duration": 30},
		{"model": "sd_2.5_flash_special", "duration": -1},
		{"model": "doubao-seedance-2-0-mini-260615", "resolution": "4k"},
		{"model": "doubao-seedance-2-0-fast-260128", "images": make([]protocol.UploadedImage, 10)},
		{"model": "sd_2.5_orelay_special"},
		{"model": "doubao-seedance-2-5-4k-input"},
	} {
		if _, err := sub2APIVideoPayload(input); err == nil {
			t.Fatalf("invalid payload accepted: %#v", input)
		}
	}
}

func TestSub2APISeedanceCreationTaskRoutes(t *testing.T) {
	for _, tc := range []struct{ model, prefix, wantPath, completion string }{
		{"doubao-seedance-2-5-260628", "", "/v1/contents/generations/tasks", `{"status":"succeeded","id":"seedance-1","content":{"video_url":"https://cdn.example/video.mp4","last_frame_url":"https://cdn.example/still.png"}}`},
		{"sd_2.5_ORelay_special", "/v1/", "/v2/model-center/tasks", `{"status":"completed","id":"seedance-1","result_url":"https://cdn.example/video.mp4"}`},
	} {
		t.Run(tc.model, func(t *testing.T) {
			app := newTestApp(t)
			defer app.Close()
			var creates, polls atomic.Int32
			gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer video-key" || r.Header.Get("X-Sub2API-Studio-Secret") != "" {
					t.Error("unexpected upstream auth")
				}
				switch r.Method + " " + r.URL.Path {
				case "POST " + tc.wantPath:
					creates.Add(1)
					var body map[string]any
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["model"] != tc.model || body["resolution"] != "720p" {
						t.Errorf("unexpected request: %#v %v", body, err)
					}
					if tc.wantPath == "/v2/model-center/tasks" {
						if len(r.Header.Get("Idempotency-Key")) != 64 || body["aspect_ratio"] != "9:16" || body["duration"] != float64(4) || body["output_format"] != nil {
							t.Errorf("invalid V2 request: %#v", body)
						}
					} else if r.Header.Get("Idempotency-Key") != "" || body["ratio"] != "9:16" || body["duration"] != float64(-1) || body["output_format"] != "mov" {
						t.Errorf("invalid Ark request: %#v", body)
					}
					_, _ = w.Write([]byte(`{"id":"seedance-1"}`))
				case "GET " + tc.wantPath + "/seedance-1":
					polls.Add(1)
					_, _ = w.Write([]byte(tc.completion))
				default:
					t.Errorf("unexpected request: %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer gateway.Close()
			identity, session := seedanceTestSession(t, app, gateway.URL+tc.prefix)
			duration := "4"
			if tc.wantPath != "/v2/model-center/tasks" {
				duration = "-1"
			}
			body := `{"client_task_id":"video-1","prompt":"waves","model":"` + tc.model + `","duration":` + duration + `,"aspect_ratio":"9:16","output_format":"mov"}`
			for range 2 {
				res := seedanceTestSubmit(app, session, body)
				if res.Code != http.StatusOK {
					t.Fatalf("submit = %d %s", res.Code, res.Body)
				}
			}
			waitForHTTPTestCondition(t, func() bool {
				task, _ := app.tasks.GetTask(identity, "video-1")
				if task["status"] == service.TaskStatusError {
					t.Fatalf("task failed: %#v", task)
				}
				if task["status"] != service.TaskStatusSuccess {
					return false
				}
				if data := util.AsMapSlice(task["data"]); len(data) != 1 || data[0]["video_url"] != "https://cdn.example/video.mp4" {
					t.Fatalf("invalid output: %#v", task)
				}
				return true
			})
			if creates.Load() != 1 || polls.Load() != 1 {
				t.Fatalf("creates = %d, polls = %d", creates.Load(), polls.Load())
			}
		})
	}
}

func TestSub2APISeedanceRejectsBeforeStudioReservation(t *testing.T) {
	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer upstream.Close()
	app := newIndependentTestApp(t, upstream.URL, "fixture-secret", upstream.URL)
	defer app.Close()
	identity, session := seedanceTestSession(t, app, upstream.URL)
	res := seedanceTestSubmit(app, session, `{"client_task_id":"blocked-1","prompt":"waves","model":"doubao-seedance-2-5-260628"}`)
	if res.Code != http.StatusBadRequest || hits.Load() != 0 {
		t.Fatalf("response=%d %s, remote calls=%d", res.Code, res.Body, hits.Load())
	}
	if _, ok := app.tasks.GetTask(identity, "blocked-1"); ok {
		t.Fatal("blocked request created a task")
	}
}

func TestSub2APISeedanceV2SignsOnlyAuthorizedImages(t *testing.T) {
	storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			t.Errorf("reference signing should not fetch the object: %s", r.Method)
		}
	}))
	defer storage.Close()
	t.Setenv(imagestore.EnvImageStorageBackend, "cos")
	t.Setenv(imagestore.EnvImageObjectStorageEndpoint, storage.URL)
	t.Setenv(imagestore.EnvImageObjectStorageRegion, "ap-guangzhou")
	t.Setenv(imagestore.EnvImageObjectStorageBucket, "bucket")
	t.Setenv(imagestore.EnvImageObjectStorageAccessKeyID, "fixture-ak")
	t.Setenv(imagestore.EnvImageObjectStorageSecretKey, "fixture-sk")
	t.Setenv(imagestore.EnvImageObjectStorageForcePath, "true")
	app := newTestApp(t)
	defer app.Close()
	identity, _ := seedanceTestSession(t, app, "https://gateway.example")
	var buf bytes.Buffer
	if err := encodeHTTPTestPNG(&buf); err != nil {
		t.Fatal(err)
	}
	store := func(owner string) service.CanvasImageRef {
		t.Helper()
		item, err := app.images.StoreUploadedImage("http://example.com", service.UploadedManagedImage{
			Filename: "seedance-image.png", ContentType: "image/png", Data: buf.Bytes(),
		}, owner, "Fixture", service.ImageVisibilityPrivate)
		if err != nil || util.Clean(item["path"]) == "" {
			t.Fatalf("store reference: %v; %v", item, err)
		}
		return service.CanvasImageRef{Path: util.Clean(item["path"])}
	}
	options := service.VideoGenerationOptions{Duration: 5}
	ref := store(identityScope(identity))
	if _, err := app.prepareSub2APIVideoInputs(identity, "sd_2.5_flash_special", []service.CanvasImageRef{ref}, &options, nil); err != nil {
		t.Fatal(err)
	}
	if refs := options.ReferenceImageURLs; len(refs) != 1 || !strings.HasPrefix(refs[0], storage.URL+"/bucket/"+ref.Path+"?") || !strings.Contains(refs[0], "X-Amz-Signature=") {
		t.Fatalf("reference was not signed: %v", refs)
	}
	options = service.VideoGenerationOptions{Duration: 5}
	if _, err := app.prepareSub2APIVideoInputs(identity, "sd_2.5_flash_special", []service.CanvasImageRef{store("another-owner")}, &options, nil); err == nil || len(options.ReferenceImageURLs) != 0 {
		t.Fatal("signed a reference belonging to another user")
	}
}

func TestSub2APISeedancePollStopsAndDoesNotRepost(t *testing.T) {
	for _, terminal := range []string{`{"status":"expired","id":"seedance-1"}`, `{"status":"succeeded","id":"seedance-1","content":{"last_frame_url":"https://cdn.example/still.png"}}`, `{"status":"succeeded","id":"other-task"}`} {
		var creates, polls atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost {
				creates.Add(1)
				_, _ = w.Write([]byte(`{"id":"seedance-1"}`))
			} else {
				polls.Add(1)
				_, _ = w.Write([]byte(terminal))
			}
		}))
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_, err := (&App{}).callSub2APIVideoGeneration(ctx, map[string]any{"model": "doubao-seedance-2-0-260128", "prompt": "waves"}, service.Sub2APIBinding{APIKey: "key", GatewayBaseURL: upstream.URL})
		cancel()
		upstream.Close()
		if err == nil || protocolErrorHTTPStatus(err) != http.StatusBadGateway || creates.Load() != 1 || polls.Load() != 1 {
			t.Fatalf("terminal = %s, err = %v, creates = %d, polls = %d", terminal, err, creates.Load(), polls.Load())
		}
	}
}

func TestSub2APISeedanceCatalogUsesOnlyQuotedSpecs(t *testing.T) {
	const native = "doubao-seedance-2-0-fast-260128"
	const special = "sd_2.5_ORelay_special"
	row := func(model, provider, res, status string, reference bool) map[string]any {
		return map[string]any{"model": model, "provider": provider, "resolution": res, "quote_status": status, "has_reference_video": reference}
	}
	items := seedanceModelOptionsFromPrices(map[string]any{"items": []map[string]any{
		row(native, "3zapi", "480p", "quoted", false), row(native, "3zapi", "720p", "unquotable", false),
		row(native, "3zapi", "4k", "quoted", false), row(native, "3zapi_v2", "720p", "quoted", false),
		row(special, "3zapi_v2", "1080P", "quoted", false), row(special, "3zapi_v2", "720p", "quoted", true),
		row("arbitrary-alias", "3zapi", "720p", "quoted", false),
	}})
	want := map[string][]string{native: {"480p"}, special: {"1080p"}}
	got := map[string][]string{}
	for _, item := range items {
		if item.Kind != "video" || !item.Enabled {
			t.Fatalf("incorrect video item: %#v", item)
		}
		got[item.ID] = item.VideoResolutions
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("models = %#v, want %#v", got, want)
	}
}

func seedanceTestSession(t *testing.T, app *App, gateway string) (service.Identity, string) {
	t.Helper()
	owner := service.AuthOwner{ID: "sub2api:42", Name: "Seedance", Provider: service.AuthProviderSub2API}
	_, session, err := app.auth.UpsertSub2APISession(owner)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.sub2Bindings.Save(service.Sub2APIBinding{OwnerID: owner.ID, Sub2APIUserID: "42", SessionToken: "session", APIKey: "video-key", GatewayBaseURL: gateway}); err != nil {
		t.Fatal(err)
	}
	return service.Identity{ID: owner.ID, Name: owner.Name, Role: service.AuthRoleUser, Provider: owner.Provider}, session
}

func seedanceTestSubmit(app *App, session, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/creation-tasks/video-generations", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+session)
	res := httptest.NewRecorder()
	app.Handler().ServeHTTP(res, req)
	return res
}
