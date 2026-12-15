import { isDesignCurrent } from "@/lib/game-promo/batch";
import { DEFAULT_CROP, safeName, SLOTS } from "@/lib/game-promo/core";
import { downloadPromoBlob, exportPromoCrop } from "@/lib/game-promo/export";
import { selectedVersion } from "@/lib/game-promo/tasks";
import { buildZipBlob } from "@/lib/zip";
import { capturePromoScope, inspectPromoProject, type PromoProject } from "@/store/game-promo-projects";

type Slot = typeof SLOTS[number];

export async function downloadPromo(scope: string, project: PromoProject, format: "png" | "jpeg", slot?: Slot) {
  const slots = slot ? [slot] : SLOTS.filter((item) => isDesignCurrent(project, item.design));
  if (!slots.length) throw new Error("暂无可导出的图片");
  const files = [];
  const crops = new Map<string, Blob>();
  for (const item of slots) {
    const version = selectedVersion(project, item.design);
    if (!version?.source || !isDesignCurrent(project, item.design)) throw new Error(`${item.name} 需要重新生成`);
    const crop = project.crops[item.id] || DEFAULT_CROP;
    const size = `${item.width}x${item.height}`;
    const key = JSON.stringify([version.id, size, crop]);
    const blob = crops.get(key) || await exportPromoCrop(version.source, item.width, item.height, crop, format);
    crops.set(key, blob);
    files.push({ name: `${safeName(item.name)}_${size}.${format === "jpeg" ? "jpg" : "png"}`, blob, updatedAt: project.updatedAt });
  }
  const output = slot ? files[0] : {
    blob: await buildZipBlob(files),
    name: `${safeName(project.projectName || project.title)}-${files.length}张.zip`,
  };
  await inspectPromoProject(scope, project.id, async (latest) => {
    if (!latest || await capturePromoScope() !== scope) throw new Error("项目或账号已切换，导出已停止");
    if (slots.some((item) => !isDesignCurrent(latest, item.design) || latest.selected[item.design] !== project.selected[item.design] ||
      JSON.stringify(latest.crops[item.id]) !== JSON.stringify(project.crops[item.id]))) {
      throw new Error("设计或裁剪已更改，请重新导出");
    }
    downloadPromoBlob(output.blob, output.name);
  });
}
