import { redirect } from "@tanstack/react-router";
import { useAppStore, type WorkspaceMode } from "@/store/appStore";

/** 直接访问或浏览器回退时，阻止跨工作区挂载目录查询。 */
export function requireWorkspace(mode: WorkspaceMode) {
  return () => {
    const state = useAppStore.getState();
    if ((state.impersonationToken ? "tenant" : state.workspaceMode) !== mode)
      throw redirect({ to: "/403", replace: true });
  };
}
