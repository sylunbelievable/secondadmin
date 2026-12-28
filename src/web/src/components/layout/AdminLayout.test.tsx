// @vitest-environment jsdom
import { screen } from "@testing-library/react";
import type { ReactNode } from "react";
import { expect, it, vi } from "vitest";
import type { MenuRecord } from "@/api/generated";
import { renderPage } from "@/features/renderPage.testUtils";
import { useAppStore } from "@/store/appStore";
import { AdminLayout, navigation } from "./AdminLayout";
import styles from "./AdminLayout.module.css";

vi.hoisted(() => vi.stubGlobal("localStorage", window.sessionStorage));
vi.hoisted(() =>
  vi.stubGlobal("matchMedia", () => ({
    matches: false,
    addEventListener: vi.fn(),
  })),
);
vi.mock("@tanstack/react-router", () => ({
  CatchBoundary: ({ children }: { children: ReactNode }) => children,
  Outlet: () => null,
  useLocation: (options?: object) =>
    options ? "/" : { pathname: "/", href: "/" },
  useNavigate: () => vi.fn(),
}));
function node(path: string, props: Partial<MenuRecord> = {}): MenuRecord {
  return {
    id: path,
    path,
    type: 2,
    name: path,
    permission: "",
    icon: "",
    code: path,
    sort: 1,
    status: 1,
    component: "",
    visible: true,
    parentId: null,
    ...props,
  };
}
it("递归收集隐藏项与按钮权限，菜单去重且保留图标", () => {
  const { items, access } = navigation(false, [
    node("/dashboard"),
    node("/users", {
      icon: "UserOutlined",
      children: [
        node("/button", {
          type: 3,
          code: "unlock",
          permission: "users:unlock",
        }),
      ],
    }),
    node("/hidden", {
      visible: false,
      children: [node("/child", { type: 3, permission: "hidden:update" })],
    }),
    node("/dir", { type: 1, children: [node("/settings")] }),
    node("/empty", { type: 1, children: [node("/other", { type: 3 })] }),
  ]);

  for (const code of [
    "unlock",
    "users:unlock",
    "hidden:update",
    "/hidden",
    "/child",
  ])
    expect(access.codes.has(code)).toBe(true);
  expect(items.map((item) => item?.key)).toEqual(["/", "/users", "group-/dir"]);
  expect(items[1]).not.toHaveProperty("children");
  expect(items[2]).toMatchObject({
    children: [{ key: "/settings", icon: expect.anything() }],
  });
  for (const item of [...items, ...navigation(true).items])
    expect(item).toHaveProperty("icon", expect.anything());
});
it("标签栏位于页头和内容之间且无底部外边距", async () => {
  useAppStore.setState({ workspaceMode: "platform" });
  const { container } = renderPage(
    <AdminLayout
      refreshing={false}
      identity={{
        displayName: "管理员",
        avatar: {},
        principal: {
          sessionId: "sid",
          userId: "1",
          username: "test",
          tenantId: "0",
          isPlatformAdmin: true,
          isImpersonation: false,
        },
      }}
    />,
  );
  const tabs = await screen.findByRole("tablist");
  const bar = container.querySelector("header")?.nextElementSibling;
  expect(bar?.classList.contains(styles.tabBar)).toBe(true);
  expect(bar?.contains(tabs)).toBe(true);
  expect(bar?.nextElementSibling).toBe(container.querySelector("main"));
  expect(tabs.style.marginBottom).toBe("0px");
});
