import assert from "node:assert/strict";

import { canvasQuickImageToolModel, canvasVideoModelProfile, canvasVideoModelResolution, canvasVideoModelResolutionOptions, createEmptySmartCanvas, createGeneratorNode, createVideoItem, creationTasksToVideoAssets, normalizeCanvasVideoDuration, normalizeCanvasVideoOutputFormat, normalizeModelCatalog, normalizeSmartCanvas, resolveCanvasImageModel, toCanvasPayload } from "@/app/canvas/canvas-utils";
import type { CanvasModelOption, CreationTask } from "@/lib/api";

const seedance25 = "doubao-seedance-2-5-260628";
const seedanceSpecial = "sd_2.5_ORelay_special";
const seedanceOffer: CanvasModelOption = { id: seedance25, name: seedance25, kind: "video", video_resolutions: ["4k", "1080p", "2k"] };
assert.equal(normalizeCanvasVideoDuration(seedance25, -1), -1);
assert.equal(normalizeCanvasVideoDuration(seedance25, 31), 30);
assert.equal(normalizeCanvasVideoOutputFormat(seedance25, "mov"), "mov");
assert.equal(normalizeCanvasVideoDuration(seedanceSpecial, 30), 15);
assert.equal(normalizeCanvasVideoDuration(seedanceSpecial, -1), 4);
assert.equal(normalizeCanvasVideoOutputFormat(seedanceSpecial, "mov"), undefined);
assert.equal(canvasVideoModelProfile("sd_2.5_orelay_special"), undefined);
assert.equal(canvasVideoModelProfile("doubao-seedance-2-5-4k-input"), undefined);
assert.equal(canvasVideoModelProfile("constructor"), undefined);
assert.deepEqual(canvasVideoModelResolutionOptions(seedanceOffer).map(({ value }) => value), ["1080p", "4k"]);
assert.equal(canvasVideoModelResolution(seedanceOffer, "720p"), "1080p");
assert.equal(canvasVideoModelResolution(seedanceOffer, "4K"), "4k");

const catalog = normalizeModelCatalog([
  { id: "gpt-5.5", name: "gpt-5.5", kind: "text", capabilities: ["chat"], enabled: true },
  { id: "gpt-image-2", name: "gpt-image-2", kind: "image", capabilities: ["image"], enabled: true },
  { id: "gpt-image-2-official", name: "官方", kind: "image", capabilities: ["image"], enabled: false },
]);

assert.deepEqual(catalog.image.map((model) => model.id), ["gpt-image-2"]);
assert.equal(resolveCanvasImageModel(catalog.image, ""), "gpt-image-2");
assert.equal(resolveCanvasImageModel(catalog.image, "auto"), "");
assert.equal(resolveCanvasImageModel(catalog.image, "old-image-model"), "");
assert.equal(resolveCanvasImageModel(catalog.image, "gpt-image-2", true), "");
assert.equal(catalog.text.some((model) => model.id === "auto"), true);
assert.equal(catalog.text.some((model) => model.id === "gpt-5.5"), true);
assert.equal(catalog.text.some((model) => model.id === "gpt-5.4"), true);
assert.equal(catalog.text.some((model) => model.id === "gpt-5.4-mini"), true);
assert.equal(catalog.text.some((model) => model.id === "gpt-image-2"), false);

const emptyCatalog = normalizeModelCatalog([]);

assert.deepEqual(emptyCatalog.image, []);
assert.equal(resolveCanvasImageModel(emptyCatalog.image), "");
assert.equal(emptyCatalog.text.some((model) => model.id === "gpt-5.5"), true);

const groupedCatalog = normalizeModelCatalog([
  { id: "shared-model", name: "Shared Chat", kind: "text", capabilities: ["chat"], group_modes: ["chat"], enabled: true },
  { id: "shared-model", name: "Shared Image", kind: "image", capabilities: ["image"], group_modes: ["image"], enabled: true },
  { id: "custom-renderer", name: "Custom Renderer", kind: "image", capabilities: ["image"], group_modes: ["image"], enabled: true },
  { id: "gpt-4.1", name: "gpt-4.1", kind: "text", capabilities: ["chat"], group_modes: ["image"], enabled: true },
  { id: "grok-imagine-image-2.0", name: "grok-imagine-image-2.0", kind: "image", capabilities: ["image"], group_modes: ["image"], enabled: true },
  { id: "shared-model", name: "Shared Video", kind: "video", capabilities: ["video"], group_modes: ["video"], enabled: true },
]);

assert.equal(groupedCatalog.text.some((model) => model.id === "shared-model" && model.name === "Shared Chat"), true);
assert.equal(groupedCatalog.image.some((model) => model.id === "shared-model" && model.name === "Shared Image"), true);
assert.equal(groupedCatalog.image.some((model) => model.id === "custom-renderer"), true);
assert.equal(groupedCatalog.image.some((model) => model.id === "gpt-4.1"), false);
assert.equal(groupedCatalog.image.some((model) => model.id === "grok-imagine-image-2.0"), true);
assert.equal(groupedCatalog.video.some((model) => model.id === "shared-model" && model.name === "Shared Video"), true);

assert.equal(canvasQuickImageToolModel(groupedCatalog.image, "detail_enhance"), "shared-model");
assert.equal(canvasQuickImageToolModel(groupedCatalog.image, "background_removal"), "");
assert.equal(canvasQuickImageToolModel([...groupedCatalog.image, ...catalog.image], "background_removal"), "gpt-image-2");

const explicitOffers = normalizeModelCatalog([
  { id: "auto", name: "上游自动", kind: "image", enabled: true },
  { id: "gpt-image-2-official", name: "官方", kind: "image", enabled: true },
]).image;
assert.equal(resolveCanvasImageModel(explicitOffers, "auto"), "auto");
assert.equal(resolveCanvasImageModel(explicitOffers, "auto", true), "gpt-image-2-official");

const blankGenerator = createGeneratorNode({ x: 0, y: 0 });
const savedCanvas = toCanvasPayload({
  ...createEmptySmartCanvas(),
  nodes: [blankGenerator, { ...blankGenerator, id: "old-generator", data: { ...blankGenerator.data, model: "old-image-model" } }],
});
assert.deepEqual(normalizeSmartCanvas(savedCanvas)?.nodes.map((node) => node.data?.model), ["", "old-image-model"]);

const videoAssets = creationTasksToVideoAssets([
  {
    id: "video-task-1",
    status: "success",
    mode: "video",
    model: "doubao-seedance-2.0",
    created_at: "2026-06-24 10:00:00",
    updated_at: "2026-06-24 10:01:00",
    data: [{ video_url: "https://example.test/video.mp4", local_url: "/api/video.mp4", revised_prompt: "结果视频" }],
  },
  {
    id: "image-task-1",
    status: "success",
    mode: "generate",
    created_at: "2026-06-24 10:00:00",
    updated_at: "2026-06-24 10:01:00",
    data: [{ url: "https://example.test/image.png" }],
  },
  {
    id: "video-task-2",
    status: "error",
    mode: "video",
    created_at: "2026-06-24 10:00:00",
    updated_at: "2026-06-24 10:01:00",
    data: [{ video_url: "https://example.test/failed.mp4" }],
  },
] satisfies CreationTask[]);

assert.equal(videoAssets.length, 1);
assert.equal(videoAssets[0].task_id, "video-task-1");
assert.equal(videoAssets[0].local_url, "/api/video.mp4");
assert.equal(videoAssets[0].name, "结果视频");

const videoItem = createVideoItem(videoAssets[0], { x: 10, y: 20 });

assert.equal(videoItem.type, "result");
assert.equal(videoItem.data?.output?.videos?.[0]?.local_url, "/api/video.mp4");
assert.equal(videoItem.data?.output?.images?.length || 0, 0);
