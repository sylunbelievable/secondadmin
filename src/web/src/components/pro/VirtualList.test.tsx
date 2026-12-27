// @vitest-environment jsdom
import { render, screen } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { VirtualList } from "./VirtualList";

afterEach(() => {
  vi.restoreAllMocks();
});
it("按视口和缓冲区渲染，未挂载远端行", () => {
  vi.spyOn(HTMLElement.prototype, "offsetHeight", "get").mockImplementation(
    function (this: HTMLElement) {
      return this.tagName === "LI" ? 40 : 160;
    },
  );
  vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockReturnValue(320);
  vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockReturnValue(160);
  render(
    <VirtualList
      items={Array.from({ length: 1000 }, (_, i) => i)}
      itemKey={(i) => i}
      itemHeight={40}
      height={160}
      overscan={2}
      renderItem={(i) => `第${i}行`}
    />,
  );
  expect(screen.getByText("第0行")).toBeTruthy();
  expect(screen.getAllByRole("listitem")).toHaveLength(6);
  expect(screen.queryByText("第999行")).toBeNull();
});
