import { useRef, useState } from "react";
import { Download, FileText, Gamepad2, Images, X } from "lucide-react";
import { Button } from "@/components/ui/button";
import { cancelCreationTask } from "@/lib/api";
import { activePromoBatch, designSignature, isDesignCurrent, promoProjectWorking } from "@/lib/game-promo/batch";
import { activeStatus, completePromoDraft, DESIGNS, parseDraft, SLOTS } from "@/lib/game-promo/core";
import { fileDataURL } from "@/lib/game-promo/export";
import { startPromoBatch, stopPromoBatch, submitPromoTask } from "@/lib/game-promo/tasks";
import { useAuthGuard } from "@/lib/use-auth-guard";
import { useImageModelCatalog } from "@/lib/use-image-model-catalog";
import { cn } from "@/lib/utils";
import { promoID, updatePromoProject, type PromoProject } from "@/store/game-promo-projects";
import { ApplicationPanel } from "./application-panel";
import { DesignGallery, SizeGallery } from "./design-gallery";
import { ProjectSidebar, MobileProjectDrawer } from "./project-sidebar";
import { PromoActions } from "./promo-actions";
import { downloadPromo } from "./promo-downloads";
import { PromoEditor } from "./promo-editor";
import { promoModels } from "./promo-models";
import { usePromoScope, usePromoWorkspace } from "./use-promo-workspace";

type Catalog = ReturnType<typeof useImageModelCatalog>;
type Workspace = ReturnType<typeof usePromoWorkspace>;

export default function GamePromoPage() {
  const { session, isCheckingAuth } = useAuthGuard(undefined, "/image");
  const catalog = useImageModelCatalog(session);
  const { scope, error } = usePromoScope(session?.subjectId, session?.provider, session?.role);
  if (isCheckingAuth || !scope) return <div className="p-6">{error || "正在加载游戏推广项目…"}</div>;
  return <WorkspaceRoot key={scope} scope={scope} catalog={catalog} />;
}

function WorkspaceRoot({ scope, catalog }: { scope: string; catalog: Catalog }) {
  const workspace = usePromoWorkspace(scope, promoModels(catalog).permitsImageModel);
  const [application, setApplication] = useState(false);
  const [format, setFormat] = useState<"png" | "jpeg">("png");
  const [previewId, setPreviewId] = useState("");
  const { project, sidebarProps, run, busy, error, setError } = workspace;
  if (!project) return <div className="p-6">{error || "正在读取本地项目…"}</div>;
  const readyCount = SLOTS.filter((slot) => isDesignCurrent(project, slot.design)).length;

  return <main className="flex h-full min-h-0 overflow-hidden bg-background">
    <ProjectSidebar {...sidebarProps} />
    <div className="@container/workspace flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden">
      <header className="flex shrink-0 flex-wrap items-center gap-x-4 gap-y-2 border-b px-3 py-2.5 @min-[760px]/workspace:px-5">
        <h1 className="hidden items-center gap-2 text-base font-semibold @min-[820px]/workspace:flex"><Gamepad2 className="size-5" />游戏推广</h1>
        <MobileProjectDrawer {...sidebarProps} />
        <div role="group" aria-label="工作区" className="flex rounded-xl bg-muted p-1">
          {["推广套图", "申请材料"].map((label, index) => {
            const selected = application === Boolean(index);
            const Icon = index ? FileText : Images;
            return <button key={label} aria-pressed={selected} onClick={() => { setApplication(Boolean(index)); setPreviewId(""); setError(""); }}
              className={cn("flex items-center gap-1.5 rounded-lg px-2.5 py-1.5 text-xs font-medium transition-colors",
                selected ? "bg-background text-foreground shadow-sm" : "text-muted-foreground hover:text-foreground")}>
              <Icon className="size-3.5" />{label}
            </button>;
          })}
        </div>
        <span className="hidden min-w-0 flex-1 truncate text-xs text-muted-foreground @min-[760px]/workspace:block">{project.projectName || project.title}</span>
        <div className="flex flex-wrap items-center gap-1 @max-[620px]/workspace:basis-full @min-[620px]/workspace:ml-auto">
        <div className="flex items-center gap-0.5 @min-[760px]/workspace:hidden">
          {["编辑", "预览"].map((name, i) => <button key={name} aria-pressed={Boolean(i) === (previewId === project.id)}
            onClick={() => setPreviewId(i ? project.id : "")}
            className="rounded-lg px-2 py-1.5 text-xs text-muted-foreground aria-pressed:bg-muted aria-pressed:font-semibold aria-pressed:text-foreground">{name}</button>)}
        </div>
        {!application && <div className="ml-auto flex shrink-0 items-center gap-1.5">
          <select aria-label="导出格式" className="h-8 rounded-lg border bg-background px-1 text-xs" value={format} onChange={(e) => setFormat(e.target.value as "png" | "jpeg")}>
            <option value="png">PNG</option><option value="jpeg">JPEG</option>
          </select>
          <Button size="sm" variant="outline" className="text-xs" disabled={busy || !readyCount} title="仅打包当前有效的投放图片"
            onClick={() => void run(() => downloadPromo(scope, project, format), true)}>
            <Download />导出 ZIP ({readyCount}/{SLOTS.length})
          </Button>
        </div>}
        </div>
      </header>
      {error && <div role="alert" className="flex items-center justify-between gap-2 border-b bg-destructive/5 px-4 py-1 text-sm text-destructive">
        <span className="max-h-24 overflow-auto wrap-anywhere">{error}</span>
        <Button size="icon" variant="ghost" aria-label="关闭错误提示" onClick={() => setError("")}><X /></Button>
      </div>}
      <ProjectView key={project.id} {...{ scope, catalog, project, workspace, application, format }}
        preview={previewId === project.id} setPreview={(visible) => setPreviewId(visible ? project.id : "")} />
    </div>
  </main>;
}

function ProjectView({ scope, catalog, project, workspace, application, format, preview, setPreview }: {
  scope: string; catalog: Catalog; project: PromoProject; workspace: Workspace; application: boolean; format: "png" | "jpeg";
  preview: boolean; setPreview: (visible: boolean) => void;
}) {
  const { busy, run, change, refresh, setError } = workspace;
  const { permitsImageModel, imageAvailable, chatAvailable } = promoModels(catalog, project);
  const [checked, setChecked] = useState<string[]>([]);
  const [sizes, setSizes] = useState(false);
  const [host, setHost] = useState<HTMLElement | null>(null);
  const editor = useRef<HTMLElement>(null);
  const gallery = useRef<HTMLDivElement>(null);
  const batch = activePromoBatch(project);
  const completed = DESIGNS.filter((d) => isDesignCurrent(project, d.id)).length;
  const stale = DESIGNS.filter((d) => !isDesignCurrent(project, d.id) &&
    project.versions[d.id]?.some((v) => v.id === project.selected[d.id] && v.status === "success"));
  const canGenerate = !busy && !batch && !promoProjectWorking(project) && project.copyConfirmed && completePromoDraft(project.draft) && imageAvailable;
  const label = (active: boolean) => cn("rounded-lg px-3 py-1.5 text-xs font-medium transition-colors",
    active ? "bg-muted text-foreground" : "text-muted-foreground hover:bg-muted/50");

  function showPreview(showSizes: boolean) {
    setPreview(true);
    setSizes(showSizes);
    gallery.current?.scrollTo(0, 0);
  }
  function confirmCopy() {
    try {
      parseDraft(JSON.stringify(project.draft));
      change((p) => ({ ...p, copyConfirmed: true }));
      showPreview(false);
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
      setPreview(false);
      requestAnimationFrame(() => {
        const fields = editor.current?.querySelectorAll<HTMLInputElement>("#promo-copy input");
        Array.from(fields || []).find((field) => !field.value.trim())?.focus();
      });
    }
  }
  function generate(design: string, correction = "") {
    showPreview(false);
    void run(() => submitPromoTask(scope, project.id, permitsImageModel, design, correction), true);
  }
  function replace(design: string, file: File) {
    void run(async () => {
      if (!/^image\/(png|jpeg|webp)$/.test(file.type)) throw new Error("请选择 PNG、JPEG 或 WebP 图片");
      const source = await fileDataURL(file);
      const id = promoID();
      await updatePromoProject(scope, project.id, (p) => {
        if (activePromoBatch(p) || p.versions[design]?.some((v) => activeStatus(v.status))) throw new Error("任务进行中，请稍后再换图");
        const version = { id, source, status: "success", prompt: "用户上传替换", signature: designSignature(p, design), createdAt: new Date().toISOString() };
        return { ...p, versions: { ...p.versions, [design]: [...(p.versions[design] || []), version] },
          selected: { ...p.selected, [design]: id }, heroApproved: design === "hero" ? undefined : p.heroApproved };
      });
    }, true);
  }
  return <>
    <div className="grid min-h-0 min-w-0 flex-1 overflow-hidden @min-[760px]/workspace:grid-cols-[minmax(0,3fr)_minmax(0,2fr)]">
      <section ref={editor} aria-label="游戏推广编辑内容" className={cn("@container min-h-0 min-w-0 space-y-3 overflow-y-auto p-3 @min-[760px]/workspace:border-r @min-[980px]/workspace:p-4",
        preview && "hidden @min-[760px]/workspace:block")}>
        <PromoEditor {...{ project, scope, busy, application, catalog, run }} onChange={change}
          onDraft={() => void run(() => submitPromoTask(scope, project.id, permitsImageModel), true)} />
        <div hidden={!application}>
          <ApplicationPanel {...{ project, scope, refresh, chatAvailable, imageAvailable, permitsImageModel }} onChange={change} previewHost={application ? host : null} />
        </div>
      </section>
      <section aria-label="游戏推广预览" className={cn("min-h-0 min-w-0 flex-col bg-muted/25", preview ? "flex" : "hidden @min-[760px]/workspace:flex")}>
        <div ref={setHost} hidden={!application} className="@container min-h-0 overflow-y-auto p-3" />
        {!application && <>
          <div className="flex shrink-0 flex-wrap items-center justify-between gap-1 px-3 py-2.5">
            <div className="flex gap-1">
              <button aria-pressed={!sizes} className={label(!sizes)} onClick={() => showPreview(false)}>设计稿</button>
              <button aria-pressed={sizes} className={label(sizes)} onClick={() => showPreview(true)}>尺寸预览</button>
            </div>
            {checked.length ? <Button variant="ghost" size="sm" className="h-7 px-2 text-xs" onClick={() => setChecked([])}>清空选择 ({checked.length})</Button>
              : <span className="pr-1 text-xs tabular-nums text-muted-foreground">{sizes ? "7 种尺寸" : `已完成 ${completed}/9`}</span>}
          </div>
          <div ref={gallery} className="@container min-h-0 flex-1 overflow-y-auto px-3 pb-3">
            {!!stale.length && <p className="mb-2 rounded-lg border bg-card p-2 text-xs text-muted-foreground">
              {stale.length === 1 ? stale[0].name : `${stale.length} 张设计`}待更新，旧图保留在历史中，本次导出将跳过。
            </p>}
            {sizes ? <SizeGallery project={project} busy={busy} onChange={change}
              onDownload={(slot) => void run(() => downloadPromo(scope, project, format, slot), true)} />
              : <DesignGallery {...{ project, busy, checked, canGenerate }} onChecked={setChecked} onChange={change}
                onGenerate={generate} onReplace={replace} onCancel={(id) => void run(() => cancelCreationTask(id))} />}
          </div>
        </>}
      </section>
    </div>
    {!application && <PromoActions {...{ project, checked, busy, imageAvailable }}
      onConfirmCopy={confirmCopy}
      onApproveHero={() => change((p) => isDesignCurrent(p, "hero") && p.selected.hero === project.selected.hero ?
        { ...p, heroApproved: project.selected.hero } : p)}
      onHero={() => generate("hero")} onPreview={() => showPreview(true)} onReview={() => showPreview(false)}
      onStart={(mode, correction, autoApproveHero) => {
        showPreview(false);
        void run(async () => {
          await startPromoBatch(scope, project.id, mode, correction, permitsImageModel, { selected: checked, autoApproveHero });
          setChecked([]);
        }, true);
      }}
      onStop={(id) => void run(() => stopPromoBatch(scope, project.id, id), true)} />}
  </>;
}
