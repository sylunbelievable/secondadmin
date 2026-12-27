import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { publishSessionChange, useAppStore } from "@/store/appStore";
import { apiFetch, configureSession } from "./client";

const url = "https://example.test/api/v1/users";
const expired = vi.fn();
const call = vi.fn<(request: Request) => Promise<Response>>();
const write = () =>
  apiFetch(url, {
    method: "POST",
    body: "原始数据",
    headers: { "X-CSRF-Token": "stale" },
  });
const unauthorized = () =>
  Response.json(
    { code: "UNAUTHORIZED", message: "登录已失效", requestId: "r1" },
    { status: 401 },
  );
const storage = new Map<string, string>();
vi.hoisted(() =>
  vi.stubGlobal("localStorage", { getItem: () => null, setItem: () => {} }),
);
beforeEach(() => {
  storage.clear();
  vi.stubGlobal("localStorage", {
    getItem: (key: string) => storage.get(key) ?? null,
    setItem: (key: string, value: string) => storage.set(key, value),
  });
  useAppStore.setState(useAppStore.getInitialState());
  vi.stubGlobal("document", { cookie: "csrf_token=old" });
  vi.stubGlobal("fetch", call);
  configureSession({ onSessionExpired: expired });
});
afterEach(() => {
  vi.unstubAllGlobals();
  vi.resetAllMocks();
});
describe("会话刷新", () => {
  it("刷新后重读令牌，保留写请求体", async () => {
    const sent: string[] = [];
    call.mockImplementation(async (request) => {
      sent.push(
        [
          new URL(request.url).pathname,
          request.headers.get("X-CSRF-Token"),
          await request.text(),
        ].join(" "),
      );
      if (sent.length === 1) return unauthorized();
      if (sent.length === 2)
        vi.stubGlobal("document", { cookie: "csrf_token=new" });
      return Response.json({});
    });
    expect((await write()).ok).toBe(true);
    expect(sent).toEqual([
      "/api/v1/users old 原始数据",
      "/api/v1/auth/refresh old {}",
      "/api/v1/users new 原始数据",
    ]);
    expect(expired).not.toHaveBeenCalled();
  });
  it("并发失效只刷新一次", async () => {
    let count = 0;
    call.mockImplementation(async (request) => {
      if (request.url.endsWith("/refresh")) {
        count++;
        vi.stubGlobal("document", { cookie: "csrf_token=new" });
        return Response.json({});
      }
      return request.headers.get("X-CSRF-Token") === "old"
        ? unauthorized()
        : Response.json({});
    });
    await Promise.all([write(), write(), write()]);
    expect(count).toBe(1);
    expect(call).toHaveBeenCalledTimes(7);
  });
  it("代理身份仅发送一次且不刷新", async () => {
    configureSession({ onSessionExpired: expired, bearerToken: () => "proxy" });
    call.mockResolvedValueOnce(unauthorized());
    await expect(write()).rejects.toMatchObject({
      status: 401,
      requestId: "r1",
    });
    expect(call.mock.calls[0][0].headers.get("Authorization")).toBe(
      "Bearer proxy",
    );
    expect(call).toHaveBeenCalledTimes(1);
    expect(expired).toHaveBeenCalledOnce();
  });
  it.each([false, true])(
    "刷新失败或重试仍未认证时注销，刷新结果 %s",
    async (ok) => {
      call
        .mockResolvedValueOnce(unauthorized())
        .mockResolvedValueOnce(ok ? Response.json({}) : unauthorized())
        .mockResolvedValueOnce(unauthorized());
      await expect(write()).rejects.toMatchObject({ status: 401 });
      expect(expired).toHaveBeenCalledOnce();
      expect(call).toHaveBeenCalledTimes(ok ? 3 : 2);
    },
  );
  it.each(["auth/login", "platform/auth/login", "auth/refresh"])(
    "排除 %s",
    async (path) => {
      call.mockResolvedValueOnce(unauthorized());
      await expect(
        apiFetch(`https://example.test/api/v1/${path}`, { method: "POST" }),
      ).rejects.toMatchObject({ status: 401 });
      expect(call).toHaveBeenCalledOnce();
      expect(expired).not.toHaveBeenCalled();
    },
  );
});

it.each(["POST", "PUT", "PATCH", "DELETE"])(
  "%s 每次发送都使用当前令牌",
  async (method) => {
    call.mockResolvedValueOnce(Response.json({}));
    await apiFetch(url, { method });
    expect(call.mock.calls[0][0].headers.get("X-CSRF-Token")).toBe("old");
  },
);

describe("跨标签页写入隔离", () => {
  const identity = { sessionId: "a", tenantId: "1", mode: "tenant" } as const;
  const changed = { status: 409, code: "SESSION_CHANGED" };
  function switchTab() {
    localStorage.setItem(
      "secondadmin-session-epoch",
      JSON.stringify({ ...identity, epoch: "next" }),
    );
    vi.stubGlobal("document", { cookie: "csrf_token=other" });
  }
  beforeEach(() => publishSessionChange(identity));
  it("存储事件到达前即拒绝旧页面写入", async () => {
    switchTab();
    await expect(write()).rejects.toMatchObject(changed);
    expect(call).not.toHaveBeenCalled();
    expect(expired).toHaveBeenCalledOnce();
    expect(
      JSON.parse(localStorage.getItem("secondadmin-session-epoch") ?? "{}")
        .epoch,
    ).toBe("next");
  });
  it("读取防伪令牌时发生切换也不能发出写请求", async () => {
    vi.stubGlobal("document", {
      get cookie() {
        switchTab();
        return "csrf_token=other";
      },
    });
    await expect(write()).rejects.toMatchObject(changed);
    expect(call).not.toHaveBeenCalled();
    expect(expired).toHaveBeenCalledOnce();
  });
  it.each(["请求", "刷新"])("%s期间切换会话后不重放写入", async (stage) => {
    if (stage === "刷新") call.mockResolvedValueOnce(unauthorized());
    call.mockImplementationOnce(async () => {
      switchTab();
      return stage === "请求"
        ? unauthorized()
        : Response.json({ data: { principal: identity } });
    });
    await expect(write()).rejects.toMatchObject(changed);
    expect(call).toHaveBeenCalledTimes(stage === "请求" ? 1 : 2);
    expect(expired).toHaveBeenCalledOnce();
  });
  it.each([{ sessionId: "b" }, { tenantId: "2" }])(
    "刷新返回其他身份时不重试 %o",
    async (change) => {
      call
        .mockResolvedValueOnce(unauthorized())
        .mockResolvedValueOnce(
          Response.json({ data: { principal: { ...identity, ...change } } }),
        );
      await expect(write()).rejects.toMatchObject(changed);
      expect(call).toHaveBeenCalledTimes(2);
      expect(expired).toHaveBeenCalledOnce();
    },
  );
  it("本地切换后迟到的旧请求不会注销新会话", async () => {
    call.mockImplementationOnce(async () => {
      publishSessionChange({ ...identity, sessionId: "b" });
      return unauthorized();
    });
    await expect(write()).rejects.toMatchObject(changed);
    expect(expired).not.toHaveBeenCalled();
    expect(call).toHaveBeenCalledOnce();
  });
  it("双标签迟到刷新覆写 Cookie 后，通过 X-Session-ID 强绑定阻断新标签页跨租户提交", async () => {
    // 模拟 B 标签已确认登录态 sid=b，但 A 标签晚到的刷新响应已把浏览器 Cookie 覆写为 A 的 csrf-a / sid-a。
    publishSessionChange({
      sessionId: "sid-b",
      tenantId: "2",
      mode: "tenant",
    });
    document.cookie = "csrf_token=csrf-a";
    call.mockImplementationOnce(async (request: Request) => {
      // 客户端必须携带本页已确认的 X-Session-ID: sid-b；服务端发现与 Cookie 主体 sid-a 不一致返回 409 SESSION_MISMATCH。
      expect(request.headers.get("X-Session-ID")).toBe("sid-b");
      expect(request.headers.get("X-CSRF-Token")).toBe("csrf-a");
      return Response.json(
        { code: "SESSION_MISMATCH", message: "session mismatch" },
        { status: 409 },
      );
    });
    await expect(write()).rejects.toMatchObject(changed);
    expect(call).toHaveBeenCalledOnce();
    expect(expired).toHaveBeenCalledOnce();
  });
});
