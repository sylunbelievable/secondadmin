// @vitest-environment jsdom
import { cleanup, fireEvent, render, waitFor } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { DataTableCard } from "./DataTableCard";

const style = window.getComputedStyle.bind(window);
function mockBrowser(innerHeight: number) {
  Object.defineProperty(window, "innerHeight", {
    configurable: true,
    value: innerHeight,
  });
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
  vi.restoreAllMocks();
});

it("表格内容区按视口剩余高度内部滚动并随窗口尺寸变化自动重算，下方露出分页", async () => {
  mockBrowser(900);
  vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(
    function (this: HTMLElement) {
      if (this.classList.contains("ant-table-thead")) {
        return { top: 240, height: 55 } as DOMRect;
      }
      if (this.classList.contains("ant-table-pagination")) {
        return { top: 800, height: 32 } as DOMRect;
      }
      if (this.className.includes("tableWrap")) {
        return { top: 240, height: 600 } as DOMRect;
      }
      return { top: 0, height: 0 } as DOMRect;
    },
  );

  const rows = Array.from({ length: 30 }, (_, i) => ({
    id: String(i + 1),
    name: `条目 ${i + 1}`,
  }));
  const { container } = render(
    <DataTableCard
      title="测试列表"
      rowKey="id"
      dataSource={rows}
      total={30}
      search={{ page: 1, pageSize: 20 }}
      onSearchChange={vi.fn()}
      onRetry={vi.fn()}
      columns={[{ title: "名称", dataIndex: "name" }]}
    />,
  );

  // 900 - top(240) - thead(55) - pagination(32+32) - bottomReserve(48) = 493px
  await waitFor(() => {
    const body = container.querySelector(".ant-table-body") as HTMLElement;
    expect(body).toBeTruthy();
    expect(body.style.maxHeight).toBe("493px");
  });
  expect(container.querySelector(".ant-table-pagination")).toBeTruthy();

  // 窗口高度变小后自动缩小内部滚动高度，始终保底不小于 220px 且分页可见。
  Object.defineProperty(window, "innerHeight", {
    configurable: true,
    value: 700,
  });
  fireEvent(window, new Event("resize"));
  await waitFor(() => {
    const body = container.querySelector(".ant-table-body") as HTMLElement;
    expect(body.style.maxHeight).toBe("293px");
  });
});
