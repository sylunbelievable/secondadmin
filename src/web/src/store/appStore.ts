import type { QueryClient } from "@tanstack/react-query";
import { z } from "zod";
import { create } from "zustand";
import { persist } from "zustand/middleware";
import type { Identity } from "@/api/generated";

/** 标签键使用路由路径，跳转地址保留筛选参数。 */
export type TabItem = { key: string; title: string; href?: string };
/** 平台与租户的工作区边界。 */
export type WorkspaceMode = "tenant" | "platform";
/** 代理提示条所需的身份信息。 */
export type ImpersonationInfo = {
  tenantName: string;
  username: string;
  reason: string;
};
const markerKey = "secondadmin-session-epoch";
const channelName = "secondadmin-session";
const markerSchema = z.object({
  epoch: z.string().min(1),
  sessionId: z.string().nullable(),
  tenantId: z.string().nullable(),
  mode: z.enum(["tenant", "platform"]),
});
type Marker = z.infer<typeof markerSchema>;

function readMarker(): Marker | null {
  const raw = globalThis.localStorage?.getItem(markerKey);
  if (!raw) return null;
  try {
    return markerSchema.safeParse(JSON.parse(raw)).data ?? null;
  } catch {
    return null;
  }
}
type State = {
  boundMarker: Marker | null;
  activeSessionId: string | null;
  activeTenantId: string | null;
  sessionEpoch: number;
  sessionInvalidated: boolean;
  platformIdentity: Pick<Marker, "sessionId" | "tenantId"> | null;
  collapsed: boolean;
  workspaceMode: WorkspaceMode;
  tabs: TabItem[];
  activeTabKey: string;
  keepAliveVersion: number;
  impersonationToken: string | null;
  impersonationInfo: ImpersonationInfo | null;
  setCollapsed: (collapsed: boolean) => void;
  openTab: (tab: TabItem) => void;
  closeTab: (key: string) => void;
  closeOtherTabs: (key: string) => void;
  closeRightTabs: (key: string) => void;
  closeAllTabs: () => void;
};
function remaining(tabs: TabItem[], active: string) {
  return {
    tabs,
    activeTabKey: tabs.some((tab) => tab.key === active)
      ? active
      : (tabs.at(-1)?.key ?? ""),
  };
}
/** 仅保存界面偏好，代理令牌和已访问页面只在内存中保留。 */
export const useAppStore = create<State>()(
  persist(
    (set) => ({
      boundMarker: readMarker(),
      activeSessionId: null,
      activeTenantId: null,
      sessionEpoch: 0,
      sessionInvalidated: false,
      platformIdentity: null,
      collapsed: false,
      workspaceMode: "tenant",
      tabs: [],
      activeTabKey: "",
      keepAliveVersion: 0,
      impersonationToken: null,
      impersonationInfo: null,
      setCollapsed: (collapsed) => set({ collapsed }),
      openTab: (tab) =>
        set(({ tabs }) => ({
          activeTabKey: tab.key,
          tabs: tabs.some((t) => t.key === tab.key)
            ? tabs.map((t) => (t.key === tab.key ? tab : t))
            : [...tabs, tab],
        })),
      closeTab: (key) =>
        set((s) =>
          remaining(
            s.tabs.filter((t) => t.key !== key),
            s.activeTabKey,
          ),
        ),
      closeOtherTabs: (key) =>
        set((s) =>
          remaining(
            s.tabs.filter((t) => t.key === key),
            key,
          ),
        ),
      closeRightTabs: (key) =>
        set((s) =>
          remaining(
            s.tabs.slice(0, s.tabs.findIndex((t) => t.key === key) + 1),
            s.activeTabKey,
          ),
        ),
      closeAllTabs: () => set(remaining([], "")),
    }),
    {
      name: "secondadmin-app",
      partialize: ({ collapsed, workspaceMode }) => ({
        collapsed,
        workspaceMode,
      }),
    },
  ),
);

/** 切租户、注销和切换代理时先清查询，再一次性替换身份并销毁旧页面缓存。 */
export function resetWorkspaceSession(
  qc: QueryClient,
  mode?: WorkspaceMode,
  proxy?: { token: string; info: ImpersonationInfo },
) {
  const state = useAppStore.getState();
  // 注销和改密共用此入口，收到外部失效通知时禁止反向广播。
  if (!mode && !state.sessionInvalidated) {
    if (isSessionInvalidated()) invalidateSession();
    else
      publishSessionChange({
        sessionId: null,
        tenantId: null,
        mode: state.workspaceMode,
      });
  }
  qc.clear();
  useAppStore.setState((s) => ({
    platformIdentity: proxy
      ? { sessionId: state.activeSessionId, tenantId: state.activeTenantId }
      : null,
    ...remaining([], ""),
    keepAliveVersion: s.keepAliveVersion + 1,
    workspaceMode: mode ?? s.workspaceMode,
    impersonationToken: proxy?.token ?? null,
    impersonationInfo: proxy?.info ?? null,
  }));
}

/** 本地代次只增不减，用于识别跨越身份切换的请求。 */
export const getSessionEpoch = () => useAppStore.getState().sessionEpoch;
/** 当前标签页已确认的会话编号。 */
export const getActiveSessionId = () => useAppStore.getState().activeSessionId;
/** 事件到达前也要同步核对共享标记。 */
export function isSessionInvalidated() {
  const { sessionInvalidated, boundMarker } = useAppStore.getState();
  const current = readMarker();
  return (
    sessionInvalidated ||
    current?.epoch !== boundMarker?.epoch ||
    current?.sessionId !== boundMarker?.sessionId ||
    current?.tenantId !== boundMarker?.tenantId ||
    current?.mode !== boundMarker?.mode
  );
}

/** 本地身份切换只发布编号，代理令牌始终留在内存。 */
export function publishSessionChange({
  sessionId,
  tenantId,
  mode,
}: Omit<Marker, "epoch">) {
  const epoch = crypto.getRandomValues(new Uint32Array(4)).join("-");
  const marker = { epoch, sessionId, tenantId, mode };
  globalThis.localStorage?.setItem(markerKey, JSON.stringify(marker));
  useAppStore.setState((s) => ({
    boundMarker: marker,
    activeSessionId: sessionId,
    activeTenantId: tenantId,
    sessionEpoch: s.sessionEpoch + 1,
    sessionInvalidated: sessionId === null,
  }));
  if (
    typeof window !== "undefined" &&
    typeof BroadcastChannel !== "undefined"
  ) {
    const channel = new BroadcastChannel(channelName);
    channel.postMessage(marker);
    channel.close();
  }
}

/** 失效只影响本页，保留其他标签页刚写入的标记。 */
export function invalidateSession() {
  if (useAppStore.getState().sessionInvalidated) return;
  useAppStore.setState((s) => ({
    workspaceMode: readMarker()?.mode ?? s.workspaceMode,
    sessionInvalidated: true,
    sessionEpoch: s.sessionEpoch + 1,
    activeSessionId: null,
    activeTenantId: null,
  }));
}

/** 首次加载绑定身份，后续响应不得替换已绑定的会话。 */
export function syncActiveIdentity({ principal }: Identity) {
  const { activeSessionId, activeTenantId, boundMarker } =
    useAppStore.getState();
  const { sessionId, tenantId } = principal;
  if (
    isSessionInvalidated() ||
    (activeSessionId &&
      (activeSessionId !== sessionId || activeTenantId !== tenantId)) ||
    (boundMarker?.sessionId &&
      (boundMarker.sessionId !== sessionId ||
        boundMarker.tenantId !== tenantId))
  ) {
    invalidateSession();
    return false;
  }
  useAppStore.setState({
    activeSessionId: sessionId,
    activeTenantId: tenantId,
  });
  return true;
}

/** 双通道事件共用失效入口，同一轮切换只清理一次。 */
export function subscribeCrossTabSession(
  qc: QueryClient,
  onInvalidated: () => void,
) {
  const channel =
    typeof BroadcastChannel === "undefined"
      ? null
      : new BroadcastChannel(channelName);
  function receive(epoch?: string) {
    const { boundMarker, sessionInvalidated } = useAppStore.getState();
    if (
      sessionInvalidated ||
      (epoch && epoch === boundMarker?.epoch && !isSessionInvalidated())
    )
      return;
    invalidateSession();
  }
  const unsubscribe = useAppStore.subscribe((state, previous) => {
    if (
      state.sessionInvalidated &&
      !previous.sessionInvalidated &&
      state.boundMarker === previous.boundMarker
    ) {
      void qc.cancelQueries();
      resetWorkspaceSession(qc);
      onInvalidated();
    }
  });
  function storage(event: StorageEvent) {
    if (event.key === markerKey || event.key === null)
      receive(readMarker()?.epoch);
  }
  if (channel) channel.onmessage = (event) => receive(event.data?.epoch);
  window.addEventListener("storage", storage);
  if (useAppStore.getState().sessionInvalidated) onInvalidated();
  else if (isSessionInvalidated()) receive();
  return () => {
    window.removeEventListener("storage", storage);
    unsubscribe();
    channel?.close();
  };
}
