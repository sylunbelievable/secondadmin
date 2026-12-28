// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";
import { App } from "antd";
import { afterEach, expect, it, vi } from "vitest";
import {
  fileDownloadUrl,
  type JobItem,
  jobExportUsers,
  jobList,
  jobReplay,
} from "@/api/generated";
import { PermissionContext } from "@/components/pro/Permission";
import { extractExportFileId, JobsPage, ReplayButton } from "./JobsPage";

vi.mock("@tanstack/react-router", () => ({
  getRouteApi: () => ({
    useSearch: () => ({ page: 1, pageSize: 20 }),
    useNavigate: () => vi.fn(),
  }),
}));
vi.mock("@/api/generated", () => {
  const response = (data: unknown) => vi.fn(async () => ({ data: { data } }));
  const job = {
    id: "export-1",
    status: "succeeded",
    result: {
      fileId: "1234567890123456789",
      fileName: "users.csv",
      rowCount: 5,
    },
    kind: "export",
    payload: {},
  };
  return {
    jobList: response({
      items: [job, { ...job, id: "pending", status: "running" }],
      total: 2,
    }),
    jobGet: response(job),
    jobExportUsers: response(job),
    fileDownloadUrl: response({ url: "https://example.com/users.csv" }),
    jobReplay: vi.fn(async () => ({ data: { data: { id: "new-id" } } })),
  };
});
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.clearAllMocks();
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
function mount(status: string, authorized = true, page = false) {
  browserMocks();
  const job: JobItem = {
    id: "job-id",
    status,
    kind: "test",
    attempts: 1,
    streamSeq: 1,
    replayOf: null,
    payload: {},
    result: null,
    createdAt: "",
    updatedAt: "",
    lastError: "",
    tenantId: "1",
    idemKey: "test",
  };
  render(
    <QueryClientProvider client={new QueryClient()}>
      <App>
        <PermissionContext.Provider
          value={{
            platform: false,
            codes: new Set(
              authorized ? ["jobs:read", "jobs:export", "jobs:replay"] : [],
            ),
          }}
        >
          {page ? <JobsPage /> : <ReplayButton job={job} />}
        </PermissionContext.Provider>
      </App>
    </QueryClientProvider>,
  );
}
it.each(["pending", "running", "succeeded"])("%s 不允许重放", (status) => {
  mount(status);
  expect(screen.getByRole("button").hasAttribute("disabled")).toBe(true);
});
it("未授权时隐藏重放", () => {
  mount("failed", false);
  expect(screen.queryByRole("button")).toBeNull();
});
it.each(["failed", "dead_letter"])("%s 确认后重放", async (status) => {
  mount(status);
  fireEvent.click(screen.getByRole("button"));
  fireEvent.click(await screen.findByText("确认重放"));
  await waitFor(() =>
    expect(jobReplay).toHaveBeenCalledWith({
      path: { id: "job-id" },
      throwOnError: true,
    }),
  );
  expect(await screen.findByText(/new-id/)).toBeTruthy();
});
it("拒绝无效或已丢失精度的文件编号", () => {
  for (const value of [
    null,
    {},
    [],
    { fileId: 123 },
    { fileId: "bad" },
    { fileId: "0" },
  ])
    expect(extractExportFileId(value)).toBeNull();
  expect(
    extractExportFileId({ fileId: "123", rowCount: 0, fileName: "a.csv" }),
  ).toEqual({ fileId: "123", rowCount: 0, fileName: "a.csv" });
});
it("未授权不显示导出入口", () => {
  mount("pending", false, true);
  expect(screen.queryByText("导出用户 CSV")).toBeNull();
});
it("导出后刷新列表并在详情中下载成功任务的文件", async () => {
  vi.stubGlobal("open", vi.fn());
  mount("pending", true, true);
  expect(await screen.findAllByText("下载")).toHaveLength(1);
  fireEvent.click(screen.getByText("导出用户 CSV"));
  fireEvent.change(await screen.findByLabelText("用户关键词"), {
    target: { value: "alice" },
  });
  fireEvent.click(screen.getByText("OK"));
  fireEvent.click(await screen.findByText("下载导出文件"));
  expect(jobExportUsers).toHaveBeenCalledWith({
    body: { keyword: "alice" },
    headers: { "Idempotency-Key": expect.any(String) },
    throwOnError: true,
  });
  expect(jobList).toHaveBeenCalledTimes(2);
  await waitFor(() =>
    expect(window.open).toHaveBeenCalledWith(
      "https://example.com/users.csv",
      "_blank",
      "noopener,noreferrer",
    ),
  );
  expect(fileDownloadUrl).toHaveBeenCalledWith({
    path: { id: "1234567890123456789" },
    throwOnError: true,
  });
});
it("列表下载签名失败时提示错误", async () => {
  vi.stubGlobal("open", vi.fn());
  vi.mocked(fileDownloadUrl).mockRejectedValueOnce(new Error("下载链接已失效"));
  mount("succeeded", true, true);
  fireEvent.click(await screen.findByText("下载"));
  expect(await screen.findByText("下载链接已失效")).toBeTruthy();
  expect(window.open).not.toHaveBeenCalled();
});
