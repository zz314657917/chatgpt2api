import { useRef, useState } from "react";
import { Download, Image as ImageIcon, ImagePlus, LoaderCircle, SlidersHorizontal } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle, DialogTrigger } from "@/components/ui/dialog";
import { Textarea } from "@/components/ui/textarea";
import { activePromoBatch, designSignature, isDesignCurrent } from "@/lib/game-promo/batch";
import { activeStatus, DEFAULT_CROP, DESIGNS, SLOTS } from "@/lib/game-promo/core";
import { cn } from "@/lib/utils";
import type { PromoProject } from "@/store/game-promo-projects";
import { ClickablePromoImage, CropPreview } from "./crop-preview";

const statusLabels: Record<string, string> = {
  submitting: "正在提交", queued: "排队中", running: "生成中", success: "已完成", error: "失败", cancelled: "已取消",
};

type DesignGalleryProps = {
  project: PromoProject;
  busy: boolean;
  checked: string[];
  onChecked: (ids: string[]) => void;
  canGenerate: boolean;
  onGenerate: (design: string, correction: string) => void;
  onReplace: (design: string, file: File) => void;
  onCancel: (taskId: string) => void;
  onChange: (fn: (project: PromoProject) => PromoProject) => void;
};

function DesignCard({
  design, project, busy, checked, onChecked, canGenerate, onGenerate, onReplace, onCancel, onChange,
}: DesignGalleryProps & { design: typeof DESIGNS[number] }) {
  const [open, setOpen] = useState(false);
  const [correction, setCorrection] = useState("");
  const upload = useRef<HTMLInputElement>(null);
  const id = design.id;
  const hero = id === "hero";
  const versions = project.versions[id] || [];
  const selected = versions.find((v) => v.id === project.selected[id]);
  const working = versions.findLast((v) => activeStatus(v.status));
  const current = isDesignCurrent(project, id);
  const source = current ? selected?.source : undefined;
  const stale = !current && selected?.status === "success" && Boolean(selected.source);
  const status = working?.status ?? selected?.status;
  const statusLabel = working ? statusLabels[working.status]
    : stale ? "待更新"
      : current && hero && project.heroApproved === selected?.id ? "已确认"
        : statusLabels[status || ""] || "待生成";
  const failed = !working && (status === "error" || status === "cancelled");
  const replaceDisabled = busy || Boolean(working || activePromoBatch(project));
  const selectedForBatch = checked.includes(id);
  const output = SLOTS.find((slot) => slot.design === id)!;
  const dimensions = hero ? design.ratio : `${output.width}×${output.height}`;

  return (
    <article aria-label={design.name} className={cn(
      "flex min-w-0 flex-col overflow-hidden rounded-xl border bg-card",
      selectedForBatch && "border-primary/55 ring-1 ring-primary/20",
      hero && "col-span-2",
    )}>
      {source ? (
        <div className="relative overflow-hidden bg-muted/50">
          <ClickablePromoImage source={source} alt={design.name} className={cn(
            "w-full object-contain",
            hero ? "aspect-video max-h-64" : "aspect-[4/3] max-h-36",
          )} />
        </div>
      ) : !working && !stale && !failed ? (
        <button type="button" aria-label={`添加${design.name}`} onClick={() => upload.current?.click()} disabled={replaceDisabled}
          className={cn("flex items-center justify-center gap-1.5 bg-muted/25 text-xs text-muted-foreground transition-colors hover:bg-accent hover:text-foreground",
            hero ? "min-h-24" : "min-h-14")}>
          <ImagePlus className="size-4" />{hero ? "上传已有主图" : "上传"}
        </button>
      ) : (
        <div className={cn(
          "flex items-center justify-center gap-1.5 bg-muted/30 text-xs text-muted-foreground",
          hero ? "min-h-24" : "min-h-14",
        )}>
          {working ? <LoaderCircle aria-hidden="true" className="size-4 animate-spin" />
            : <ImageIcon aria-hidden="true" className="size-4 opacity-60" />}
          <span>{stale && !working ? "旧图见历史" : working ? statusLabel : "可单张重试"}</span>
        </div>
      )}
      <div className="flex min-w-0 flex-1 items-center gap-1 border-t px-1.5 py-1 @min-[360px]:gap-2 @min-[360px]:px-2">
        <label className="grid size-9 shrink-0 cursor-pointer place-items-center rounded-md hover:bg-accent has-[:focus-visible]:ring-2 has-[:focus-visible]:ring-ring">
          <input
            type="checkbox"
            aria-label={`勾选${design.name}`}
            className="size-4 cursor-pointer accent-primary"
            checked={selectedForBatch}
            onChange={(e) => onChecked(e.target.checked ? [...checked, id] : checked.filter((value) => value !== id))}
          />
        </label>
        <div className="min-w-0 flex-1">
          <h3 className="truncate text-xs font-semibold" title={design.name}>{design.name}</h3>
          <p className={cn("truncate text-[11px] tabular-nums text-muted-foreground", failed && "text-destructive")}>
            <span className={hero ? undefined : "hidden @min-[420px]:inline"}>{dimensions} · </span>{statusLabel}
          </p>
        </div>
        <Dialog open={open} onOpenChange={setOpen}>
          <DialogTrigger asChild>
            <Button type="button" size="icon" variant="ghost" className="size-9 shrink-0" aria-label={`${design.name}操作`} title={`${design.name}操作`}>
              <SlidersHorizontal className="size-4" />
            </Button>
          </DialogTrigger>
          <DialogContent className="max-h-[85dvh] overflow-y-auto">
            <DialogHeader className="pr-7">
              <DialogTitle>{design.name}</DialogTitle>
              <DialogDescription>{dimensions} · {statusLabel}{stale ? "。旧版本保留在历史中。" : ""}</DialogDescription>
            </DialogHeader>
            {failed && selected?.error ? <p className="wrap-anywhere text-xs text-destructive">{selected.error}</p> : null}
            <label className="space-y-1.5 text-sm font-medium">
              <span>单张修正</span>
              <Textarea value={correction} placeholder="例如保留角色，减少背景装饰" onChange={(e) => setCorrection(e.target.value)} />
            </label>
            <div className="flex flex-wrap gap-2">
              <Button type="button" disabled={!canGenerate} onClick={() => { onGenerate(id, correction.trim()); setOpen(false); }}>
                {failed ? "重试" : versions.length ? "重生成" : hero ? "生成主图" : "生成设计"}
              </Button>
              <Button type="button" variant="outline" disabled={replaceDisabled} onClick={() => upload.current?.click()}>上传替换</Button>
              {working?.taskId ? <Button type="button" variant="outline" onClick={() => { onCancel(working.taskId!); setOpen(false); }}>取消任务</Button> : null}
            </div>
            <section aria-label={`${design.name}历史版本`} className="space-y-2 border-t pt-3">
              <h4 className="text-sm font-semibold">历史版本 <span className="ml-1 font-normal text-muted-foreground">{versions.length}</span></h4>
              {versions.length === 0 ? <p className="text-xs text-muted-foreground">生成或上传后可在这里查看版本。</p> : null}
              {versions.slice().reverse().map((version, index) => {
                const selectedVersion = selected?.id === version.id;
                return (
                  <div key={version.id} className="flex min-w-0 flex-wrap items-center gap-2 rounded-lg border p-2">
                    {version.source ? <div className="w-16 shrink-0 overflow-hidden rounded bg-muted">
                      <ClickablePromoImage source={version.source} alt={`${design.name}版本 ${versions.length - index}`} className="aspect-[4/3] w-full object-contain" />
                    </div> : null}
                    <div className="min-w-0 flex-1 text-xs">
                      <p className="font-medium">版本 {versions.length - index} · {version.status === "success" && version.signature !== designSignature(project, id) ? "待更新" : statusLabels[version.status] || version.status}</p>
                      <p className="text-muted-foreground">{new Date(version.createdAt).toLocaleString()}</p>
                      {version.error ? <p title={version.error} className="truncate text-destructive">{version.error}</p> : null}
                    </div>
                    {selectedVersion ? <span className="p-2 text-xs text-muted-foreground">已选中</span>
                      : version.status === "success" && version.source ? (
                        <Button type="button" size="sm" variant="outline" disabled={replaceDisabled} onClick={() => {
                          onChange((p) => ({
                            ...p,
                            selected: { ...p.selected, [id]: version.id },
                            heroApproved: hero ? undefined : p.heroApproved,
                          }));
                        }}>选择此版</Button>
                      ) : null}
                  </div>
                );
              })}
            </section>
          </DialogContent>
        </Dialog>
        <input ref={upload} type="file" accept="image/png,image/jpeg,image/webp" aria-label={`上传替换${design.name}`}
          className="hidden" disabled={replaceDisabled} onChange={(e) => {
            const file = e.currentTarget.files?.[0];
            e.currentTarget.value = "";
            if (file) { onReplace(id, file); setOpen(false); }
          }} />
      </div>
    </article>
  );
}

export function DesignGallery(props: DesignGalleryProps) {
  const { project, canGenerate } = props;
  const approvedHero = Boolean(project.heroApproved && project.heroApproved === project.selected.hero && isDesignCurrent(project, "hero"));
  return (
    <div className="grid min-w-0 grid-cols-2 gap-2.5">
      {DESIGNS.map((design) => <DesignCard key={`${project.id}:${design.id}`} {...props} design={design} canGenerate={canGenerate && (design.id === "hero" || approvedHero)} />)}
    </div>
  );
}

type Slot = typeof SLOTS[number];
type SizeGalleryProps = {
  project: PromoProject;
  busy: boolean;
  onDownload: (slot: Slot) => void;
  onChange: (fn: (project: PromoProject) => PromoProject) => void;
};

const sizeGroups = Array.from(SLOTS.reduce((groups, slot) => {
  const key = `${slot.width}x${slot.height}:${slot.design}`;
  const group = groups.get(key);
  if (group) group.push(slot);
  else groups.set(key, [slot]);
  return groups;
}, new Map<string, Slot[]>()).values());

export function SizeGallery({ project, busy, onDownload, onChange }: SizeGalleryProps) {
  return (
    <div className="columns-1 gap-2.5 @min-[460px]:columns-2">
      {sizeGroups.map((slots) => {
        const slot = slots[0];
        const selected = project.versions[slot.design]?.find((version) => version.id === project.selected[slot.design]);
        const source = isDesignCurrent(project, slot.design) ? selected?.source : undefined;
        const designName = DESIGNS.find((design) => design.id === slot.design)?.name;
        const missingLabel = selected?.status === "success" && selected.source ? `${designName}待更新` : `缺少${designName}`;
        return (
          <article key={slot.id} className="mb-2.5 break-inside-avoid space-y-2 rounded-xl border bg-card p-2.5">
            <div className="flex min-w-0 items-center justify-between gap-2">
              <h3 className="truncate text-xs font-semibold">{slots.length > 1 ? `共用 · ${slots.length} 个位置` : slot.name}</h3>
              <span className="shrink-0 text-xs tabular-nums text-muted-foreground">{slot.width}×{slot.height}</span>
            </div>
            {source ? <CropPreview key={`${project.id}:${selected?.id}`} source={source} width={slot.width} height={slot.height} crop={project.crops[slot.id] || DEFAULT_CROP} onChange={(crop) => onChange((p) => ({
              ...p, crops: { ...p.crops, ...Object.fromEntries(slots.map((item) => [item.id, crop])) },
            }))} /> : (
              <div className="flex min-h-12 items-center justify-center gap-1.5 rounded-md bg-muted/30 text-xs text-muted-foreground">
                <ImageIcon aria-hidden="true" className="size-3.5 opacity-60" />{missingLabel}
              </div>
            )}
            <ul className="flex flex-wrap gap-1.5">
              {slots.map((item) => <li key={item.id}>
                <Button type="button" size="sm" variant="outline" className="h-8 px-2 text-xs" aria-label={`导出${item.name}`} disabled={busy || !source} onClick={() => onDownload(item)}>
                  <Download className="size-3.5" />{slots.length > 1 ? item.name : "导出"}
                </Button>
              </li>)}
            </ul>
          </article>
        );
      })}
    </div>
  );
}
