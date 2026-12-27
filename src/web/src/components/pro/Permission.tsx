import { createContext, type ReactNode, useContext } from "react";
/** 布局根据已验证的身份和菜单派生授权信息，默认拒绝。 */
export const PermissionContext = createContext<{
  platform: boolean;
  codes: ReadonlySet<string>;
}>({ platform: false, codes: new Set() });
/** 仅控制操作入口展示，最终授权由服务端执行。 */
export function Permission({
  code,
  children,
  fallback = null,
}: {
  code: string;
  children: ReactNode;
  fallback?: ReactNode;
}) {
  const { platform, codes } = useContext(PermissionContext);
  return platform || codes.has(code) ? children : fallback;
}
