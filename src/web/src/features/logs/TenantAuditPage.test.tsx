// @vitest-environment jsdom

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  RouterProvider,
} from "@tanstack/react-router";
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";
import { ConfigProvider } from "antd";
import { afterEach, expect, it, vi } from "vitest";
import { auditLogin, auditOperations } from "@/api/generated";
import { Route } from "@/routes/_app/system/audit";
import { TenantAuditPage } from "./TenantAuditPage";

vi.mock("@/api/generated", () => {
  const empty = async () => ({ data: { data: { items: [], total: 0 } } });
  return { auditLogin: vi.fn(empty), auditOperations: vi.fn(empty) };
});
vi.mock("@/components/pro/DataTableCard", () => ({
  DataTableCard: () => null,
}));
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});
it("切换标签更新地址并按类型查询，重置页码和状态", async () => {
  vi.stubGlobal("scrollTo", vi.fn());
  vi.stubGlobal(
    "ResizeObserver",
    class {
      observe() {}
      unobserve() {}
      disconnect() {}
    },
  );
  const root = createRootRoute();
  const app = createRoute({ getParentRoute: () => root, id: "_app" });
  const audit = createRoute({
    getParentRoute: () => app,
    path: "system/audit",
    validateSearch: Route.options.validateSearch,
    component: TenantAuditPage,
  });
  const router = createRouter({
    routeTree: root.addChildren([app.addChildren([audit])]),
    history: createMemoryHistory({
      initialEntries: ["/system/audit?tab=login&page=3&status=2&username=test"],
    }),
  });
  // 为测试环境补齐空白令牌，避免模拟浏览器解析空变量失败。
  render(
    <QueryClientProvider client={new QueryClient()}>
      <ConfigProvider
        theme={{
          components: {
            Tabs: { horizontalItemMargin: "0", horizontalItemMarginRTL: "0" },
          },
        }}
      >
        <RouterProvider router={router} />
      </ConfigProvider>
    </QueryClientProvider>,
  );
  await waitFor(() =>
    expect(auditLogin).toHaveBeenCalledWith(
      expect.objectContaining({
        query: { page: 3, pageSize: 20, status: 2, username: "test" },
      }),
    ),
  );
  fireEvent.click(await screen.findByRole("tab", { name: "操作审计日志" }));
  await waitFor(() =>
    expect(auditOperations).toHaveBeenCalledWith(
      expect.objectContaining({
        query: expect.objectContaining({
          page: 1,
          username: "test",
          statusCode: undefined,
        }),
      }),
    ),
  );
  expect(router.state.location.href).toContain("tab=operation");
  fireEvent.click(screen.getByRole("tab", { name: "登录日志" }));
  await waitFor(() =>
    expect(router.state.location.href).toContain("tab=login"),
  );
});
