import { z } from "zod";

/** 事件流只包含收件人自己的通知摘要，兼容批量编号。 */
const eventSchema = z.object({
  notificationId: z.string().optional(),
  notificationIds: z.array(z.union([z.string(), z.number()])).optional(),
  category: z.string(),
  priority: z.string().optional(),
  title: z.string().optional(),
  actionUrl: z.string().optional(),
});
type Notice = z.infer<typeof eventSchema>;
/** 断线和代理期间由查询层接管刷新。 */
export type StreamMode = "stream" | "polling";
type Options = {
  sessionId: string;
  impersonating: boolean;
  onEvent: (event: Notice) => void;
  onUrgentEvent: (event: Notice) => void;
  onModeChange: (mode: StreamMode) => void;
};
type Packet = { sessionId: string } & (
  | { kind: "event"; event: Notice; recipient: string }
  | { kind: "presence"; tabId: string; visible: boolean }
  | { kind: "leader-released" | "degraded" | "connected" | "hello" }
);
const period = 4000;
const ttl = 12000;

/** 按会话共享连接，租约过期时由存活页面接替。 */
export function notificationStream({
  sessionId,
  impersonating,
  onEvent,
  onUrgentEvent,
  onModeChange,
}: Options) {
  onModeChange("polling");
  const idle = { stop() {} };
  if (
    !sessionId ||
    impersonating ||
    typeof EventSource === "undefined" ||
    typeof BroadcastChannel === "undefined"
  )
    return idle;
  const key = `secondadmin:sse-leader:${sessionId}`;
  const tabId =
    crypto.randomUUID?.() ??
    Array.from(crypto.getRandomValues(new Uint32Array(4))).join("-");
  let channel: BroadcastChannel;
  try {
    localStorage.getItem(key);
    channel = new BroadcastChannel("secondadmin:notifications");
  } catch {
    return idle;
  }
  let closed = false;
  let leader = false,
    stopped = false,
    connected = false,
    attempt = 0;
  let source: EventSource | undefined;
  let retry: ReturnType<typeof setTimeout> | undefined;
  const visibleTabs = new Map<string, number>();
  const seen = new Set<string>();
  const visible = () => document.visibilityState === "visible";
  function presence() {
    channel.postMessage({
      kind: "presence",
      sessionId,
      tabId,
      visible: visible(),
    });
  }
  function deliver(event: Notice, recipient: string) {
    onEvent(event);
    if (
      event.category !== "alert" &&
      event.priority !== "urgent" &&
      event.category !== "countdown_todo"
    )
      return;
    const ids = event.notificationIds?.map(String) ?? [
      event.notificationId ?? JSON.stringify(event),
    ];
    const fresh = ids.some((id) => !seen.has(id));
    for (const id of ids) seen.add(id);
    while (seen.size > 512) seen.delete(seen.values().next().value ?? "");
    if (fresh && recipient === tabId && (visible() || leader))
      onUrgentEvent(event);
  }
  function mode(ok: boolean) {
    connected = ok;
    onModeChange(ok ? "stream" : "polling");
    channel.postMessage({ sessionId, kind: ok ? "connected" : "degraded" });
  }
  function disconnect() {
    clearTimeout(retry);
    retry = undefined;
    source?.close();
    source = undefined;
    connected = false;
  }
  function lease() {
    try {
      const raw = localStorage.getItem(key);
      return raw ? JSON.parse(raw) : null;
    } catch {
      return null;
    }
  }
  function owns() {
    const current = lease();
    return current?.tabId === tabId && current.expiresAt > Date.now();
  }
  function failed() {
    disconnect();
    mode(false);
    retry = setTimeout(() => {
      retry = undefined;
      elect();
    }, [5000, 15000, 30000][Math.min(attempt++, 2)]);
  }
  function connect() {
    try {
      const stream = new EventSource("/api/v1/notifications/stream", {
        withCredentials: true,
      });
      source = stream;
      stream.onopen = () => {
        if (source === stream) {
          attempt = 0;
          mode(true);
        }
      };
      stream.onerror = () => {
        if (source === stream) failed();
      };
      stream.addEventListener("notification", (e) => {
        if (source !== stream || !owns()) return;
        let payload: unknown;
        try {
          payload = JSON.parse(e.data);
        } catch {
          return;
        }
        const parsed = eventSchema.safeParse(payload);
        if (!parsed.success) return;
        // 由主标签指定唯一提示页面，隐藏页面仅在没有可见页面时兜底。
        const recipient = visible()
          ? tabId
          : (Array.from(visibleTabs).find(
              ([, until]) => until > Date.now(),
            )?.[0] ?? tabId);
        channel.postMessage({
          kind: "event",
          sessionId,
          event: parsed.data,
          recipient,
        });
        deliver(parsed.data, recipient);
      });
    } catch {
      failed();
    }
  }
  function claim() {
    if (stopped) return;
    try {
      const current = lease();
      if (
        !current?.tabId ||
        !(current.expiresAt > Date.now()) ||
        current.tabId === tabId
      ) {
        localStorage.setItem(
          key,
          JSON.stringify({ tabId, expiresAt: Date.now() + ttl }),
        );
      }
      leader = owns();
      if (!leader) {
        disconnect();
        return;
      }
      if (!source && !retry) connect();
    } catch {
      disconnect();
      onModeChange("polling");
    }
  }
  function elect() {
    // 支持网页锁时串行化多页同时启动的租约读写。
    if (navigator.locks)
      void navigator.locks.request(key, claim).catch(() => {
        if (!stopped) onModeChange("polling");
      });
    else claim();
  }
  channel.onmessage = ({ data }: MessageEvent<Packet>) => {
    if (stopped || data?.sessionId !== sessionId) return;
    switch (data.kind) {
      case "event":
        if (eventSchema.safeParse(data.event).success)
          deliver(data.event, data.recipient);
        break;
      case "presence":
        if (data.visible) visibleTabs.set(data.tabId, Date.now() + ttl);
        else visibleTabs.delete(data.tabId);
        break;
      case "hello":
        presence();
        if (leader) mode(connected);
        break;
      case "leader-released":
        onModeChange("polling");
        elect();
        break;
      case "degraded":
        onModeChange("polling");
        break;
      case "connected":
        onModeChange("stream");
        break;
    }
  };
  function storage(e: StorageEvent) {
    if (e.key === key && (leader || !e.newValue)) elect();
  }
  function release() {
    disconnect();
    if (leader && lease()?.tabId === tabId) {
      localStorage.removeItem(key);
      channel.postMessage({ kind: "leader-released", sessionId });
    }
    leader = false;
  }
  let timer: ReturnType<typeof setInterval>;
  function start() {
    channel.postMessage({ kind: "hello", sessionId });
    presence();
    elect();
    timer = setInterval(() => {
      presence();
      elect();
      for (const [id, until] of visibleTabs)
        if (until <= Date.now()) visibleTabs.delete(id);
    }, period);
  }
  function pause() {
    if (stopped) return;
    stopped = true;
    clearInterval(timer);
    channel.postMessage({ kind: "presence", sessionId, tabId, visible: false });
    release();
  }
  function resume() {
    if (stopped) {
      stopped = false;
      onModeChange("polling");
      start();
    }
  }
  window.addEventListener("storage", storage);
  window.addEventListener("beforeunload", pause);
  window.addEventListener("pagehide", pause);
  window.addEventListener("pageshow", resume);
  document.addEventListener("visibilitychange", presence);
  start();
  return {
    stop() {
      if (closed) return;
      closed = true;
      window.removeEventListener("storage", storage);
      window.removeEventListener("beforeunload", pause);
      window.removeEventListener("pagehide", pause);
      window.removeEventListener("pageshow", resume);
      document.removeEventListener("visibilitychange", presence);
      pause();
      channel.close();
    },
  };
}
