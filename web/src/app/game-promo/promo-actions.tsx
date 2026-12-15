import { useState } from "react";
import { Check, History, LoaderCircle, RefreshCw, Sparkles, Square } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Textarea } from "@/components/ui/textarea";
import { activePromoBatch, isDesignCurrent, planPromoBatch, promoBatchProgress, promoProjectWorking } from "@/lib/game-promo/batch";
import { activeStatus, completePromoDraft, DESIGNS } from "@/lib/game-promo/core";
import { applicationWorking } from "@/lib/game-promo/application";
import type { PromoBatch, PromoProject } from "@/store/game-promo-projects";

type Mode = PromoBatch["mode"];
const batchNames = { missing: "补齐设计", selected: "选中生成", regenerate: "重做整套" };
const statuses = { running: "生成中", "awaiting-hero": "待确认主图", completed: "已完成", failed: "有失败", stopped: "已停止" };
const taskStates: Record<string, string> = { submitting: "提交中", queued: "排队中", running: "生成中", success: "完成", error: "失败", cancelled: "已取消" };

function BatchHistory({ project }: { project: PromoProject }) {
  return <div className="space-y-3">
    {project.batches?.slice().reverse().map((batch) => {
      const progress = promoBatchProgress(project, batch);
      return <article className="space-y-2 rounded-xl border p-3 text-xs" key={batch.id}>
        <div className="flex flex-wrap justify-between gap-1">
          <strong>{batchNames[batch.mode]} · {statuses[batch.status]} {progress.completed}/{progress.total}</strong>
          <span className="text-muted-foreground">{new Date(batch.createdAt).toLocaleString()}</span>
        </div>
        {batch.correction && <p className="wrap-anywhere">{batch.correction}</p>}
        {batch.error && <p className="wrap-anywhere text-destructive">{batch.error}</p>}
        <div className="grid grid-cols-2 gap-2 text-muted-foreground sm:grid-cols-3">
          {batch.targets.map((target) => {
            const v = project.versions[target.design]?.find((item) => item.id === target.versionID);
            return <span key={target.design}>{DESIGNS.find((item) => item.id === target.design)?.name} · {v ? taskStates[v.status] : "未提交"}</span>;
          })}
        </div>
      </article>;
    })}
  </div>;
}

type ActionProps = {
  project: PromoProject;
  checked: string[];
  busy: boolean;
  imageAvailable: boolean;
  onConfirmCopy: () => void;
  onApproveHero: () => void;
  onHero: () => void;
  onStart: (mode: Mode, correction: string, automatic: boolean) => void;
  onStop: (id: string) => void;
  onPreview: () => void;
  onReview: () => void;
};

export function PromoActions({ project, checked, busy, imageAvailable, onConfirmCopy, onApproveHero, onHero,
  onStart, onStop, onPreview, onReview }: ActionProps) {
  const [dialog, setDialog] = useState<Mode | "history">();
  const [automatic, setAutomatic] = useState(false);
  const [correction, setCorrection] = useState("");
  const batch = activePromoBatch(project);
  const progress = batch && promoBatchProgress(project, batch);
  const working = promoProjectWorking(project);
  const missing = planPromoBatch(project, "missing").length;
  const hero = isDesignCurrent(project, "hero");
  const approved = hero && project.heroApproved === project.selected.hero;
  const awaiting = hero && !approved && (!batch || batch.heroVersionID === project.selected.hero);
  const invalidDraft = !completePromoDraft(project.draft);
  const ready = project.copyConfirmed && !invalidDraft;
  const canStart = ready && !busy && !batch && !working && imageAvailable;
  const mode = dialog && dialog !== "history" ? dialog : undefined;
  const targets = mode ? planPromoBatch(project, mode, checked) : [];
  const includesHero = targets.some((item) => item.design === "hero");
  const autoAllowed = includesHero && targets.length > 1 && mode !== "selected";
  const needsHero = checked.length > 0 && !checked.includes("hero") && !approved;
  const last = project.batches?.at(-1);
  const hint = batch && progress ? `${statuses[batch.status]} · ${progress.completed}/${progress.total} 张${progress.failed ? ` · 失败 ${progress.failed}` : ""}`
    : applicationWorking(project) ? "申请材料生成中"
    : activeStatus(project.copyTask?.status) ? "正在生成宣传文案"
    : working ? "正在生成设计稿"
    : !ready ? invalidDraft ? "AI 生成或手填标题、卖点和 5 组轮播" : "核对文案后即可生成"
    : !imageAvailable ? "请在模型设置中选择图片模型"
    : awaiting ? "确认主图后可继续生成"
    : needsHero ? "请同时勾选主视觉，或先生成主图"
    : checked.length ? `仅生成选中的 ${checked.length} 张`
    : !hero ? "先试一张主图，或直接生成整套"
    : missing ? `主图已确认 · 还需 ${missing} 张` : "套图已齐，可检查裁剪并导出";

  function open(mode: Mode) {
    setCorrection("");
    setAutomatic(false);
    setDialog(mode);
  }

  return <footer aria-label="批量生成设计" className="flex shrink-0 flex-wrap items-center justify-between gap-x-3 gap-y-2 border-t bg-card px-3 py-2.5 @min-[760px]/workspace:px-5">
    <div className="flex min-w-0 items-center gap-2">
      {working || (batch && batch.status !== "awaiting-hero") ? <LoaderCircle className="size-4 shrink-0 animate-spin" /> : null}
      <span role="status" className="text-xs text-muted-foreground">{hint}</span>
      {last && <Button variant="ghost" size="icon" className="size-7" aria-label="批次记录" title={last.error || "批次记录"} onClick={() => setDialog("history")}><History /></Button>}
    </div>
    <div className="ml-auto flex flex-wrap items-center justify-end gap-2">
      {batch && <Button size="sm" variant="outline" disabled={busy} onClick={() => onStop(batch.id)}><Square />停止后续生成</Button>}
      {!ready && !batch && <Button disabled={busy || working} onClick={onConfirmCopy}><Check />确认文案</Button>}
      {ready && awaiting && !batch?.autoApproveHero && <Button disabled={busy} onClick={onApproveHero}><Check />确认主图</Button>}
      {ready && !batch && !working && <>
        {!hero && !checked.includes("hero") && <Button disabled={!canStart} variant="outline" onClick={onHero}>生成主图</Button>}
        {checked.length > 0 ? <Button disabled={!canStart || needsHero} onClick={() => open("selected")}><Sparkles />生成选中 {checked.length} 张</Button> : <>
          {missing < DESIGNS.length && <Button disabled={!canStart} variant="outline" onClick={() => open("regenerate")}><RefreshCw />重做整套</Button>}
          {!!missing && !awaiting && <Button disabled={!canStart} onClick={() => open("missing")}><Sparkles />{missing === DESIGNS.length ? "生成整套" : `补齐 ${missing} 张`}</Button>}
          {!missing && !awaiting && <Button onClick={onPreview}>检查尺寸</Button>}
        </>}
      </>}
      {batch?.status === "awaiting-hero" && !awaiting && <Button variant="outline" onClick={onReview}>查看主图</Button>}
    </div>
    <Dialog open={Boolean(dialog)} onOpenChange={(open) => { if (!open) setDialog(undefined); }}>
      <DialogContent className="max-h-[85dvh] overflow-y-auto">
        <DialogHeader>
          <DialogTitle>{mode ? `${mode === "missing" && targets.length === DESIGNS.length ? "生成整套" : batchNames[mode]} · ${targets.length} 张` : "批次记录"}</DialogTitle>
          <DialogDescription>{mode ? DESIGNS.filter((d) => targets.some((t) => t.design === d.id)).map((d) => d.name).join("、") : "按最近提交时间排序"}</DialogDescription>
        </DialogHeader>
        {mode ? <>
          <label className="grid gap-2 text-sm font-medium">本批修改要求（选填）
            <Textarea aria-label="整套修改要求" value={correction} onChange={(e) => setCorrection(e.target.value)} placeholder="例如，保留角色造型，统一用暖色背景" />
          </label>
          {includesHero && targets.length > 1 && <div className="space-y-2 rounded-lg bg-muted/60 p-3">
            {autoAllowed && <label className="flex items-center gap-2 text-sm"><input type="checkbox" checked={automatic} onChange={(e) => setAutomatic(e.target.checked)} />主图完成后自动继续</label>}
            <p className="text-xs text-muted-foreground">{autoAllowed && automatic ? "本次不暂停确认，主图成功后直接生成其余设计。" : "先生成主图，等你确认后再继续生成其余设计。"}</p>
          </div>}
          <DialogFooter>
            <Button variant="outline" onClick={() => setDialog(undefined)}>取消</Button>
            <Button disabled={!canStart || !targets.length || (mode === "selected" && needsHero)} onClick={() => {
              setDialog(undefined);
              onStart(mode, correction, autoAllowed && automatic);
            }}>开始生成 {targets.length} 张</Button>
          </DialogFooter>
        </> : <BatchHistory project={project} />}
      </DialogContent>
    </Dialog>
  </footer>;
}
