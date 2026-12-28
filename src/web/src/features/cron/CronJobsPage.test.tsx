// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { App } from "antd";
import { afterEach, expect, it, vi } from "vitest";
import * as sdk from "@/api/generated";
import { PermissionContext } from "@/components/pro/Permission";
import { CronJobsPage } from "./CronJobsPage";

const navigate = vi.hoisted(() => vi.fn());
vi.mock("@tanstack/react-router", () => ({
  getRouteApi: () => ({
    useSearch: () => ({ page: 1, pageSize: 20, enabled: "false" }),
    useNavigate: () => navigate,
  }),
}));
vi.mock("@/api/generated", async (importOriginal) => {
  const response = (data: unknown) => vi.fn(async () => ({ data: { data } }));
  const rows = {
    items: [
      {
        id: "1234567890123456789",
        name: "夜间任务",
        code: "night",
        kind: "export",
        enabled: false,
        cronExpr: "0 2 * * *",
        timezone: "UTC",
        lastStatus: "failed",
        lastError: "参数错误",
        lastJobId: "job-1",
        payload: { x: 1 },
      },
    ],
    total: 1,
  };
  const handlers = [
    {
      name: "每日导出",
      kind: "export",
      defaultCron: "0 2 * * *",
      defaultPayload: { x: 1 },
    },
  ];
  return {
    ...(await importOriginal<typeof sdk>()),
    cronTenantHandlers: response(handlers),
    platformCronHandlers: response(handlers),
    cronTenantList: response(rows),
    platformCronList: response(rows),
    cronTenantRunNow: response({}),
    platformCronPatch: response({}),
    cronTenantCreate: response({}),
    cronTenantPatch: response({}),
  };
});
const style = window.getComputedStyle.bind(window);
function browserMocks() {
  vi.stubGlobal("matchMedia", () => ({
    matches: false,
    addListener: vi.fn(),
    removeListener: vi.fn(),
    addEventListener: vi.fn(),
    removeEventListener: vi.fn(),
  }));
  vi.stubGlobal("getComputedStyle", (el: Element) => style(el));
  vi.stubGlobal(
    "ResizeObserver",
    class {
      observe() {}
      unobserve() {}
      disconnect() {}
    },
  );
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.clearAllMocks();
});
function mount(scope: "tenant" | "platform", authorized = true) {
  browserMocks();
  render(
    <QueryClientProvider client={new QueryClient()}>
      <App>
        <PermissionContext.Provider
          value={{
            platform: scope === "platform",
            codes: new Set(
              authorized
                ? [
                    "cron:read",
                    "cron:create",
                    "cron:update",
                    "cron:run",
                    "cron:delete",
                  ]
                : [],
            ),
          }}
        >
          <CronJobsPage scope={scope} />
        </PermissionContext.Provider>
      </App>
    </QueryClientProvider>,
  );
}
it("无权限时不加载租户数据", () => {
  mount("tenant", false);
  expect(screen.getByText("暂无访问权限")).toBeTruthy();
  expect(sdk.cronTenantList).not.toHaveBeenCalled();
  expect(sdk.cronTenantHandlers).not.toHaveBeenCalled();
});
it("租户记录按类型跳转，确认执行携带幂等键和原始长编号", async () => {
  mount("tenant");
  fireEvent.click(await screen.findByText("执行记录"));
  expect(navigate).toHaveBeenCalledWith({
    to: "/system/jobs",
    search: { page: 1, kind: "export" },
  });
  expect(sdk.cronTenantList).toHaveBeenCalledWith(
    expect.objectContaining({
      query: { page: 1, pageSize: 20, enabled: false },
    }),
  );
  fireEvent.click(screen.getByText("立即执行"));
  fireEvent.click(await screen.findByText("确认执行"));
  await waitFor(() =>
    expect(sdk.cronTenantRunNow).toHaveBeenCalledWith({
      path: { id: "1234567890123456789" },
      headers: { "Idempotency-Key": expect.any(String) },
      throwOnError: true,
    }),
  );
});
it("平台开关只调用平台接口，隐藏租户记录", async () => {
  mount("platform");
  fireEvent.click(await screen.findByRole("switch", { name: "启用 夜间任务" }));
  expect(screen.queryByText("执行记录")).toBeNull();
  await waitFor(() =>
    expect(sdk.platformCronPatch).toHaveBeenCalledWith({
      path: { id: "1234567890123456789" },
      body: { enabled: true },
      throwOnError: true,
    }),
  );
  expect(sdk.cronTenantList).not.toHaveBeenCalled();
});
it("创建时保留手动名称，填入处理器默认值并拒绝数组参数", async () => {
  mount("tenant");
  await screen.findByText("夜间任务");
  fireEvent.click(screen.getByText("新建定时任务"));
  const modal = within(await screen.findByRole("dialog"));
  fireEvent.change(modal.getByLabelText("编码"), {
    target: { value: "daily" },
  });
  fireEvent.change(modal.getByLabelText("名称"), {
    target: { value: "手动名称" },
  });
  fireEvent.mouseDown(modal.getByLabelText("任务类型"));
  fireEvent.click(await screen.findByText("每日导出 · export"));
  expect(modal.getByDisplayValue("0 2 * * *")).toBeTruthy();
  const payload = modal.getByLabelText("任务参数 (JSON)");
  expect((payload as HTMLTextAreaElement).value).toBe(
    JSON.stringify({ x: 1 }, null, 2),
  );
  fireEvent.change(payload, { target: { value: "[]" } });
  fireEvent.click(modal.getByRole("button", { name: /确\s*定/ }));
  expect(await modal.findByText("请输入合法的 JSON 对象")).toBeTruthy();
  expect(sdk.cronTenantCreate).not.toHaveBeenCalled();
  fireEvent.change(payload, { target: { value: "{}" } });
  fireEvent.click(modal.getByRole("button", { name: /确\s*定/ }));
  await waitFor(() =>
    expect(sdk.cronTenantCreate).toHaveBeenCalledWith({
      body: {
        code: "daily",
        kind: "export",
        name: "手动名称",
        cronExpr: "0 2 * * *",
        timezone: "Asia/Shanghai",
        payload: {},
        enabled: true,
      },
      headers: { "Idempotency-Key": expect.any(String) },
      throwOnError: true,
    }),
  );
});
it("编辑时锁定编码和类型，快捷预设只更新可编辑配置", async () => {
  mount("tenant");
  fireEvent.click(await screen.findByText("编辑"));
  const modal = within(await screen.findByRole("dialog"));
  expect(modal.getByLabelText("编码").hasAttribute("disabled")).toBe(true);
  expect(modal.getByLabelText("任务类型").hasAttribute("disabled")).toBe(true);
  fireEvent.click(modal.getByText(/每小时/));
  fireEvent.click(modal.getByRole("button", { name: /确\s*定/ }));
  await waitFor(() =>
    expect(sdk.cronTenantPatch).toHaveBeenCalledWith({
      path: { id: "1234567890123456789" },
      body: {
        name: "夜间任务",
        cronExpr: "0 * * * *",
        timezone: "UTC",
        enabled: false,
        payload: { x: 1 },
      },
      throwOnError: true,
    }),
  );
});
