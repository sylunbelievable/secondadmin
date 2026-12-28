import { lazy, Suspense } from "react";

const RouterTools = import.meta.env.DEV
  ? lazy(() =>
      import("@tanstack/react-router-devtools").then((m) => ({
        default: m.TanStackRouterDevtools,
      })),
    )
  : null;
const QueryTools = import.meta.env.DEV
  ? lazy(() =>
      import("@tanstack/react-query-devtools").then((m) => ({
        default: m.ReactQueryDevtools,
      })),
    )
  : null;
/** 仅开发模式加载路由与查询调试面板，统一停靠在左下角侧栏区域，避免遮挡右下角分页与抽屉操作按钮。 */
export function Devtools() {
  if (!import.meta.env.DEV || !RouterTools || !QueryTools) return null;
  return (
    <Suspense fallback={null}>
      <QueryTools buttonPosition="bottom-left" />
      <RouterTools
        position="bottom-left"
        toggleButtonProps={{ style: { left: 72 } }}
      />
    </Suspense>
  );
}
