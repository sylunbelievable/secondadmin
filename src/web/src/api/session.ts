import { queryOptions } from "@tanstack/react-query";
import type { WorkspaceMode } from "@/store/appStore";
import { authMe, menuTree, platformMe } from "./generated";

/** 代理使用租户身份，避免复用平台管理员的权限。 */
export function identityOptions(mode: WorkspaceMode) {
  return queryOptions({
    queryKey: ["identity", mode],
    queryFn: async ({ signal }) => {
      const me = mode === "platform" ? platformMe : authMe;
      return (await me({ signal, throwOnError: true })).data.data;
    },
  });
}
/** 布局和按钮共享当前租户的授权菜单。 */
export const menuOptions = queryOptions({
  queryKey: ["menus", "tree"],
  queryFn: async ({ signal }) =>
    (await menuTree({ signal, throwOnError: true })).data.data,
});
