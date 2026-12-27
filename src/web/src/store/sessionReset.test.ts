// @vitest-environment jsdom
import { expect, it, vi } from "vitest";
import { createQueryClient } from "@/lib/queryClient";
import {
  publishSessionChange,
  resetWorkspaceSession,
  subscribeCrossTabSession,
  useAppStore,
} from "./appStore";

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

it.each(["storage", "BroadcastChannel"])(
  "%s 通知立即取消查询并销毁工作区",
  (source) => {
    const qc = createQueryClient();
    const cancel = vi.spyOn(qc, "cancelQueries");
    const invalidated = vi.fn();
    const close = vi.fn();
    let receive: ((event: MessageEvent) => void) | undefined;
    vi.stubGlobal(
      "BroadcastChannel",
      class {
        set onmessage(fn: (event: MessageEvent) => void) {
          receive = fn;
        }
        close = close;
        postMessage = vi.fn();
      },
    );
    const marker = { sessionId: "a", tenantId: "1", mode: "tenant" } as const;
    publishSessionChange(marker);
    const unsubscribe = subscribeCrossTabSession(qc, invalidated);
    try {
      qc.setQueryData(["private"], true);
      useAppStore.getState().openTab({ key: "/", title: "工作台" });
      const { sessionEpoch, keepAliveVersion } = useAppStore.getState();
      const data = { ...marker, epoch: "changed", sessionId: "b" };
      const key = "secondadmin-session-epoch";
      const notify = () => {
        if (source === "storage") {
          localStorage.setItem(key, JSON.stringify(data));
          window.dispatchEvent(
            new StorageEvent("storage", {
              key,
              newValue: JSON.stringify(data),
            }),
          );
        } else receive?.(new MessageEvent("message", { data }));
      };
      notify();
      notify();
      expect(cancel).toHaveBeenCalledOnce();
      expect(qc.getQueryCache().getAll()).toHaveLength(0);
      expect(useAppStore.getState()).toMatchObject({
        sessionEpoch: sessionEpoch + 1,
        sessionInvalidated: true,
        tabs: [],
        keepAliveVersion: keepAliveVersion + 1,
      });
      expect(invalidated).toHaveBeenCalledOnce();
    } finally {
      unsubscribe();
      vi.unstubAllGlobals();
      vi.stubGlobal("localStorage", window.sessionStorage);
    }
    expect(close).toHaveBeenCalledTimes(2);
  },
);
