import { useId, useRef, useState } from "react";
import { ChevronDown, ImagePlus, Images, Trash2 } from "lucide-react";
import { AuthenticatedImage } from "@/components/authenticated-image";
import { ImageCatalogStatus } from "@/components/image-catalog-status";
import { ImageModelSettingsButton } from "@/components/image-model-settings-button";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Textarea } from "@/components/ui/textarea";
import {
  cancelCreationTask,
  fetchManagedImageDetail,
  fetchManagedImages,
  imageReferenceInputLimitForCount,
  type ManagedImageSummary,
} from "@/lib/api";
import { fetchAuthenticatedImageBlob } from "@/lib/authenticated-image";
import { activePromoBatch, promoProjectWorking } from "@/lib/game-promo/batch";
import { activeStatus, parseDraft } from "@/lib/game-promo/core";
import { fileDataURL } from "@/lib/game-promo/export";
import type { useImageModelCatalog } from "@/lib/use-image-model-catalog";
import { promoID, updatePromoProject, type PromoProject } from "@/store/game-promo-projects";
import { ClickablePromoImage } from "./crop-preview";
import { promoModels } from "./promo-models";

type PromoEditorProps = {
  project: PromoProject;
  scope: string;
  busy: boolean;
  application: boolean;
  catalog: ReturnType<typeof useImageModelCatalog>;
  onChange: (fn: (project: PromoProject) => PromoProject, invalidate?: boolean) => void;
  run: (operation: () => Promise<unknown>, blocking?: boolean) => Promise<void>;
  onDraft: () => void;
};

const referencePurposes = ["风格", "游戏画面", "场景", "角色", "布局", "Logo"];
const imageTypes = "image/png,image/jpeg,image/webp";
const statusLabels: Record<string, string> = {
  submitting: "正在提交", queued: "排队中", running: "生成中", success: "已完成", error: "失败", cancelled: "已取消",
};
const labelClass = "grid min-w-0 gap-1 text-xs font-medium";
const inputClass = "h-8 min-w-0 px-2";
const selectClass = "h-8 w-full min-w-0 rounded-md border border-input bg-background px-2 text-sm";

export function PromoEditor({ project, scope, busy, application, catalog, onChange, run, onDraft }: PromoEditorProps) {
  const { imageModels, chatModels, permitsImageModel, chatAvailable, imageAvailable } = promoModels(catalog, project);
  const batch = activePromoBatch(project);
  const missingBatchModel = Boolean(batch && !imageModels.some((model) => model.id === batch.inputs.imageModel));
  const catalogUnavailable = Boolean(!catalog.loading && (catalog.error || !chatAvailable || !imageAvailable || missingBatchModel));
  const referenceLimit = Math.max(0, imageReferenceInputLimitForCount(project.imageModel, 1) - 1);
  const referenceLimitReached = project.references.length >= referenceLimit;
  const id = useId();
  const referenceUpload = useRef<HTMLInputElement>(null);
  const requestSerial = useRef(0);
  const [settingsToggle, setSettingsToggle] = useState<{ open: boolean; warning: boolean }>();
  const settingsOpen = settingsToggle?.warning === catalogUnavailable ? settingsToggle.open : catalogUnavailable;
  const [customPurposes, setCustomPurposes] = useState<Record<string, boolean>>({});
  const [library, setLibrary] = useState<{
    items: ManagedImageSummary[];
    cursors: string[];
    page: number;
    hasMore: boolean;
  } | null>(null);

  async function addReferences(files: File[]) {
    if (!files.length) return;
    if (files.some((file) => !/^image\/(png|jpeg|webp)$/.test(file.type))) throw new Error("仅支持 PNG、JPEG、WebP 图片");
    if (project.references.length + files.length > referenceLimit) throw new Error("超过参考图上限；后续设计需预留一张已确认主图");
    const references = await Promise.all(files.map(async (file) => ({
      id: promoID(), name: file.name, source: await fileDataURL(file), purpose: "风格",
    })));
    await updatePromoProject(scope, project.id, (current) => {
      if (current.references.length + references.length > imageReferenceInputLimitForCount(current.imageModel, 1) - 1) {
        throw new Error("超过参考图上限；后续设计需预留一张已确认主图");
      }
      return { ...current, references: [...current.references, ...references], copyConfirmed: false, heroApproved: undefined };
    });
  }

  async function openLibrary(page = 1) {
    const request = ++requestSerial.current;
    const cursors = page === 1 ? [""] : library?.cursors.slice(0, page);
    if (!cursors || cursors[page - 1] === undefined) return;
    const result = await fetchManagedImages({ scope: "mine", page_size: 24, cursor: cursors[page - 1] });
    if (request !== requestSerial.current) return;
    setLibrary({ items: result.items, cursors: [...cursors, result.next_cursor], page, hasMore: result.has_more });
  }

  async function importOriginal(item: ManagedImageSummary) {
    const detail = await fetchManagedImageDetail(item.path, { scope: "mine" });
    if (!detail.url) throw new Error("素材原图不可用，不能使用缩略图替代");
    const blob = await fetchAuthenticatedImageBlob(detail.url);
    await addReferences([new File([blob], detail.name || item.name, { type: blob.type })]);
  }

  function editPurpose(referenceID: string, purpose: string) {
    onChange((p) => ({ ...p, references: p.references.map((v) => v.id === referenceID ? { ...v, purpose } : v) }), true);
  }

  function editCarousel(index: number, field: "theme" | "copy", text: string) {
    onChange((p) => ({
      ...p,
      draft: { ...p.draft, carousel: p.draft.carousel.map((value, i) => i === index ? { ...value, [field]: text } : value) },
    }));
  }

  const copyVersions = [...(project.copyHistory || []), ...(project.copyTask ? [project.copyTask] : [])];
  const copyWorking = activeStatus(project.copyTask?.status);

  return <div className="@container min-w-0 space-y-3">
    <section aria-labelledby={`${id}-facts`} className="min-w-0 space-y-2 rounded-xl border p-3">
      <h2 id={`${id}-facts`} className="text-sm font-semibold">游戏资料</h2>
      <div className="grid min-w-0 gap-2 @min-[420px]:grid-cols-2">
        <label className={labelClass}>项目名称
          <Input aria-label="项目名称" className={inputClass} placeholder="仅用于管理，默认跟随游戏名" value={project.projectName ?? ""} onChange={(event) => {
            const projectName = event.target.value;
            onChange((p) => ({ ...p, projectName }));
          }} />
        </label>
        <label className={labelClass}>游戏名称
          <Input aria-label="游戏名称" className={inputClass} placeholder="填写游戏名" value={project.title} onChange={(event) => {
            const title = event.target.value;
            onChange((p) => ({ ...p, projectName: p.projectName ?? p.title, title }), true);
          }} />
        </label>
        <label className={labelClass}>游戏介绍与卖点
          <Textarea className="min-h-14 min-w-0 px-2 py-1.5" rows={2} value={project.facts} placeholder="玩法、角色、平台和已确认特色" onChange={(event) => {
            const facts = event.target.value;
            onChange((p) => ({ ...p, facts }), true);
          }} />
        </label>
        <label className={labelClass}>活动信息
          <Textarea className="min-h-14 min-w-0 px-2 py-1.5" rows={2} value={project.activity} placeholder="已确认的活动、时间和奖励（可留空）" onChange={(event) => {
            const activity = event.target.value;
            onChange((p) => ({ ...p, activity }), true);
          }} />
        </label>
      </div>
    </section>

    <section aria-labelledby={`${id}-references`} className="min-w-0 space-y-2 rounded-xl border p-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2">
          <h2 id={`${id}-references`} className="text-sm font-semibold">参考图与用途</h2>
          <span
            aria-label={`已添加 ${project.references.length} 张，最多 ${referenceLimit} 张`}
            title="预留一个位置供后续设计引用已确认的主图"
            className={`rounded-full px-2 py-0.5 text-[11px] font-medium ${project.references.length > referenceLimit ? "bg-destructive/10 text-destructive" : "bg-muted text-muted-foreground"}`}
          >{project.references.length}/{referenceLimit}</span>
        </div>
        <div className="flex flex-wrap gap-1">
          <Button type="button" size="sm" variant="outline" className="h-8 px-2 text-xs" disabled={busy || referenceLimitReached} onClick={() => referenceUpload.current?.click()}><ImagePlus className="size-3.5" />上传多图</Button>
          <Button type="button" size="sm" variant="outline" className="h-8 px-2 text-xs" disabled={busy || referenceLimitReached} onClick={() => void run(() => openLibrary(), true)}><Images className="size-3.5" />素材库原图</Button>
        </div>
      </div>
      <input ref={referenceUpload} type="file" multiple accept={imageTypes} aria-label="上传参考图" className="hidden" disabled={busy || referenceLimitReached} onChange={(event) => {
        const files = Array.from(event.target.files || []);
        event.target.value = "";
        if (files.length) void run(() => addReferences(files), true);
      }} />
      {project.references.length ? <div className="grid max-h-36 min-w-0 gap-1.5 overflow-y-auto @min-[570px]:grid-cols-2">
        {project.references.map((reference) => {
          const preset = !customPurposes[reference.id] && referencePurposes.includes(reference.purpose);
          return <div key={reference.id} className="flex min-w-0 items-center gap-1.5 rounded-lg border px-1.5 py-1">
            <div className="w-10 shrink-0 overflow-hidden rounded bg-muted"><ClickablePromoImage source={reference.source} alt={reference.name} className="h-9 w-full object-contain" /></div>
            <div className="min-w-0 flex-1">
              <p title={reference.name} className="truncate text-xs font-medium">{reference.name}</p>
              <div className="mt-0.5 flex min-w-0 items-center gap-1">
                <select className="h-6 max-w-full rounded border border-input bg-background px-0.5 text-xs" aria-label={`${reference.name}用途分类`} value={preset ? reference.purpose : "custom"} onChange={(event) => {
                  const purpose = event.target.value;
                  setCustomPurposes((current) => ({ ...current, [reference.id]: purpose === "custom" }));
                  editPurpose(reference.id, purpose === "custom" ? "" : purpose);
                }}>
                  {referencePurposes.map((purpose) => <option key={purpose} value={purpose}>{purpose}</option>)}
                  <option value="custom">自定义</option>
                </select>
                {!preset ? <Input className="h-6 min-w-0 flex-1 px-1 text-xs md:text-xs" aria-label={`${reference.name}用途`} placeholder="填写用途" value={reference.purpose} onChange={(event) => editPurpose(reference.id, event.target.value)} /> : null}
              </div>
            </div>
            <Button type="button" size="icon" variant="ghost" className="size-8 shrink-0 text-muted-foreground hover:text-destructive" aria-label={`移除参考图${reference.name}`} title={`移除${reference.name}`} onClick={() => onChange((p) => ({ ...p, references: p.references.filter((v) => v.id !== reference.id) }), true)}><Trash2 className="size-3.5" /></Button>
          </div>;
        })}
      </div> : <button type="button" disabled={busy || referenceLimitReached} onClick={() => referenceUpload.current?.click()} className="flex min-h-10 w-full flex-wrap items-center justify-center gap-x-2 rounded-lg border border-dashed px-2 py-1.5 text-xs text-muted-foreground hover:bg-accent disabled:opacity-50"><ImagePlus className="size-4" /><span>上传参考图，可多选</span><span>PNG、JPEG、WebP</span></button>}
      {project.references.length > referenceLimit ? <p className="text-xs text-destructive">参考图超出当前模型上限，请移除多余参考图。</p> : null}
      {library ? <div className="space-y-2 rounded-lg border bg-muted/20 p-2">
        <div className="flex items-center justify-between gap-2">
          <span className="text-xs font-medium">个人素材 · 第{library.page}页</span>
          <Button type="button" size="sm" variant="ghost" className="h-7 px-2" onClick={() => { requestSerial.current++; setLibrary(null); }}>关闭</Button>
        </div>
        {library.items.length ? <div className="grid max-h-52 grid-cols-[repeat(auto-fill,minmax(min(100%,82px),1fr))] gap-1.5 overflow-y-auto">
          {library.items.map((item) => <button
            type="button" disabled={busy || referenceLimitReached} key={item.path} title={item.name}
            aria-label={`添加原图${item.name}`} className="min-w-0 overflow-hidden rounded-md border bg-background text-left hover:bg-accent disabled:opacity-50"
            onClick={() => void run(() => importOriginal(item), true)}
          >
            <AuthenticatedImage loading="lazy" src={item.thumbnail_url || item.preview_url || ""} alt={item.name} className="h-14 w-full object-contain" />
            <span className="block truncate border-t px-1 py-0.5 text-[11px]">{item.name}</span>
          </button>)}
        </div> : <p className="text-xs text-muted-foreground">没有素材</p>}
        {library.page > 1 || library.hasMore ? <div className="flex flex-wrap gap-2">
          <Button type="button" size="sm" variant="outline" disabled={library.page <= 1 || busy} onClick={() => void run(() => openLibrary(library.page - 1), true)}>上一页</Button>
          <Button type="button" size="sm" variant="outline" disabled={!library.hasMore || busy} onClick={() => void run(() => openLibrary(library.page + 1), true)}>下一页</Button>
        </div> : null}
      </div> : null}
    </section>

    <section aria-label="模型设置" className="min-w-0 rounded-xl border">
      <button
        type="button" aria-expanded={settingsOpen} aria-controls={`${id}-models`}
        className="flex w-full min-w-0 items-center gap-2 rounded-xl px-3 py-2 text-left text-sm"
        onClick={() => setSettingsToggle({ open: !settingsOpen, warning: catalogUnavailable })}
      >
        <span className="shrink-0 font-semibold">模型设置</span>
        <span className={`ml-auto truncate text-xs ${catalogUnavailable ? "text-destructive" : "text-muted-foreground"}`}>{catalogUnavailable ? "请检查可用模型" : `${chatModels.find((m) => m.id === project.chatModel)?.name || project.chatModel} · ${imageModels.find((m) => m.id === project.imageModel)?.name || project.imageModel}`}</span>
        <ChevronDown className={`size-4 shrink-0 ${settingsOpen ? "rotate-180" : ""}`} />
      </button>
      <div id={`${id}-models`} hidden={!settingsOpen} className="space-y-2 px-3 pb-3">
        <div className="grid min-w-0 gap-2 @min-[420px]:grid-cols-2">
          <label className={labelClass}>文案模型
            <select className={selectClass} value={project.chatModel} onChange={(event) => {
              const chatModel = event.target.value;
              onChange((p) => ({ ...p, chatModel }));
            }}>
              {!chatAvailable ? <option value={project.chatModel} disabled>请选择可用模型（{project.chatModel} 不可用）</option> : null}
              {chatModels.map((model) => <option key={model.id} value={model.id}>{model.name || model.id}</option>)}
            </select>
          </label>
          <label className={labelClass}>支持参考图的图片模型
            <select className={selectClass} value={imageAvailable ? project.imageModel : ""} disabled={!imageModels.length} onChange={(event) => {
              const imageModel = event.target.value;
              if (permitsImageModel(imageModel)) onChange((p) => ({ ...p, imageModel }));
            }}>
              {!imageAvailable ? <option value="" disabled>请选择图片模型</option> : null}
              {imageModels.map((model) => <option key={model.id} value={model.id}>{model.name || model.id}</option>)}
            </select>
          </label>
        </div>
        <ImageCatalogStatus catalog={{ ...catalog, models: imageModels }} emptyText="当前没有可用且支持参考图的图片模型。" />
        {!catalog.loading && !chatAvailable ? <p className="text-xs text-destructive">当前文案模型 {project.chatModel} 不可用；可选择其他模型或手动填写文案。</p> : null}
        {!catalog.loading && !catalog.error && !imageAvailable && imageModels.length ? <p className="text-xs text-destructive">保存的图片模型 {project.imageModel} 不可用，请重新选择。</p> : null}
        {!catalog.loading && !catalog.error && missingBatchModel ? <p className="text-xs text-destructive">本批次的图片模型已不可用，请停止批次并选择可用模型。</p> : null}
        <ImageModelSettingsButton model={project.imageModel} value={project.settings} onChange={(settings) => onChange((p) => ({ ...p, settings }))} />
        <p className="text-xs text-muted-foreground">预留一张已确认主图；按模型画幅生成，最终按槽位裁剪。</p>
      </div>
    </section>

    {!application ? <section id="promo-copy" aria-labelledby={`${id}-copy`} className="min-w-0 space-y-2 rounded-xl border p-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h2 id={`${id}-copy`} className="text-sm font-semibold">推广文案</h2>
        <div className="flex flex-wrap items-center gap-1.5">
          <Button type="button" size="sm" disabled={busy || Boolean(batch) || promoProjectWorking(project) || !project.facts.trim() || !chatAvailable} onClick={onDraft}>{copyWorking ? "文案生成中…" : "AI 生成宣传文案"}</Button>
          {copyWorking && project.copyTask?.taskId ? <Button type="button" size="sm" variant="outline" onClick={() => void run(() => cancelCreationTask(project.copyTask!.taskId!))}>取消文案任务</Button> : null}
        </div>
      </div>
      {project.copyTask?.error ? <p role="alert" className="text-xs text-destructive">{project.copyTask.error}</p> : null}
      <div className="grid min-w-0 gap-2 @min-[420px]:grid-cols-2">
        <label className={labelClass}>推广标题<Input aria-label="推广标题" placeholder="推广标题" className={inputClass} value={project.draft.title} onChange={(event) => {
          const title = event.target.value;
          onChange((p) => ({ ...p, draft: { ...p.draft, title } }), true);
        }} /></label>
        <label className={labelClass}>短卖点<Input aria-label="短卖点" placeholder="短卖点" className={inputClass} value={project.draft.sellingPoint} onChange={(event) => {
          const sellingPoint = event.target.value;
          onChange((p) => ({ ...p, draft: { ...p.draft, sellingPoint } }), true);
        }} /></label>
      </div>
      <div className="grid min-w-0 gap-1.5">
        {project.draft.carousel.map((item, i) => <div key={i} className="grid min-w-0 grid-cols-[1.5rem_minmax(0,0.85fr)_minmax(0,1.15fr)] items-center gap-1.5">
          <span aria-hidden="true" className="text-center text-xs tabular-nums text-muted-foreground">{i + 1}</span>
          <Input aria-label={`轮播${i + 1}主题`} placeholder={`轮播${i + 1}主题`} className={inputClass} value={item.theme} onChange={(event) => editCarousel(i, "theme", event.target.value)} />
          <Input aria-label={`轮播${i + 1}文案`} placeholder="轮播文案" className={inputClass} value={item.copy} onChange={(event) => editCarousel(i, "copy", event.target.value)} />
        </div>)}
      </div>
      {(project.copyHistory?.length || project.copyTask?.textResponse) ? <details className="rounded-lg border p-2 text-xs">
        <summary className="cursor-pointer">文案历史与原始返回</summary>
        {copyVersions.map((version, i) => <div key={version.id} className="mt-2 space-y-1 border-t pt-2">
          <p>版本{i + 1} · {statusLabels[version.status] || version.status} · {new Date(version.createdAt).toLocaleString()}</p>
          <pre className="max-h-32 overflow-auto whitespace-pre-wrap break-all">{version.textResponse || version.error || "等待返回"}</pre>
          {version.textResponse ? <Button type="button" size="sm" variant="outline" onClick={() => void run(async () => {
            const draft = parseDraft(version.textResponse!);
            onChange((p) => ({ ...p, draft }), true);
          })}>使用此文案（需重新确认）</Button> : null}
        </div>)}
      </details> : null}
    </section> : null}
  </div>;
}
