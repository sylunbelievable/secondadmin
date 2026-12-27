import { useQuery } from "@tanstack/react-query";
import { getRouteApi } from "@tanstack/react-router";
import {
  Button,
  Drawer,
  Form,
  InputNumber,
  Select,
  type TableColumnsType,
  Tabs,
  Tag,
} from "antd";
import { useState } from "react";
import { z } from "zod";
import {
  auditLogin,
  auditOperations,
  type LoginLog,
  type OperationLog,
} from "@/api/generated";
import { DataTableCard } from "@/components/pro/DataTableCard";
import { VirtualList } from "@/components/pro/VirtualList";
import { zodRule } from "@/lib/zodRule";
import { Actor, AuditDetail } from "./AuditDetail";
import { Filters, pageProps, TextFilter } from "./ops";

const route = getRouteApi("/_app/system/audit");
type Entry = LoginLog | OperationLog;
const operations: TableColumnsType<Entry> = [
  {
    title: "操作身份",
    render: (_, row) => "method" in row && <Actor row={row} />,
  },
  { title: "方法", dataIndex: "method" },
  { title: "路径", dataIndex: "path" },
  { title: "状态码", dataIndex: "statusCode" },
  { title: "耗时（毫秒）", dataIndex: "durationMs" },
];
function result(status: number) {
  return status === 1 ? "成功" : "失败";
}
const login: TableColumnsType<Entry> = [
  {
    title: "结果",
    render: (_, row) =>
      "status" in row && (
        <Tag color={row.status === 1 ? "success" : "error"}>
          {result(row.status)}
        </Tag>
      ),
  },
  { title: "消息", dataIndex: "message" },
];

/** 切换审计类型时清除不兼容的筛选条件，保留用户名与页大小。 */
export function TenantAuditPage() {
  const search = route.useSearch(),
    navigate = route.useNavigate();
  const { tab, page, pageSize, username, status, method, requestId } = search;
  const [id, setId] = useState<string>();
  const [stream, setStream] = useState(false);
  const list = useQuery({
    queryKey: ["audit", "tenant", search],
    queryFn: async ({ signal }) => {
      const common = { page, pageSize, username };
      if (tab === "login")
        return (
          await auditLogin({
            signal,
            query: { ...common, status },
            throwOnError: true,
          })
        ).data.data;
      return (
        await auditOperations({
          signal,
          query: { ...common, method, requestId, statusCode: status },
          throwOnError: true,
        })
      ).data.data;
    },
  });
  const rows = list.data?.items ?? [];
  return (
    <>
      <Tabs
        activeKey={tab}
        items={[
          { key: "login", label: "登录日志" },
          { key: "operation", label: "操作审计日志" },
        ]}
        onChange={(key) =>
          navigate({
            search: {
              tab: key === "login" ? "login" : "operation",
              page: 1,
              pageSize,
              username,
            },
          })
        }
      />
      <DataTableCard<Entry>
        title={tab === "login" ? "登录日志" : "操作审计日志"}
        search={search}
        {...pageProps<Entry>(list)}
        onSearchChange={(next) => navigate({ search: { ...search, ...next } })}
        toolbar={
          <>
            <Filters
              search={search}
              submit={(v) => navigate({ search: { ...search, ...v, page: 1 } })}
            >
              <TextFilter name="username" label="用户名" />
              {tab === "login" ? (
                <Form.Item label="登录结果" name="status">
                  <Select
                    allowClear
                    placeholder="全部结果"
                    options={[
                      { label: "成功", value: 1 },
                      { label: "失败", value: 2 },
                    ]}
                  />
                </Form.Item>
              ) : (
                <>
                  <TextFilter name="method" label="方法" />
                  <TextFilter name="requestId" label="请求 ID" />
                  <Form.Item
                    name="status"
                    label="状态码"
                    normalize={(v) => v ?? undefined}
                    rules={[zodRule(z.int().min(100).max(599).optional())]}
                  >
                    <InputNumber />
                  </Form.Item>
                </>
              )}
            </Filters>
            <Button disabled={!rows.length} onClick={() => setStream(true)}>
              日志流
            </Button>
          </>
        }
        columns={[
          { title: "时间", dataIndex: "createdAt" },
          { title: "用户名", dataIndex: "username" },
          ...(tab === "login" ? login : operations),
          { title: "客户端 IP", dataIndex: "clientIp" },
          { title: "请求 ID", dataIndex: "requestId" },
          {
            title: "详情",
            render: (_, row) => (
              <Button type="link" onClick={() => setId(row.id)}>
                查看
              </Button>
            ),
          },
        ]}
      />
      <Drawer
        title="当前页日志流"
        open={stream}
        size="large"
        onClose={() => setStream(false)}
      >
        {stream && (
          <VirtualList<Entry>
            items={rows}
            label="当前页日志流"
            itemKey={(r) => r.id}
            itemHeight={32}
            renderItem={(r) => (
              <Button size="small" type="text" onClick={() => setId(r.id)}>
                {r.createdAt} · {r.username} ·{" "}
                {"method" in r
                  ? `${r.statusCode} ${r.method} ${r.path}`
                  : result(r.status)}
              </Button>
            )}
          />
        )}
      </Drawer>
      <AuditDetail
        row={rows.find((r) => r.id === id)}
        close={() => setId(undefined)}
      />
    </>
  );
}
