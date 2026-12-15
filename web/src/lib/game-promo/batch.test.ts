import { activePromoBatch, backfillDesignSignatures, canGenerateCurrentDesign, designSignature, isDesignCurrent, nextPromoBatchTarget, planPromoBatch, promoBatchFingerprint, promoBatchHeroApproval, promoBatchInputs, promoBatchProgress, promoProjectWorking, reconcilePromoBatch } from "./batch";
import { copyWithoutActiveTaskIDs } from "./core";
import { clonePromoProject, newPromoCampaign, type PromoBatch, type PromoProject, type PromoVersion } from "@/store/game-promo-projects";

export function runPromoBatchAssertions() {
  let checks = 0;
  const assert = (condition: unknown, message: string) => { checks++; if (!condition) throw new Error(message); };
  const version = (id: string, status = "success"): PromoVersion => ({ id, taskId: id, status, source: status === "success" ? `/${id}.png` : undefined, prompt: "", createdAt: "2026-10-15T00:00:00Z" });
  const project: PromoProject = { id: "project", title: "游戏", facts: "已确认事实", activity: "", references: [],
    chatModel: "auto", imageModel: "gpt-image-2", draft: { title: "标题", sellingPoint: "卖点", carousel: Array.from({ length: 5 }, () => ({ theme: "主题", copy: "文案" })) },
    copyConfirmed: true, versions: { hero: [version("old-hero")], banner: [version("old-banner")] },
    selected: { hero: "old-hero", banner: "old-banner" }, heroApproved: "old-hero", crops: {}, updatedAt: "" };
  const makeBatch = (mode: PromoBatch["mode"]): PromoBatch => ({ id: "batch", mode, correction: "统一修改", fingerprint: promoBatchFingerprint(project),
    inputs: promoBatchInputs(project), targets: planPromoBatch(project, mode), heroVersionID: mode === "missing" ? "old-hero" : undefined,
    status: "running", createdAt: "" });
  const missing = makeBatch("missing"), regenerate = makeBatch("regenerate");
  assert(missing.targets.length === 7, "Missing mode must preserve both completed selections");
  assert(regenerate.targets.length === 9, "Regeneration must target all nine designs");
  assert(nextPromoBatchTarget(project, regenerate) === "hero", "Regeneration must start with a new hero");
  assert(nextPromoBatchTarget(project, missing) === "portrait-short", "Approved existing hero must unlock missing targets");
  const queuedProject = { ...project, versions: { ...project.versions, "portrait-short": [version("active", "queued")] } };
  assert(planPromoBatch(queuedProject, "missing").length === 6, "Missing planning must skip active designs");
  assert(promoProjectWorking(queuedProject), "Active individual tasks must be detected");
  const waiting = { ...project, heroApproved: undefined };
  assert(reconcilePromoBatch(waiting, missing).status === "awaiting-hero", "Existing hero must require explicit approval");
  assert(!nextPromoBatchTarget(waiting, missing), "No dependent before explicit approval");
  const claimed: PromoBatch = { ...regenerate, heroVersionID: "new-hero", targets: regenerate.targets.map((t) => t.design === "hero" ? { ...t, versionID: "new-hero" } : t) };
  const runningHero = { ...project, selected: { ...project.selected, hero: "new-hero" }, heroApproved: undefined, versions: { ...project.versions, hero: [...project.versions.hero, version("new-hero", "submitting")] } };
  assert(!nextPromoBatchTarget(runningHero, claimed), "Claimed uncertain hero must only be queried, never resubmitted");
  const successHero = { ...runningHero, versions: { ...runningHero.versions, hero: [...project.versions.hero, version("new-hero")] } };
  assert(reconcilePromoBatch(successHero, claimed).status === "awaiting-hero", "New hero success must not imply approval");
  const approved = { ...successHero, heroApproved: "new-hero" };
  assert(nextPromoBatchTarget(approved, claimed) === "banner", "Exact new hero approval must start dependents");
  assert(!nextPromoBatchTarget({ ...approved, selected: { ...approved.selected, hero: "old-hero" } }, claimed), "Old hero selection must not unlock batch");
  for (const status of ["error", "cancelled"]) {
    const failedHero = { ...runningHero, versions: { ...runningHero.versions, hero: [version("new-hero", status)] } };
    assert(reconcilePromoBatch(failedHero, claimed).status === "failed", "Failed or cancelled hero must stop dependents");
  }
  const dependentClaim = { ...claimed, targets: claimed.targets.map((t) => t.design === "banner" ? { ...t, versionID: "failed-banner" } : t) };
  const failedDependent = { ...approved, versions: { ...approved.versions, banner: [...project.versions.banner, version("failed-banner", "error")] } };
  assert(nextPromoBatchTarget(failedDependent, dependentClaim) === "portrait-short", "Failed dependent must not block other targets or retry itself");
  assert(promoBatchProgress(failedDependent, dependentClaim).failed === 1, "Failure progress must use associated batch versions");
  assert(!nextPromoBatchTarget(approved, { ...claimed, status: "stopped" }), "Stop must prevent future submissions");
  for (const changed of [{ title: "新名称" }, { facts: "新事实" }, { activity: "新活动" }, { chatModel: "other" }, { imageModel: "other" },
    { references: [{ id: "ref", name: "原图", source: "/original.png", purpose: "Logo" }] }, { draft: { ...project.draft, title: "新标题" } }, { settings: {} }]) {
    assert(reconcilePromoBatch({ ...project, ...changed }, missing).status === "stopped", "Every captured input change must invalidate scheduling");
  }
  assert(promoBatchFingerprint({ ...project, heroApproved: undefined, crops: { crop: { x: 0, y: 0, zoom: 1 } }, versions: {} }) === missing.fingerprint,
    "Version history, approval and crop changes must not alter captured input fingerprint");
  const completeBatch = { ...claimed, targets: claimed.targets.map((t) => ({ ...t, versionID: t.design === "hero" ? "new-hero" : `${t.design}-new` })) };
  const completeProject = { ...approved, versions: Object.fromEntries(completeBatch.targets.map((t) => [t.design, [version(t.versionID!)]])),
    selected: Object.fromEntries(completeBatch.targets.map((t) => [t.design, t.versionID!])) };
  assert(reconcilePromoBatch(completeProject, completeBatch).status === "completed", "All successful associated versions must complete the batch");
  const allFailed = { ...completeProject, versions: { ...completeProject.versions, banner: [version("banner-new", "error")] } };
  assert(reconcilePromoBatch(allFailed, completeBatch).status === "failed", "Terminal dependent failure must remain visible");
  const clone = copyWithoutActiveTaskIDs({ ...queuedProject, batches: [claimed] });
  assert(!clone.batches && !promoProjectWorking(clone), "Cloning must remove batch authorization and active tasks");
  assert(!activePromoBatch(project), "Legacy projects without batch data must remain usable");
  assert(project.versions.hero.length === 1 && project.selected.hero === "old-hero", "Planning must not mutate old histories or selections");
  const completed = backfillDesignSignatures(completeProject);
  const oldCampaign = backfillDesignSignatures({ ...completeProject, activity: "其他活动", batches: [completeBatch] });
  assert(planPromoBatch(oldCampaign, "missing").length === 9, "Existing batch snapshots take priority over current campaign data");
  assert(!canGenerateCurrentDesign({ ...completed, draft: { ...completed.draft, carousel: [] } }, "banner"), "Incomplete carousel copy cannot be submitted");
  assert(backfillDesignSignatures(completed) === completed && isDesignCurrent(completed, "carousel-5"), "Legacy signatures are based on inputs before editing and assigned once");
  const edited = { ...completed, draft: { ...completed.draft,
    carousel: completed.draft.carousel.map((entry, i) => i === 4 ? { ...entry, copy: "新轮播文案" } : entry) } };
  assert(planPromoBatch(edited, "missing").map((t) => t.design).join() === "carousel-5", "Editing one carousel stales only its existing image");
  assert(isDesignCurrent(edited, "hero") && canGenerateCurrentDesign(edited, "carousel-5"), "Carousel edit leaves shared copy and hero usable");
  assert(!isDesignCurrent({ ...completed, facts: "新事实" }, "hero") && !canGenerateCurrentDesign({ ...completed, facts: "新事实" }, "banner"), "Changed facts cannot reuse an outdated approved hero");
  assert(planPromoBatch({ ...completed, activity: "新活动" }, "missing").length === 9, "Shared inputs stale all dependent designs");
  assert(isDesignCurrent({ ...completed, projectName: "重命名" }, "carousel-5"), "Management name does not change design validity");
  const newHero = { ...version("replacement"), signature: designSignature(completed, "hero") };
  const replaced = { ...completed, versions: { ...completed.versions, hero: [...completed.versions.hero, newHero] },
    selected: { ...completed.selected, hero: newHero.id } };
  assert(isDesignCurrent(replaced, "hero") && isDesignCurrent(replaced, "banner"), "Hero replacement leaves previously selected variant usable");
  assert(planPromoBatch({ ...completed, imageModel: "other", settings: {} }, "missing").length === 0, "Changing generation preferences leaves selected images current");
  const uploaded = { ...version("uploaded"), signature: designSignature(completed, "banner"), prompt: "用户上传替换" };
  const independentlyReplaced = { ...replaced, selected: { ...replaced.selected, banner: uploaded.id }, versions: { ...replaced.versions, banner: [uploaded] } };
  assert(isDesignCurrent(independentlyReplaced, "banner"), "Independent image replacement remains current when the hero is replaced afterwards");
  assert(planPromoBatch(completed, "selected", ["carousel-5", "carousel-5", "invalid", "hero"]).map((t) => t.design).join() === "hero,carousel-5", "Selection is explicit, deduplicated, and hero-first");
  const selectedBatch = { ...claimed, mode: "selected" as const, autoApproveHero: true, targets: claimed.targets.filter((t) => ["hero", "carousel-5"].includes(t.design)) };
  assert(!promoBatchHeroApproval(successHero, selectedBatch) && !nextPromoBatchTarget(successHero, selectedBatch), "Selected hero always waits for manual confirmation");
  assert(nextPromoBatchTarget(approved, selectedBatch) === "carousel-5", "Selected batch schedules only its remaining design");
  assert(!promoBatchHeroApproval(successHero, claimed), "Manual default does not auto-approve");
  const automatic = { ...claimed, autoApproveHero: true };
  assert(promoBatchHeroApproval(successHero, automatic) === "new-hero", "Explicit automatic batch can approve the matching successful hero");
  assert(!promoBatchHeroApproval(successHero, { ...automatic, autoApprovedHero: true }), "Automatic approval is one-shot and remains so on reload");
  assert(!promoBatchHeroApproval({ ...successHero, copyConfirmed: false }, automatic), "Automatic mode must honor copy invalidation");
  assert(!promoBatchHeroApproval({ ...successHero, selected: { ...successHero.selected, hero: "old-hero" } }, automatic), "Switching hero cannot be overridden by automatic mode");
  const legacy = { ...missing, fingerprint: JSON.stringify(missing.inputs) };
  assert(nextPromoBatchTarget(project, legacy) === "portrait-short", "Stored batches still resume against their captured input snapshot");
  const dataReference = { id: "reference", name: "素材", purpose: "Logo", source: `data:image/png;base64,${"P".repeat(5000)}` };
  const campaign = { ...completed, projectName: "原项目", activity: "旧活动", references: [dataReference], batches: [completeBatch], copyTask: version("old-copy") };
  assert(promoBatchFingerprint(campaign).length < 500 && designSignature(campaign, "hero").length < 500, "Fingerprints compact large reference content");
  assert(designSignature(campaign, "hero") !== designSignature({ ...campaign, references: [{ ...dataReference, source: dataReference.source.slice(0, -1) + "Q" }] }, "hero"), "Reference content changes invalidate without retaining its full URL in signatures");
  const campaignClone = clonePromoProject(campaign);
  assert(campaignClone.id !== campaign.id && campaignClone.title === campaign.title && campaignClone.projectName === "原项目 副本", "Clone changes the management label and retains game name");
  assert(campaignClone.copyTask?.id === campaign.copyTask.id && !campaignClone.copyTask.taskId && !campaignClone.batches, "Copy retains completed copy history without server task authorization");
  const fresh = newPromoCampaign(campaign);
  assert(fresh.id !== campaign.id && fresh.title === campaign.title && fresh.facts === campaign.facts && fresh.imageModel === campaign.imageModel &&
    fresh.references[0] !== campaign.references[0] && fresh.references[0].source === campaign.references[0].source, "New campaign reuses game facts, models and independent references");
  assert(!fresh.activity && !fresh.draft.title && !fresh.copyConfirmed && !fresh.heroApproved && !fresh.copyTask && !fresh.batches &&
    !Object.keys(fresh.versions).length && !Object.keys(fresh.crops).length, "New campaign clears activity content and history");
  return { checks, status: "PASS" };
}
