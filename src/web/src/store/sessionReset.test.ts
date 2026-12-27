// @vitest-environment jsdom
import { expect, it, vi } from "vitest";
import { createQueryClient } from "@/lib/queryClient";
import { resetWorkspaceSession, useAppStore } from "./appStore";

vi.hoisted(() => vi.stubGlobal("localStorage", window.sessionStorage));

it("切换工作区销毁查询、标签、代理凭据和缓存页面", () => {
  const qc = createQueryClient();
  qc.setQueryData(["private"], "private");
  useAppStore.getState().openTab({ key: "/a", title: "页面" });
  useAppStore.setState({
    impersonationToken: "secret",
    impersonationInfo: { tenantName: "租户", username: "用户", reason: "测试" },
  });
  expect(localStorage.getItem("secondadmin-app")).not.toContain("secret");
  const version = useAppStore.getState().keepAliveVersion;
  resetWorkspaceSession(qc);
  expect(qc.getQueryCache().getAll()).toHaveLength(0);
  expect(useAppStore.getState()).toMatchObject({
    tabs: [],
    activeTabKey: "",
    keepAliveVersion: version + 1,
    impersonationToken: null,
    impersonationInfo: null,
  });
});

it("开始代理和恢复平台均不复用上一次的工作区", () => {
  const qc = createQueryClient();
  const info = { tenantName: "目标租户", username: "用户", reason: "协助" };
  resetWorkspaceSession(qc, "platform", { token: "token", info });
  expect(useAppStore.getState().impersonationInfo).toEqual(info);
  qc.setQueryData(["menus"], ["代理菜单"]);
  resetWorkspaceSession(qc, "platform");
  expect(qc.getQueryData(["menus"])).toBeUndefined();
  expect(useAppStore.getState()).toMatchObject({
    workspaceMode: "platform",
    impersonationToken: null,
    impersonationInfo: null,
  });
});
