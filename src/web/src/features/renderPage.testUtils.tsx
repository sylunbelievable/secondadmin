import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render } from "@testing-library/react";
import { App, ConfigProvider } from "antd";
import type { ReactNode } from "react";
import { afterEach, vi } from "vitest";
import { PermissionContext } from "@/components/pro/Permission";

const style = window.getComputedStyle.bind(window);
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.clearAllMocks();
});
/** 在独立的查询缓存和指定的按钮权限下渲染页面。 */
export function renderPage(
  page: ReactNode,
  codes: string[] = [],
  platform = false,
) {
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
  return render(
    <ConfigProvider theme={{ zeroRuntime: true, token: { motion: false } }}>
      <App>
        <QueryClientProvider
          client={
            new QueryClient({ defaultOptions: { queries: { retry: false } } })
          }
        >
          <PermissionContext.Provider
            value={{ platform, codes: new Set(codes) }}
          >
            {page}
          </PermissionContext.Provider>
        </QueryClientProvider>
      </App>
    </ConfigProvider>,
  );
}
