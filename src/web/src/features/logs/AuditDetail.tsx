import { Descriptions, Drawer, Tag, Typography } from "antd";
import type { LoginLog, OperationLog, PlatformLog } from "@/api/generated";

/** 标出平台管理员代理操作。 */
export function Actor({ row }: { row: OperationLog }) {
  return row.actorPlatformAdminId ? (
    <Tag color="warning">平台代理 · {row.actorPlatformAdminId}</Tag>
  ) : (
    "本人"
  );
}
/** 仅展示当前查询返回的审计快照。 */
export function AuditDetail({
  row,
  close,
}: {
  row?: LoginLog | OperationLog | PlatformLog;
  close: () => void;
}) {
  return (
    <Drawer title="审计详情" open={!!row} onClose={close} size="large">
      {row && (
        <>
          <Descriptions
            column={1}
            items={[
              { label: "请求 ID", children: row.requestId },
              { label: "时间", children: row.createdAt },
              { label: "客户端 IP", children: row.clientIp },
              ...("username" in row
                ? [
                    { label: "用户名", children: row.username },
                    { label: "用户 ID", children: row.userId ?? "—" },
                  ]
                : [
                    { label: "操作人 ID", children: row.actorId },
                    { label: "操作", children: row.action },
                    { label: "目标租户", children: row.targetTenantId ?? "—" },
                    { label: "目标用户", children: row.subjectUserId ?? "—" },
                    { label: "原因", children: row.reason },
                  ]),
              ...("method" in row
                ? [
                    { label: "操作身份", children: <Actor row={row} /> },
                    { label: "请求", children: `${row.method} ${row.path}` },
                    { label: "路由", children: row.routePattern },
                    {
                      label: "响应",
                      children: `${row.statusCode} · ${row.durationMs} ms`,
                    },
                  ]
                : []),
              ...("message" in row
                ? [
                    {
                      label: "登录结果",
                      children: row.status === 1 ? "成功" : "失败",
                    },
                    { label: "消息", children: row.message },
                    { label: "客户端", children: row.userAgent },
                  ]
                : []),
            ]}
          />
          {"detail" in row && (
            <Typography>
              <pre>{JSON.stringify(row.detail, null, 2)}</pre>
            </Typography>
          )}
        </>
      )}
    </Drawer>
  );
}
