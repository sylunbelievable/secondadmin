// @vitest-environment jsdom
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { notificationStream } from "./notificationStream";

class Channel {
  static all = new Set<Channel>();
  onmessage?: (e: MessageEvent) => void;
  constructor() {
    Channel.all.add(this);
  }
  postMessage(data: unknown) {
    for (const peer of Channel.all)
      if (peer !== this)
        peer.onmessage?.(new MessageEvent("message", { data }));
  }
  close() {
    Channel.all.delete(this);
  }
}
class Source extends EventTarget {
  static all: Source[] = [];
  onopen?: () => void;
  onerror?: () => void;
  close = vi.fn();
  constructor() {
    super();
    Source.all.push(this);
  }
}
const open = (impersonating = false) => {
  const opts = {
    sessionId: "tenant",
    impersonating,
    onEvent: vi.fn(),
    onUrgentEvent: vi.fn(),
    onModeChange: vi.fn(),
  };
  return { ...opts, ...notificationStream(opts) };
};
beforeEach(() => {
  vi.useFakeTimers();
  const data = new Map<string, string>();
  vi.stubGlobal("localStorage", {
    getItem: (key: string) => data.get(key) ?? null,
    setItem: (key: string, value: string) => data.set(key, value),
    removeItem: (key: string) => data.delete(key),
    clear: () => data.clear(),
    get length() {
      return data.size;
    },
  });
  vi.stubGlobal("EventSource", Source);
  vi.stubGlobal("BroadcastChannel", Channel);
  Source.all = [];
});
afterEach(() => {
  localStorage.clear();
  vi.unstubAllGlobals();
  vi.useRealTimers();
});
it("共享事件流，跨页仅提示一次，释放后立即接替", () => {
  const a = open(),
    b = open();
  expect(Source.all).toHaveLength(1);
  const source = Source.all[0];
  source.onopen?.();
  for (let i = 0; i < 2; i++)
    source.dispatchEvent(
      new MessageEvent("notification", {
        data: JSON.stringify({ notificationId: "1", category: "alert" }),
      }),
    );
  expect(a.onEvent).toHaveBeenCalledTimes(2);
  expect(b.onEvent).toHaveBeenCalledTimes(2);
  expect(
    a.onUrgentEvent.mock.calls.length + b.onUrgentEvent.mock.calls.length,
  ).toBe(1);
  a.stop();
  expect(source.close).toHaveBeenCalled();
  expect(Source.all).toHaveLength(2);
  b.stop();
  expect(localStorage.length).toBe(0);
  expect(Channel.all.size).toBe(0);
  expect(vi.getTimerCount()).toBe(0);
});
it("断线广播降级并按退避时间重试，停止后不再连接", () => {
  const a = open(),
    b = open();
  Source.all[0].onopen?.();
  expect(b.onModeChange).toHaveBeenLastCalledWith("stream");
  for (const delay of [5000, 15000, 30000]) {
    const count = Source.all.length;
    Source.all.at(-1)?.onerror?.();
    expect(b.onModeChange).toHaveBeenLastCalledWith("polling");
    vi.advanceTimersByTime(delay - 1);
    expect(Source.all).toHaveLength(count);
    vi.advanceTimersByTime(1);
    expect(Source.all).toHaveLength(count + 1);
  }
  b.stop();
  a.stop();
  expect(vi.getTimerCount()).toBe(0);
});
it("等待其他页面租约过期", () => {
  localStorage.setItem(
    "secondadmin:sse-leader:tenant",
    JSON.stringify({ tabId: "other", expiresAt: Date.now() + 12000 }),
  );
  const a = open();
  vi.advanceTimersByTime(11999);
  expect(Source.all).toHaveLength(0);
  vi.advanceTimersByTime(1);
  expect(Source.all).toHaveLength(1);
  a.stop();
});
it("代理或浏览器能力不足时只轮询", () => {
  open(true).stop();
  vi.stubGlobal("BroadcastChannel", undefined);
  expect(open().onModeChange).toHaveBeenCalledWith("polling");
  expect(Source.all).toHaveLength(0);
});
it("忽略异常数据，批量编号重复时不重复提示", () => {
  const a = open();
  for (const data of [
    "{",
    "null",
    JSON.stringify({ category: "system", notificationIds: ["1"] }),
    ...Array(2).fill(
      JSON.stringify({
        category: "countdown_todo",
        notificationIds: ["2", "3"],
      }),
    ),
  ]) {
    Source.all[0].dispatchEvent(new MessageEvent("notification", { data }));
  }
  expect(a.onEvent).toHaveBeenCalledTimes(3);
  expect(a.onUrgentEvent).toHaveBeenCalledTimes(1);
  window.dispatchEvent(new Event("pagehide"));
  expect(Source.all[0].close).toHaveBeenCalled();
  expect(localStorage.length).toBe(0);
  window.dispatchEvent(new Event("pageshow"));
  expect(Source.all).toHaveLength(2);
  a.stop();
  a.stop();
  expect(vi.getTimerCount()).toBe(0);
});
