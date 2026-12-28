import { queryOptions } from "@tanstack/react-query";
import {
  getActiveSessionId,
  getSessionEpoch,
  syncActiveIdentity,
  type WorkspaceMode,
} from "@/store/appStore";
import { authMe, menuTree, platformMe, systemPing } from "./generated";

/** 代理使用租户身份，避免复用平台管理员的权限。 */
export function identityOptions(mode: WorkspaceMode) {
  const epoch = getSessionEpoch();
  return queryOptions({
    queryKey: ["identity", mode, getActiveSessionId(), epoch],
    queryFn: async ({ signal, client }) => {
      const me = mode === "platform" ? platformMe : authMe;
      const identity = (await me({ signal, throwOnError: true })).data.data;
      if (signal.aborted || epoch !== getSessionEpoch()) return null;
      const first = !getActiveSessionId();
      if (identity && !syncActiveIdentity(identity)) return null;
      // 首次绑定后沿用已加载的身份，避免子页面再次查询。
      if (first && identity)
        client.setQueryData(
          ["identity", mode, getActiveSessionId(), epoch],
          identity,
        );
      return identity;
    },
  });
}
/** 布局和按钮共享当前租户的授权菜单。 */
export const menuOptions = () =>
  queryOptions({
    queryKey: ["menus", "tree", getActiveSessionId(), getSessionEpoch()],
    queryFn: async ({ signal }) =>
      (await menuTree({ signal, throwOnError: true })).data.data,
  });
/** 公开服务元信息（运行引擎、环境与单/多租户模式），供登录页、导航与工作台共享缓存。 */
export const systemPingOptions = queryOptions({
  queryKey: ["system", "ping"],
  staleTime: 5 * 60_000,
  queryFn: async ({ signal }) =>
    (await systemPing({ signal, throwOnError: true })).data.data,
});
