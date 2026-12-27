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
let refreshing: Promise<void> | undefined;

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
function send(original: Request, token: string | null) {
  const request = original.clone();
  if (token) request.headers.set("Authorization", `Bearer ${token}`);
  if (["POST", "PUT", "PATCH", "DELETE"].includes(request.method)) {
    const csrf = getCookie("csrf_token");
    if (csrf) request.headers.set("X-CSRF-Token", csrf);
    else request.headers.delete("X-CSRF-Token");
  }
  return fetch(request);
}
const excluded: ReadonlySet<string> = new Set<
  (AuthLoginData | PlatformLoginData | AuthRefreshData)["url"]
>([
  "/api/v1/auth/login",
  "/api/v1/platform/auth/login",
  "/api/v1/auth/refresh",
]);

function refresh(origin: string) {
  // 并发请求共享刷新，晚到的旧请求通过代次识别已经完成的刷新。
  refreshing ??= authRefresh({ baseUrl: origin, body: {}, throwOnError: true })
    .then(() => {
      generation++;
    })
    .catch((error) => {
      onSessionExpired();
      throw error instanceof ApiError
        ? error
        : new ApiError(401, "SESSION_EXPIRED", "登录已过期");
    })
    .finally(() => {
      refreshing = undefined;
    });
  return refreshing;
}

/** 写请求每次发送前读取最新防伪令牌，代理会话禁止刷新。 */
export const apiFetch: typeof fetch = async (input, init) => {
  const original = new Request(input, init);
  const { pathname, origin } = new URL(original.url);
  const token = bearerToken();
  const started = generation;
  let response = await send(original, token);
  if (response.status === 401 && !excluded.has(pathname)) {
    if (!token) {
      if (started === generation) await refresh(origin);
      // 刷新会轮换 Cookie，必须从原始请求重新克隆并重读新令牌。
      response = await send(original, null);
    }
    if (response.status === 401) onSessionExpired();
  }
  if (!response.ok) throw await ApiError.from(response);
  return response;
};
client.setConfig({
  baseUrl: "",
  credentials: "include",
  fetch: apiFetch,
  throwOnError: true,
});
