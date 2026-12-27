import type { QueryClient } from "@tanstack/react-query";
import { create } from "zustand";
import { persist } from "zustand/middleware";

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
type State = {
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
  qc.clear();
  useAppStore.setState((s) => ({
    ...remaining([], ""),
    keepAliveVersion: s.keepAliveVersion + 1,
    workspaceMode: mode ?? s.workspaceMode,
    impersonationToken: proxy?.token ?? null,
    impersonationInfo: proxy?.info ?? null,
  }));
}
