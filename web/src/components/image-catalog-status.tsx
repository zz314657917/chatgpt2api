import type { useImageModelCatalog } from "@/lib/use-image-model-catalog";

export function ImageCatalogStatus({ catalog, emptyText = "当前账号没有可用的生图模型" }: {
  catalog: ReturnType<typeof useImageModelCatalog>;
  emptyText?: string;
}) {
  if (!catalog.loading && !catalog.error && catalog.models.length) return null;
  return (
    <div role="status" className="flex flex-wrap items-center gap-2 text-xs text-muted-foreground">
      <span>{catalog.loading ? "正在读取图片模型…" : catalog.error || emptyText}</span>
      {!catalog.loading && <button type="button" onClick={catalog.retry} className="text-primary underline">
        {catalog.error ? "重试" : "刷新模型"}
      </button>}
    </div>
  );
}
