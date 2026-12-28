import { useQuery, useQueryClient } from "@tanstack/react-query";
import { getRouteApi, useNavigate } from "@tanstack/react-router";
import {
  Button,
  Card,
  Popconfirm,
  Space,
  Table,
  type TableColumnsType,
  Tag,
  Typography,
} from "antd";
import dayjs from "dayjs";
import {
  authListSessions,
  authRevokeOtherSessions,
  authRevokeSession,
  type Identity,
  platformListSessions,
  platformRevokeOtherSessions,
  platformRevokeSession,
  type SessionInfo,
  sessionKick,
  sessionList,
} from "@/api/generated";
import { DataTableCard } from "@/components/pro/DataTableCard";
import { Permission } from "@/components/pro/Permission";
import { StatusView } from "@/components/status/StatusView";
import { useSave } from "@/features/dashboard/catalog";
import {
  decimalId,
  Filters,
  pageProps,
  sdkId,
  TextFilter,
} from "@/features/logs/ops";
import { resetWorkspaceSession, useAppStore } from "@/store/appStore";

const route = getRouteApi("/_app/system/sessions");
const time = (v: string) => dayjs(v).format("YYYY-MM-DD HH:mm:ss");
const columns: TableColumnsType<SessionInfo> = [
  {
    title: "设备编号",
    render: (_, r) => (
      <Space>
        {r.deviceId || "未知设备"}
        {r.isCurrent && <Tag color="success">当前设备</Tag>}
        {r.isImpersonation && <Tag color="warning">代理会话</Tag>}
      </Space>
    ),
  },
  { title: "客户端 IP", dataIndex: "clientIp" },
  {
    title: "浏览器",
    render: (_, r) => (
      <Typography.Text
        ellipsis={{ tooltip: r.userAgent }}
        style={{ maxWidth: 250 }}
      >
        {r.userAgent}
      </Typography.Text>
    ),
  },
  { title: "登录时间", dataIndex: "createdAt", render: time },
  { title: "最后活跃", dataIndex: "lastSeenAt", render: time },
];
/** 设备注销和管理员踢出均同步更新会话列表。 */
function useRevoke(revoke: (row: SessionInfo | undefined) => Promise<unknown>) {
  const client = useQueryClient();
  const navigate = useNavigate();
  return useSave("sessions", async (row: SessionInfo | undefined) => {
    await revoke(row);
    if (row?.isCurrent) {
      resetWorkspaceSession(client);
      await navigate({ to: "/login", replace: true });
    }
  });
}
/** 个人设备列表无需分页，代理身份仅可查看。 */
export function Devices({
  platform,
  principal,
}: {
  platform: boolean;
  principal: Identity["principal"];
}) {
  const list = useQuery({
    queryKey: ["sessions", "personal", platform, principal.sessionId],
    queryFn: async ({ signal }) =>
      (
        await (platform ? platformListSessions : authListSessions)({
          signal,
          throwOnError: true,
        })
      ).data.data,
  });
  const revoke = useRevoke(async (row) => {
    if (principal.isImpersonation) throw new Error("代理期间不能注销设备");
    if (row)
      return (platform ? platformRevokeSession : authRevokeSession)({
        path: { sessionId: row.sessionId },
        throwOnError: true,
      });
    return (platform ? platformRevokeOtherSessions : authRevokeOtherSessions)({
      throwOnError: true,
    });
  });
  const rows = list.data ?? [];
  return (
    <Card
      title="登录设备"
      loading={list.isPending}
      extra={
        !principal.isImpersonation && (
          <Popconfirm
            title="确认注销其他设备？"
            onConfirm={() => revoke.mutate(undefined)}
          >
            <Button
              disabled={revoke.isPending || !rows.some((r) => !r.isCurrent)}
            >
              注销其他设备
            </Button>
          </Popconfirm>
        )
      }
    >
      {list.error ? (
        <StatusView kind="server-error" onRetry={() => void list.refetch()} />
      ) : (
        <Table<SessionInfo>
          rowKey="sessionId"
          pagination={false}
          scroll={{ x: "max-content", y: 360 }}
          dataSource={rows}
          loading={list.isRefetching}
          locale={{ emptyText: <StatusView kind="empty" /> }}
          columns={[
            ...columns,
            {
              title: "操作",
              render: (_, r) =>
                !principal.isImpersonation && (
                  <Popconfirm
                    title={
                      r.isCurrent
                        ? "确认注销当前设备并退出登录？"
                        : "确认注销该设备？"
                    }
                    onConfirm={() => revoke.mutate(r)}
                  >
                    <Button danger disabled={revoke.isPending}>
                      注销
                    </Button>
                  </Popconfirm>
                ),
            },
          ]}
        />
      )}
    </Card>
  );
}
/** 租户管理员按用户或关键词查询在线会话。 */
export function SessionsPage() {
  const search = route.useSearch();
  const navigate = route.useNavigate();
  const proxy = useAppStore((s) => !!s.impersonationToken);
  const change = (v: Partial<typeof search>) =>
    void navigate({ search: { ...search, ...v } });
  const list = useQuery({
    queryKey: ["sessions", "tenant", search],
    queryFn: async ({ signal }) =>
      (
        await sessionList({
          query: {
            ...search,
            userId: search.userId ? sdkId(search.userId) : undefined,
          },
          signal,
          throwOnError: true,
        })
      ).data.data,
  });
  const kick = useRevoke(async (row) => {
    if (!row || proxy) throw new Error("无法踢出会话");
    return sessionKick({
      path: { userId: sdkId(row.userId), sessionId: row.sessionId },
      throwOnError: true,
    });
  });
  return (
    <DataTableCard<SessionInfo>
      title="在线会话"
      {...pageProps(list)}
      rowKey="sessionId"
      search={search}
      onSearchChange={change}
      toolbar={
        <Filters search={search} submit={(v) => change({ ...v, page: 1 })}>
          <TextFilter
            name="userId"
            label="用户 ID"
            schema={decimalId.optional()}
          />
          <TextFilter name="keyword" label="关键词" />
        </Filters>
      }
      columns={[
        { title: "用户名", dataIndex: "username" },
        { title: "用户 ID", dataIndex: "userId" },
        ...columns,
        {
          title: "操作",
          render: (_, r) => (
            <Permission code="sessions:kick">
              <Popconfirm
                title={
                  r.isCurrent
                    ? "确认踢出当前设备并退出登录？"
                    : "确认踢出该会话？"
                }
                okText="确认踢出"
                onConfirm={() => kick.mutate(r)}
              >
                <Button disabled={proxy || kick.isPending} danger>
                  踢出
                </Button>
              </Popconfirm>
            </Permission>
          ),
        },
      ]}
    />
  );
}
