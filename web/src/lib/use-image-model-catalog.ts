import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { availableImageModels, fetchCanvasModelCatalog, SUB2API_BINDING_CHANGED_EVENT, type CanvasModelOption } from "@/lib/api";
import { getCachedAuthSession } from "@/lib/session";
import type { StoredAuthSession } from "@/store/auth";

const EMPTY: CanvasModelOption[] = [];

function bindingIdentity(session: StoredAuthSession | null | undefined) {
  return session ? JSON.stringify([session.provider, session.subjectId, session.role, session.key,
    session.sub2api?.api_key_id, session.sub2api?.group_id]) : null;
}

export function useImageModelCatalog(session: StoredAuthSession | null) {
  const [revision, setRevision] = useState(0);
  const identity = bindingIdentity(session);
  const scope = identity && JSON.stringify([identity, revision]);
  const activeScope = useRef<string | null>(null);
  const retry = useCallback(() => {
    activeScope.current = null;
    setRevision((previous) => previous + 1);
  }, []);
  const [result, setResult] = useState<{ scope: string; items: CanvasModelOption[]; error: string } | null>(null);

  useLayoutEffect(() => {
    activeScope.current = scope;
    window.addEventListener(SUB2API_BINDING_CHANGED_EVENT, retry);
    return () => {
      activeScope.current = null;
      window.removeEventListener(SUB2API_BINDING_CHANGED_EVENT, retry);
    };
  }, [scope, retry]);
  useEffect(() => {
    if (!scope) return;
    const controller = new AbortController();
    void fetchCanvasModelCatalog(controller.signal).then(({ items, imageError }) => {
      if (!controller.signal.aborted) setResult({ scope, items, error: imageError });
    }).catch(() => {
      if (!controller.signal.aborted) setResult({ scope, items: EMPTY, error: "图片模型目录读取失败" });
    });
    return () => controller.abort();
  }, [scope]);

  const current = result?.scope === scope ? result : null;
  const items = current?.items ?? EMPTY;
  const error = current?.error ?? "";
  const models = useMemo(() => error ? EMPTY : availableImageModels(items), [items, error]);
  // Old async submissions must not resume under a replacement binding.
  const permits = useCallback((id: string) => Boolean(scope && activeScope.current === scope &&
    identity === bindingIdentity(getCachedAuthSession()) && models.some((model) => model.id === id)),
  [identity, models, scope]);
  return { items, models, error, loading: !!scope && !current, retry, permits };
}
