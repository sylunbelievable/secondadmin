import { useQuery, useQueryClient } from "@tanstack/react-query";
import { createFileRoute, useNavigate } from "@tanstack/react-router";
import { Skeleton } from "antd";
import { useEffect } from "react";
import { ApiError } from "@/api/client";
import { identityOptions } from "@/api/session";
import { AdminLayout } from "@/components/layout/AdminLayout";
import { StatusView } from "@/components/status/StatusView";
import { subscribeCrossTabSession, useAppStore } from "@/store/appStore";
export const Route = createFileRoute("/_app")({ component: Workspace });
function Workspace() {
  // 同模式切换租户时也须重建身份查询订阅，避免旧观察者继续展示旧身份。
  const version = useAppStore((s) => s.keepAliveVersion);
  const invalidated = useAppStore((s) => s.sessionInvalidated);
  const qc = useQueryClient();
  const navigate = useNavigate();
  useEffect(
    () =>
      subscribeCrossTabSession(
        qc,
        () => void navigate({ to: "/login", replace: true }),
      ),
    [qc, navigate],
  );
  if (invalidated) return null;
  return <Authenticated key={version} />;
}
function Authenticated() {
  const mode = useAppStore((s) =>
    s.impersonationToken ? "tenant" : s.workspaceMode,
  );
  const me = useQuery(identityOptions(mode));
  if (me.isPending) return <Skeleton active />;
  if (me.isError) {
    const denied = me.error instanceof ApiError && me.error.status === 403;
    return (
      <StatusView
        kind={
          denied
            ? "forbidden"
            : me.error instanceof TypeError
              ? "network-error"
              : "server-error"
        }
        onRetry={() => void me.refetch()}
      />
    );
  }
  const retry = () => void me.refetch();
  if (!me.data) return <StatusView kind="empty" onRetry={retry} />;
  if (mode === "platform" && !me.data.principal.isPlatformAdmin)
    return <StatusView kind="forbidden" />;
  return <AdminLayout identity={me.data} refreshing={me.isRefetching} />;
}
