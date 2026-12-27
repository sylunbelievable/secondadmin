import { createRouter } from "@tanstack/react-router";
import { configureSession } from "@/api/client";
import { StatusView } from "@/components/status/StatusView";
import { queryClient } from "@/lib/queryClient";
import { resetWorkspaceSession, useAppStore } from "@/store/appStore";
import { routeTree } from "./routeTree.gen";
/** 全局路由与登录过期后的工作区清理。 */
export const router = createRouter({
  routeTree,
  defaultNotFoundComponent: () => <StatusView kind="not-found" home />,
  defaultErrorComponent: ({ reset }) => (
    <StatusView kind="server-error" onRetry={reset} />
  ),
});
configureSession({
  bearerToken: () => useAppStore.getState().impersonationToken,
  onSessionExpired: () => {
    resetWorkspaceSession(queryClient);
    void router.navigate({ to: "/login", replace: true });
  },
});
declare module "@tanstack/react-router" {
  interface Register {
    router: typeof router;
  }
}
