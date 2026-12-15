import { activeStatus, canApproveHero, canGenerateDesign, completePromoDraft, DESIGNS } from "./core";
import type { PromoBatch, PromoProject } from "@/store/game-promo-projects";
import { applicationWorking } from "./application";

export function promoBatchInputs(project: PromoProject): PromoBatch["inputs"] {
  const { title, facts, activity, references, chatModel, imageModel, settings, draft } = project;
  return structuredClone({ title, facts, activity, references, chatModel, imageModel, settings, draft });
}
const dataSourceKeys = new Map<string, string>();
function sourceKey(source?: string) {
  if (!source?.startsWith("data:")) return source;
  const cached = dataSourceKeys.get(source);
  if (cached) return cached;
  let a = 0x811c9dc5, b = 5381;
  for (let i = 0; i < source.length; i++) {
    const code = source.charCodeAt(i);
    a = Math.imul(a ^ code, 0x01000193);
    b = Math.imul(b, 33) ^ code;
  }
  const key = `${source.length}:${a >>> 0}:${b >>> 0}`;
  if (dataSourceKeys.size >= 24) dataSourceKeys.delete(dataSourceKeys.keys().next().value!);
  dataSourceKeys.set(source, key);
  return key;
}
export function promoCopyInputs(project: PromoProject) {
  return [project.title, project.facts, project.activity, project.references.map((r) => [r.id, r.name, sourceKey(r.source), r.purpose])];
}
export function promoBatchFingerprint(project: PromoProject) {
  return "promo:v1:" + JSON.stringify([...promoCopyInputs(project), project.chatModel, project.imageModel, project.settings, project.draft]);
}
export function designSignature(project: PromoProject, designID: string): string {
  const carousel = designID.startsWith("carousel-") ? project.draft.carousel[Number(designID.slice(9)) - 1] : undefined;
  return "design:v1:" + JSON.stringify([designID, ...promoCopyInputs(project), project.draft.title, project.draft.sellingPoint, carousel]);
}
export function isDesignCurrent(project: PromoProject, designID: string): boolean {
  const version = project.versions[designID]?.find((v) => v.id === project.selected[designID]);
  return Boolean(canApproveHero(version) && (!version?.signature || version.signature === designSignature(project, designID)));
}
export function backfillDesignSignatures(project: PromoProject): PromoProject {
  let versions = project.versions;
  for (const [design, history] of Object.entries(versions)) {
    if (!history.some((v) => !v.signature)) continue;
    if (versions === project.versions) versions = { ...versions };
    versions[design] = history.map((v) => {
      if (v.signature) return v;
      const batch = project.batches?.find((b) => b.targets.some((t) => t.design === design && t.versionID === v.id));
      const inputs = batch ? { ...project, ...batch.inputs } : project;
      return { ...v, signature: designSignature(inputs, design) };
    });
  }
  return versions === project.versions ? project : { ...project, versions };
}
export function canGenerateCurrentDesign(project: PromoProject, design: string) {
  const hero = project.versions.hero?.find((v) => v.id === project.selected.hero);
  return completePromoDraft(project.draft) && canGenerateDesign(project, design, hero) && (design === "hero" || isDesignCurrent(project, "hero"));
}
export function activePromoBatch(project: PromoProject) {
  return project.batches?.find((batch) => batch.status === "running" || batch.status === "awaiting-hero");
}
export function promoProjectWorking(project: PromoProject) {
  return applicationWorking(project) || activeStatus(project.copyTask?.status) || Object.values(project.versions).some((versions) => versions.some((v) => activeStatus(v.status)));
}
export function planPromoBatch(project: PromoProject, mode: PromoBatch["mode"], selected: readonly string[] = []) {
  return DESIGNS.filter((d) => mode === "regenerate" || (mode === "selected" ? selected.includes(d.id) :
    !project.versions[d.id]?.some((v) => activeStatus(v.status)) && !isDesignCurrent(project, d.id))).map((d) => ({ design: d.id }));
}
function batchInputsMatch(project: PromoProject, batch: PromoBatch) {
  return promoBatchFingerprint(project) === (batch.fingerprint.startsWith("promo:v1:") ?
    batch.fingerprint : promoBatchFingerprint({ ...project, ...batch.inputs }));
}
export function promoBatchHeroApproval(project: PromoProject, batch: PromoBatch) {
  if (!batch.autoApproveHero || batch.autoApprovedHero || batch.mode === "selected" || !project.copyConfirmed || !batchInputsMatch(project, batch) ||
    (batch.status !== "running" && batch.status !== "awaiting-hero")) return;
  const heroID = batch.heroVersionID;
  const target = batch.targets.find((t) => t.design === "hero");
  if (heroID && project.selected.hero === heroID && (!target || target.versionID === heroID) &&
    isDesignCurrent(project, "hero")) return heroID;
}
export function promoBatchProgress(project: PromoProject, batch: PromoBatch) {
  const versions = batch.targets.map((t) => project.versions[t.design]?.find((v) => v.id === t.versionID));
  return { completed: versions.filter((v) => canApproveHero(v)).length,
    failed: versions.filter((v) => v?.status === "error" || v?.status === "cancelled").length,
    active: versions.filter((v) => activeStatus(v?.status)).length, total: batch.targets.length };
}
export function reconcilePromoBatch(project: PromoProject, batch: PromoBatch): PromoBatch {
  if (batch.status !== "running" && batch.status !== "awaiting-hero") return batch;
  if (!project.copyConfirmed || !batchInputsMatch(project, batch))
    return { ...batch, status: "stopped", error: "资料、文案、模型、设置或参考图已改变，已停止后续提交；已提交任务继续运行。" };
  const hero = project.versions.hero?.find((v) => v.id === batch.heroVersionID);
  if (hero?.status === "error" || hero?.status === "cancelled")
    return { ...batch, status: "failed", error: "本批主图失败或已取消，未提交后续设计；请手动重新开始。" };
  if (!hero || activeStatus(hero.status)) return { ...batch, status: "running" };
  if (!isDesignCurrent(project, "hero") || project.heroApproved !== hero.id || project.selected.hero !== hero.id)
    return { ...batch, status: "awaiting-hero" };
  const progress = promoBatchProgress(project, batch);
  if (batch.targets.every((t) => t.versionID) && !progress.active)
    return { ...batch, status: progress.failed ? "failed" : "completed",
      error: progress.failed ? `${progress.failed} 张设计失败或取消；其余目标已处理，可在卡片中手动重试。` : undefined };
  return { ...batch, status: "running" };
}
export function nextPromoBatchTarget(project: PromoProject, batch: PromoBatch) {
  const next = reconcilePromoBatch(project, batch);
  if (next.status !== "running") return;
  const heroTarget = next.targets.find((t) => t.design === "hero");
  if (heroTarget && !heroTarget.versionID) return "hero";
  const hero = project.versions.hero?.find((v) => v.id === next.heroVersionID);
  if (!hero || !canGenerateCurrentDesign(project, "banner") || project.heroApproved !== hero.id) return;
  return next.targets.find((t) => !t.versionID)?.design;
}
