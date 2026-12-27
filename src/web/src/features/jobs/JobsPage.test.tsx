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
import { type JobItem, jobReplay } from "@/api/generated";
import { PermissionContext } from "@/components/pro/Permission";
import { ReplayButton } from "./JobsPage";

vi.mock("@/api/generated", () => ({
  jobReplay: vi.fn(async () => ({ data: { data: { id: "new-id" } } })),
}));
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.clearAllMocks();
});
function mount(status: string, authorized = true) {
  vi.stubGlobal(
    "ResizeObserver",
    class {
      observe() {}
      unobserve() {}
      disconnect() {}
    },
  );
  const job: JobItem = {
    id: "job-id",
    status,
    kind: "test",
    attempts: 1,
    streamSeq: 1,
    replayOf: null,
    payload: {},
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
            codes: new Set(authorized ? ["jobs:read"] : []),
          }}
        >
          <ReplayButton job={job} />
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
