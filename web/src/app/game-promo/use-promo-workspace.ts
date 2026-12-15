import { useCallback, useEffect, useRef, useState } from "react";
import { startPromoPolling } from "@/lib/game-promo/tasks";
import {
  capturePromoScope, clonePromoProject, listPromoProjects, mutatePromoProjects, newPromoCampaign,
  newPromoProject, updatePromoProject, type PromoProject,
} from "@/store/game-promo-projects";

const selectionKey = (scope: string) => `chatgpt2api.game-promo.active:${scope}`;

export function usePromoWorkspace(scope: string, permitsImageModel: (id: string) => boolean) {
  const [projects, setProjects] = useState<PromoProject[]>([]);
  const [selected, setSelected] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const revision = useRef(0);
  const mounted = useRef(false);
  const permitRef = useRef(permitsImageModel);
  permitRef.current = permitsImageModel;
  const capturePermit = useCallback(() => permitRef.current, []);
  const project = projects.find((p) => p.id === selected);

  const refresh = useCallback(async () => {
    // Ignore reads overtaken by a keystroke or a more recent read.
    const request = ++revision.current;
    const next = await listPromoProjects(scope);
    if (!mounted.current || revision.current !== request) return;
    setProjects(next);
    setSelected((current) => next.some((p) => p.id === current) ? current : next[0]?.id || "");
  }, [scope]);

  useEffect(() => {
    let live = true;
    mounted.current = true;
    async function load() {
      let items = await listPromoProjects(scope);
      if (!live) return;
      if (!items.length) {
        items = await mutatePromoProjects(scope, (existing) => {
          const next = existing.length ? existing : [newPromoProject()];
          return { items: next, result: next };
        });
      }
      if (!live) return;
      let lastId = "";
      try { lastId = localStorage.getItem(selectionKey(scope)) || ""; }
      catch { /* The browser may block local storage. */ }
      setProjects(items);
      setSelected(items.find((p) => p.id === lastId)?.id || items[0].id);
    }
    void load().catch((e) => live && setError(String(e)));
    return () => { live = false; mounted.current = false; };
  }, [scope]);

  useEffect(() => {
    if (!selected) return;
    try { localStorage.setItem(selectionKey(scope), selected); }
    catch { /* Selection can still be changed in this session. */ }
  }, [scope, selected]);

  const ready = Boolean(selected);
  useEffect(() => ready ? startPromoPolling(scope, capturePermit, refresh, setError) : undefined,
    [scope, ready, capturePermit, refresh]);

  async function run(operation: () => Promise<unknown>, blocking = false) {
    setError("");
    if (blocking) setBusy(true);
    try { await operation(); await refresh(); }
    catch (e) {
      setError(e instanceof Error ? e.message : String(e));
      await refresh().catch(() => undefined);
    } finally {
      if (blocking) setBusy(false);
    }
  }

  function change(update: (p: PromoProject) => PromoProject, invalidate = false) {
    if (!project) return;
    revision.current++;
    const apply = (p: PromoProject) => {
      const next = update(p);
      return invalidate ? { ...next, copyConfirmed: false, heroApproved: undefined } : next;
    };
    setProjects((items) => items.map((p) => p.id === selected ? apply(p) : p));
    setError("");
    // The store serializes writes. Polling reconciles changes from other tabs.
    void updatePromoProject(scope, selected, apply).catch((e) => {
      setError(`本地保存失败，${e instanceof Error ? e.message : String(e)}`);
      void refresh().catch(() => undefined);
    });
  }

  function selectProject(id: string) {
    setError("");
    setSelected(id);
  }

  function create(original?: PromoProject, campaign = false) {
    void run(async () => {
      const next = await mutatePromoProjects(scope, (items) => {
        const source = items.find((p) => p.id === original?.id);
        if (original && !source) throw new Error("原项目已删除");
        const p = !source ? newPromoProject() : campaign ? newPromoCampaign(source) : clonePromoProject(source);
        const updated = [...items, p];
        return { items: updated, result: { updated, id: p.id } };
      });
      setProjects(next.updated);
      selectProject(next.id);
    }, true);
  }

  const sidebarProps = {
    projects, selected, busy,
    onSelect: selectProject,
    onCreate: () => create(),
    onCopy: (original: PromoProject) => create(original),
    onCampaign: (original: PromoProject) => create(original, true),
    onRename: (id: string, projectName: string) => void run(() =>
      updatePromoProject(scope, id, (p) => ({ ...p, projectName }))),
    onDelete: (original: PromoProject) => {
      if (!window.confirm(`删除“${original.projectName || original.title}”及本地历史？已提交的任务会继续运行。`)) return;
      void run(() => mutatePromoProjects(scope, (items) => {
        const remaining = items.filter((p) => p.id !== original.id);
        return { items: remaining.length ? remaining : [newPromoProject()], result: undefined };
      }), true);
    },
  };
  return { project, sidebarProps, run, refresh, change, busy, error, setError };
}

export function usePromoScope(subjectId?: string, provider?: string, role?: string) {
  const identity = JSON.stringify([subjectId, provider, role]);
  const [state, setState] = useState({ identity: "", scope: "", error: "" });
  useEffect(() => {
    if (!subjectId) return;
    let live = true;
    void capturePromoScope().then((scope) => {
      if (live) setState({ identity, scope, error: "" });
    }).catch((e) => live && setState({ identity, scope: "", error: String(e) }));
    return () => { live = false; };
  }, [subjectId, identity]);
  return state.identity === identity ? state : { scope: "", error: "" };
}
