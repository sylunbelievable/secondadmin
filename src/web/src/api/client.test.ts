import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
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
beforeEach(() => {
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
