import {
  getActiveSessionId,
  getSessionEpoch,
  invalidateSession,
  isSessionInvalidated,
  publishSessionChange,
  useAppStore,
} from "@/store/appStore";
import { client } from "./generated/client.gen";
import { authRefresh } from "./generated/sdk.gen";
import type {
  AuthLoginData,
  AuthRefreshData,
  Failure,
  PlatformLoginData,
} from "./generated/types.gen";

/** 保留服务端错误码、请求标识与表单错误。 */
export class ApiError extends Error {
  constructor(
    public readonly status: number,
    public readonly code: string,
    message: string,
    public readonly requestId?: string,
    public readonly details?: unknown,
  ) {
    super(message);
    this.name = "ApiError";
  }
  static async from(response: Response) {
    const data: Partial<Failure> | null = await response
      .json()
      .catch(() => null);
    return new ApiError(
      response.status,
      data?.code ?? "HTTP_ERROR",
      data?.message || "请求失败，请稍后重试",
      data?.requestId,
      data?.details,
    );
  }
}
let bearerToken: () => string | null = () => null;
let onSessionExpired = () => {};
let generation = 0;
let refreshing: { epoch: number; promise: Promise<void> } | undefined;

/** 注册内存中的代理凭据和会话失效处理器。 */
export function configureSession(options: {
  bearerToken?: () => string | null;
  onSessionExpired: () => void;
}) {
  bearerToken = options.bearerToken ?? (() => null);
  onSessionExpired = options.onSessionExpired;
}
function getCookie(name: string) {
  const value = document.cookie
    .split(/;\s*/)
    .find((entry) => entry.startsWith(`${name}=`))
    ?.slice(name.length + 1);
  return value && decodeURIComponent(value);
}
function send(
  original: Request,
  token: string | null,
  epoch: number | null,
  sessionId: string | null,
) {
  const request = original.clone();
  if (token) {
    request.headers.set("Authorization", `Bearer ${token}`);
    request.headers.delete("X-Session-ID");
  } else if (sessionId) {
    // 浏览器共享 Cookie 场景下显式绑定页面已确认的会话编号，由服务端与 Cookie 主体强比对，
    // 阻断另一标签页晚到刷新响应覆写 Cookie 后造成的跨租户误提交。
    request.headers.set("X-Session-ID", sessionId);
  }
  if (["POST", "PUT", "PATCH", "DELETE"].includes(request.method)) {
    const csrf = getCookie("csrf_token");
    if (csrf) request.headers.set("X-CSRF-Token", csrf);
    else request.headers.delete("X-CSRF-Token");
  }
  // 读取共享防伪令牌期间也可能发生切换，发出前最后核对一次。
  if (epoch !== null) checkSession(epoch);
  return fetch(request);
}
const loginPaths: ReadonlySet<string> = new Set<
  (AuthLoginData | PlatformLoginData)["url"]
>(["/api/v1/auth/login", "/api/v1/platform/auth/login"]);
const refreshPath: AuthRefreshData["url"] = "/api/v1/auth/refresh";

function expire() {
  publishSessionChange({
    sessionId: null,
    tenantId: null,
    mode: useAppStore.getState().workspaceMode,
  });
  onSessionExpired();
}

function sessionChanged(epoch: number): never {
  // 晚到的旧响应不得注销本页已经建立的新会话。
  if (
    getSessionEpoch() === epoch ||
    useAppStore.getState().sessionInvalidated
  ) {
    invalidateSession();
    onSessionExpired();
  }
  throw new ApiError(
    409,
    "SESSION_CHANGED",
    "当前登录会话已在其他标签页变更，请重新登录",
  );
}

function checkSession(epoch: number) {
  if (epoch !== getSessionEpoch() || isSessionInvalidated())
    sessionChanged(epoch);
}

function refresh(
  origin: string,
  epoch: number,
  sessionId: string | null,
  tenantId: string | null,
) {
  if (refreshing?.epoch === epoch) return refreshing.promise;
  // 仅同一代会话共享刷新，防止旧请求借用新身份重放。
  const promise = authRefresh({ baseUrl: origin, body: {}, throwOnError: true })
    .then(({ data }) => {
      checkSession(epoch);
      const principal = data.data?.principal;
      if (
        sessionId &&
        (principal?.sessionId !== sessionId || principal.tenantId !== tenantId)
      )
        sessionChanged(epoch);
      generation++;
    })
    .catch((error) => {
      if (error instanceof ApiError && error.code === "SESSION_CHANGED")
        throw error;
      checkSession(epoch);
      expire();
      throw error instanceof ApiError
        ? error
        : new ApiError(401, "SESSION_EXPIRED", "登录已过期");
    })
    .finally(() => {
      if (refreshing?.epoch === epoch) refreshing = undefined;
    });
  refreshing = { epoch, promise };
  return promise;
}

/** 写请求每次发送前读取最新防伪令牌，代理会话禁止刷新。 */
export const apiFetch: typeof fetch = async (input, init) => {
  const original = new Request(input, init);
  const { pathname, origin } = new URL(original.url);
  const login = loginPaths.has(pathname);
  const startEpoch = getSessionEpoch();
  const startSessionId = getActiveSessionId();
  const startTenantId = useAppStore.getState().activeTenantId;
  const token = login ? null : bearerToken();
  const started = generation;
  if (!login) checkSession(startEpoch);
  let response = await send(
    original,
    token,
    login ? null : startEpoch,
    login ? null : startSessionId,
  );
  if (!login) checkSession(startEpoch);
  if (response.status === 401 && !login && pathname !== refreshPath) {
    if (!token) {
      if (started === generation)
        await refresh(origin, startEpoch, startSessionId, startTenantId);
      checkSession(startEpoch);
      response = await send(original, null, startEpoch, startSessionId);
      checkSession(startEpoch);
    }
    if (response.status === 401) expire();
  }
  if (!response.ok) {
    const apiErr = await ApiError.from(response);
    if (!login && apiErr.status === 409 && apiErr.code === "SESSION_MISMATCH") {
      sessionChanged(startEpoch);
    }
    throw apiErr;
  }
  return response;
};
client.setConfig({
  baseUrl: "",
  credentials: "include",
  fetch: apiFetch,
  throwOnError: true,
});

/** 为每次独立提交生成幂等键，客户端重试沿用原请求头。 */
export function newIdempotencyKey() {
  return crypto.randomUUID();
}
