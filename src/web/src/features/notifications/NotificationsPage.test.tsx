// @vitest-environment jsdom
import { act, renderHook } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { countdown, useNowSecond } from "./countdown";
import { internalPath } from "./NotificationDrawer";

afterEach(() => {
  vi.useRealTimers();
});
it("倒计时覆盖跨天、半小时边界与逾期", () => {
  const due = new Date(0).toISOString();
  expect(countdown(due, -90061000)?.label).toBe("剩余 1 天 01:01:01");
  expect(countdown(due, -1800000)?.soon).toBe(true);
  expect(countdown(due, -1801000)?.soon).toBe(false);
  expect(countdown(due, 1000)).toEqual({
    overdue: true,
    soon: false,
    label: "已逾期 00:00:01",
  });
  expect(countdown("", 0)).toBeNull();
});
it("多个订阅者只占用一个计时器，卸载后释放", () => {
  vi.useFakeTimers();
  const a = renderHook(useNowSecond),
    b = renderHook(useNowSecond);
  const start = a.result.current;
  expect(vi.getTimerCount()).toBe(1);
  act(() => vi.advanceTimersByTime(2000));
  expect(b.result.current).toBe(start + 2000);
  a.unmount();
  b.unmount();
  expect(vi.getTimerCount()).toBe(0);
});
it("处理地址只允许站内路径", () => {
  expect(internalPath("/system/users?page=2")).toBe(true);
  for (const value of [
    "//example.org",
    "/\\example.org",
    "https://example.org",
    "/\n/example.org",
    "javascript:alert(1)",
  ])
    expect(internalPath(value)).toBe(false);
});
