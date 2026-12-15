import { canvasModelHasCapability } from "@/lib/api";
import { promoReferenceModels } from "@/lib/game-promo/model-parameters";
import type { useImageModelCatalog } from "@/lib/use-image-model-catalog";
import type { PromoProject } from "@/store/game-promo-projects";

export function promoModels(catalog: ReturnType<typeof useImageModelCatalog>, project?: PromoProject) {
  const imageModels = promoReferenceModels(catalog.models);
  const chatModels = catalog.items.filter((model) => model.enabled !== false &&
    (model.group_modes?.length ? model.group_modes.includes("chat") : canvasModelHasCapability(model, "chat") || model.kind === "both"));
  const permitsImageModel = (id: string) => catalog.permits(id) && imageModels.some((model) => model.id === id);
  return {
    imageModels, chatModels, permitsImageModel,
    imageAvailable: imageModels.some((model) => model.id === project?.imageModel),
    chatAvailable: chatModels.some((model) => model.id === project?.chatModel),
  };
}
