// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  createMemoryHistory,
  createRouter,
  RouterProvider,
} from "@tanstack/react-router";
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { App, ConfigProvider } from "antd";
import zhCN from "antd/locale/zh_CN";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import * as sdk from "@/api/generated";
import { PermissionContext } from "@/components/pro/Permission";
import { routeTree } from "@/routeTree.gen";
import * as store from "@/store/appStore";

vi.hoisted(() => vi.stubGlobal("localStorage", window.sessionStorage));
const id = "1234567890123456789";
vi.mock("@/components/Devtools", () => ({ Devtools: () => null }));
vi.mock("@/components/layout/AdminLayout", async () => ({
  AdminLayout: (await import("@tanstack/react-router")).Outlet,
}));
vi.mock("@/api/generated", async (importOriginal) => {
  const result = (data: unknown) => vi.fn(async () => ({ data: { data } }));
  return {
    ...(await importOriginal<typeof sdk>()),
    platformLogin: result({
      principal: { sessionId: "platform", tenantId: "0" },
    }),
    authMe: result({
      principal: { sessionId: "tenant", tenantId: "12", username: "test" },
    }),
    platformMe: result({
      principal: {
        sessionId: "platform",
        tenantId: "0",
        isPlatformAdmin: true,
      },
    }),
    systemPing: result({ engine: "gin", environment: "开发", status: "正常" }),
    deptList: result([]),
    userList: result({
      items: [
        {
          id: "1234567890123456789",
          username: "tester",
          avatar: {},
          status: 1,
        },
      ],
      total: 1,
    }),
    userUnlock: result({}),
    roleList: result({
      items: [{ id: "1234567890123456789", name: "审计员", status: 1 }],
      total: 1,
    }),
    apiEnabled: result(
      Array.from({ length: 500 }, (_, i) => ({
        id: String(i + 1),
        method: "GET",
        path: `/items/${i}`,
        code: "查询",
        groupName: "目录",
      })),
    ),
    menuEnabled: result([
      { id: "3", parentId: null, name: "目录" },
      { id: "4", parentId: "3", name: "子菜单" },
    ]),
    roleMenus: result({ menuIds: ["4", "5"] }),
    roleSetMenus: result({}),
    roleApis: result({ apiIds: ["1", "500"] }),
    roleSetApis: result({}),
    createTenant: result({}),
    updateTenant: result({}),
    listTenants: result({
      items: [
        {
          id: "12",
          name: "测试租户",
          status: 1,
          quota: { maxStorageBytes: 1048576, usedStorageBytes: 345 },
        },
      ],
      total: 1,
    }),
    listTenantUsers: result({
      items: [
        {
          id: "1234567890123456789",
          displayName: "测试",
          username: "test",
          status: 1,
        },
      ],
    }),
    platformImpersonate: result({
      accessToken: "proxy",
      principal: { sessionId: "tenant", tenantId: "12", username: "test" },
    }),
  };
});
const style = window.getComputedStyle.bind(window);
beforeEach(() => {
  vi.stubGlobal("localStorage", window.sessionStorage);
  localStorage.clear();
  vi.stubGlobal(
    "ResizeObserver",
    class {
      observe() {}
      unobserve() {}
      disconnect() {}
    },
  );
  vi.stubGlobal("matchMedia", () => ({
    matches: false,
    addListener: vi.fn(),
    removeListener: vi.fn(),
    addEventListener: vi.fn(),
    removeEventListener: vi.fn(),
  }));
  vi.stubGlobal("scrollTo", vi.fn());
  vi.stubGlobal("getComputedStyle", (el: Element) => style(el));
  vi.spyOn(HTMLElement.prototype, "offsetHeight", "get").mockReturnValue(180);
  vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockReturnValue(180);
  vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockReturnValue(320);
});
afterEach(() => {
  cleanup();
  store.useAppStore.setState(store.useAppStore.getInitialState());
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});
function mount(path: string, codes = ["roles:assign"]) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 30000 } },
  });
  const router = createRouter({
    routeTree,
    history: createMemoryHistory({ initialEntries: [path] }),
  });
  render(
    <ConfigProvider
      locale={zhCN}
      theme={{ zeroRuntime: true, token: { motion: false } }}
    >
      <App>
        <QueryClientProvider client={client}>
          <PermissionContext.Provider
            value={{ platform: false, codes: new Set(codes) }}
          >
            <RouterProvider router={router} />
          </PermissionContext.Provider>
        </QueryClientProvider>
      </App>
    </ConfigProvider>,
  );
  return { client, router };
}
it("切换登录工作区并校验对应必填项", async () => {
  const { client, router } = mount("/login");
  client.setQueryData(["old"], true);
  expect(await screen.findByLabelText("租户编码")).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: /登\s*录/ }));
  await waitFor(() =>
    expect(screen.getAllByText("请填写此项")).toHaveLength(3),
  );
  fireEvent.click(screen.getByRole("tab", { name: "平台控制面登录" }));
  await waitFor(() => expect(screen.queryByLabelText("租户编码")).toBeNull());
  expect(router.state.location.search).toMatchObject({ mode: "platform" });
  fireEvent.click(screen.getByRole("button", { name: /登\s*录/ }));
  await waitFor(() =>
    expect(screen.getAllByText("请填写此项")).toHaveLength(2),
  );
  fireEvent.change(screen.getByLabelText("用户名"), {
    target: { value: "admin" },
  });
  fireEvent.change(screen.getByLabelText("密码"), {
    target: { value: "secret" },
  });
  fireEvent.click(screen.getByRole("button", { name: /登\s*录/ }));
  await waitFor(() => expect(router.state.location.pathname).toBe("/"));
  expect(sdk.platformLogin).toHaveBeenCalledWith(
    expect.objectContaining({
      body: { username: "admin", password: "secret" },
    }),
  );
  expect(client.getQueryData(["old"])).toBeUndefined();
  expect(store.useAppStore.getState().workspaceMode).toBe("platform");
});
it("接口授权虚拟列表回显选中项并保留视口外绑定和雪花编号", async () => {
  mount("/system/roles");
  fireEvent.click(await screen.findByText("接口授权"));
  const list = await screen.findByRole("region", { name: "接口权限" });
  await waitFor(() =>
    expect(
      within(list).getAllByRole<HTMLInputElement>("checkbox")[0].checked,
    ).toBe(true),
  );
  expect(within(list).getAllByRole("listitem").length).toBeLessThan(500);
  fireEvent.click(within(list).getAllByRole("checkbox")[1]);
  fireEvent.click(screen.getByRole("button", { name: /确\s*定/ }));
  await waitFor(() =>
    expect(sdk.roleSetApis).toHaveBeenCalledWith(
      expect.objectContaining({
        path: { id },
        body: { apiIds: ["1", "500", "2"] },
      }),
    ),
  );
});
it("代理登录清除平台缓存并携带代理身份返回工作台", async () => {
  store.useAppStore.setState({ workspaceMode: "platform" });
  const reset = vi.spyOn(store, "resetWorkspaceSession");
  const { client, router } = mount("/platform/tenants");
  client.setQueryData(["private"], "平台数据");
  fireEvent.click(await screen.findByText("代理登录"));
  fireEvent.mouseDown(await screen.findByLabelText("目标用户"));
  fireEvent.click(await screen.findByText(`测试 (test) · ${id}`));
  for (const [label, value] of [
    ["代理原因", "排查租户问题"],
    ["平台密码", "secret"],
  ])
    fireEvent.change(await screen.findByLabelText(label), {
      target: { value },
    });
  fireEvent.click(screen.getByRole("button", { name: /确\s*定/ }));
  await waitFor(() => expect(router.state.location.pathname).toBe("/"));
  expect(sdk.platformImpersonate).toHaveBeenCalledWith(
    expect.objectContaining({
      body: {
        targetTenantId: "12",
        targetUserId: id,
        password: "secret",
        reason: "排查租户问题",
      },
    }),
  );
  expect(reset).toHaveBeenCalledWith(client, "tenant", {
    token: "proxy",
    info: { tenantName: "测试租户", username: "test", reason: "排查租户问题" },
  });
  expect(client.getQueryData(["private"])).toBeUndefined();
  expect(store.useAppStore.getState().impersonationToken).toBe("proxy");
});
it("菜单授权保留独立选择的子菜单和已停用绑定", async () => {
  mount("/system/roles");
  fireEvent.click(await screen.findByText("菜单授权"));
  expect(await screen.findByText("子菜单")).toBeTruthy();
  expect(await screen.findByText(/已停用 · 5/)).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: /确\s*定/ }));
  await waitFor(() =>
    expect(sdk.roleSetMenus).toHaveBeenCalledWith(
      expect.objectContaining({ path: { id }, body: { menuIds: ["4", "5"] } }),
    ),
  );
});
it("租户工作区不能通过地址栏查询平台目录", async () => {
  vi.mocked(sdk.listTenants).mockClear();
  const { router } = mount("/platform/tenants");
  await waitFor(() => expect(router.state.location.pathname).toBe("/403"));
  expect(sdk.listTenants).not.toHaveBeenCalled();
});

it("编辑租户仅提交存储上限，不回写已用容量", async () => {
  store.useAppStore.setState({ workspaceMode: "platform" });
  mount("/platform/tenants");
  fireEvent.click(await screen.findByRole("button", { name: /编\s*辑/ }));
  fireEvent.change(await screen.findByLabelText(/存储配额/), {
    target: { value: "2" },
  });
  fireEvent.click(screen.getByRole("button", { name: /确\s*定/ }));
  await waitFor(() => expect(sdk.updateTenant).toHaveBeenCalledOnce());
  expect(vi.mocked(sdk.updateTenant).mock.calls[0][0].body.quota).toStrictEqual(
    { maxStorageBytes: 2097152 },
  );
});
it("其他标签页注销时关闭编辑弹窗并返回登录页", async () => {
  store.useAppStore.setState({ workspaceMode: "platform" });
  const { router } = mount("/platform/tenants");
  fireEvent.click(await screen.findByRole("button", { name: /编\s*辑/ }));
  expect(await screen.findByRole("dialog")).toBeTruthy();
  fireEvent(
    window,
    new StorageEvent("storage", { key: "secondadmin-session-epoch" }),
  );
  await waitFor(() => expect(router.state.location.pathname).toBe("/login"));
  expect(screen.queryByRole("dialog")).toBeNull();
});

it("失效后重新访问工作区仍回到登录页", async () => {
  store.useAppStore.setState({ sessionInvalidated: true });
  const { router } = mount("/");
  await waitFor(() => expect(router.state.location.pathname).toBe("/login"));
});
it("身份响应与已绑定的租户不一致时拒绝挂载工作区", async () => {
  store.publishSessionChange({
    sessionId: "tenant",
    tenantId: "other",
    mode: "tenant",
  });
  const { router } = mount("/");
  await waitFor(() => expect(router.state.location.pathname).toBe("/login"));
  expect(store.useAppStore.getState().sessionInvalidated).toBe(true);
});

it("角色只读时隐藏新建、编辑、删除与授权", async () => {
  mount("/system/roles", ["roles:read"]);
  await screen.findByText("审计员");
  for (const name of [/新\s*建/, /编\s*辑/, /删\s*除/, "菜单授权", "接口授权"])
    expect(screen.queryByRole("button", { name })).toBeNull();
});
it("未知页面显示工作台入口", async () => {
  mount("/no-such-route");
  expect(
    await screen.findByText("请检查访问地址或返回工作台继续操作"),
  ).toBeTruthy();
  expect(
    screen.getByRole("link", { name: "返回首页" }).getAttribute("href"),
  ).toBe("/");
});
it("新建租户时初始管理员用户名与密码需配套提交", async () => {
  store.useAppStore.setState({ workspaceMode: "platform" });
  mount("/platform/tenants");
  fireEvent.click(await screen.findByRole("button", { name: /新\s*建/ }));
  for (const [label, value] of [
    ["租户编码", "sample"],
    ["租户名称", "测试"],
    ["初始管理员用户名", "owner"],
    ["初始管理员显示名", "管理员"],
    ["初始管理员密码", "short"],
  ])
    fireEvent.change(screen.getByLabelText(label), { target: { value } });
  fireEvent.click(screen.getByRole("button", { name: /确\s*定/ }));
  expect(await screen.findByText("密码至少 12 个字符")).toBeTruthy();
  expect(sdk.createTenant).not.toHaveBeenCalled();
  fireEvent.change(screen.getByLabelText("初始管理员密码"), {
    target: { value: "test-password" },
  });
  fireEvent.click(screen.getByRole("button", { name: /确\s*定/ }));
  await waitFor(() =>
    expect(sdk.createTenant).toHaveBeenCalledWith(
      expect.objectContaining({
        body: expect.objectContaining({
          adminUsername: "owner",
          adminPassword: "test-password",
          adminDisplayName: "管理员",
        }),
      }),
    ),
  );
});

it("仅解锁权限允许确认解锁并隐藏其他用户操作", async () => {
  mount("/system/users", ["users:unlock"]);
  fireEvent.click(await screen.findByText("解除锁定"));
  for (const name of [/新\s*建/, /编\s*辑/, /删\s*除/, "分配角色", "重置密码"])
    expect(screen.queryByRole("button", { name })).toBeNull();
  expect(sdk.userUnlock).not.toHaveBeenCalled();
  fireEvent.click(await screen.findByRole("button", { name: /确\s*定/ }));
  await waitFor(() =>
    expect(sdk.userUnlock).toHaveBeenCalledWith({
      path: { id },
      throwOnError: true,
    }),
  );
});
