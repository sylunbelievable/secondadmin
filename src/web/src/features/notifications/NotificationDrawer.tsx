import {
  AlertOutlined,
  BellOutlined,
  CheckSquareOutlined,
  ClockCircleOutlined,
  WarningOutlined,
} from "@ant-design/icons";
import { queryOptions, useQueries } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import {
  Button,
  Card,
  Drawer,
  Empty,
  Flex,
  Space,
  Spin,
  Tabs,
  Tag,
  Typography,
} from "antd";
import { createContext, useContext, useState } from "react";
import {
  type NotificationItem,
  type NotificationListData,
  notificationArchive,
  notificationCompleteTodo,
  notificationDismissTodo,
  notificationList,
  notificationMarkRead,
  notificationReadAll,
  notificationSummary,
} from "@/api/generated";
import { StatusView } from "@/components/status/StatusView";
import { recordPath, useSave } from "@/features/dashboard/catalog";
import { countdown, useNowSecond } from "./countdown";

/** 断线时让当前打开的收件箱同步轮询。 */
export const PollContext = createContext<number | false>(false);
/** 头部和消息中心复用汇总缓存。 */
export const summaryOptions = queryOptions({
  queryKey: ["notifications", "summary"],
  queryFn: async ({ signal }) =>
    (await notificationSummary({ signal, throwOnError: true })).data.data,
});
/** 按筛选条件缓存收件箱。 */
export function inboxOptions(
  query: NotificationListData["query"],
  refetchInterval: number | false,
) {
  return queryOptions({
    queryKey: ["notifications", "list", query],
    refetchInterval,
    queryFn: async ({ signal }) =>
      (await notificationList({ query, signal, throwOnError: true })).data.data,
  });
}
/** 业务跳转限定在站内，拒绝协议相对地址与反斜线。 */
export function internalPath(url?: string) {
  return !!url && /^\/(?!\/)/.test(url) && !/[\\\r\n\t]/.test(url);
}
/** 消息分类和优先级标签。 */
export const categories: Record<string, string> = {
  system: "系统通知",
  alert: "紧急提醒",
  todo: "待办",
  countdown_todo: "倒计时待办",
};
/** 服务端优先级对应的展示名称。 */
export const priorities: Record<string, string> = {
  low: "低",
  normal: "普通",
  high: "高",
  urgent: "紧急",
};
const icons: Record<string, React.ReactNode> = {
  system: <BellOutlined />,
  alert: <AlertOutlined />,
  todo: <CheckSquareOutlined />,
  countdown_todo: <ClockCircleOutlined />,
};
/** 分类图标配合文字显示。 */
export function Category({ item }: { item: NotificationItem }) {
  return (
    <Tag
      icon={icons[item.category]}
      color={item.category === "alert" ? "error" : "default"}
    >
      {categories[item.category]}
    </Tag>
  );
}
/** 单独订阅秒钟，避免整张表格重绘。 */
function Timer({ dueAt }: { dueAt: string }) {
  const time = countdown(dueAt, useNowSecond());
  if (!time) return null;
  return (
    <Space wrap>
      <Tag
        icon={time.overdue ? <WarningOutlined /> : <ClockCircleOutlined />}
        color={time.overdue ? "error" : "processing"}
      >
        {time.label}
      </Tag>
      {time.soon && (
        <Tag icon={<WarningOutlined />} color="warning">
          即将超时
        </Tag>
      )}
    </Space>
  );
}
/** 已结束的待办不再显示逾期提示。 */
export function Todo({ item }: { item: NotificationItem }) {
  if (item.todoStatus === "done") return <Tag>已完成</Tag>;
  if (item.todoStatus === "dismissed") return <Tag>已忽略</Tag>;
  if (item.todoStatus !== "pending") return null;
  return item.dueAt && item.category === "countdown_todo" ? (
    <Timer dueAt={item.dueAt} />
  ) : (
    <Tag>待处理</Tag>
  );
}
/** 共享单条消息操作，抽屉保留高频入口。 */
export function Actions({
  item,
  close,
}: {
  item: NotificationItem;
  close?: () => void;
}) {
  const navigate = useNavigate();
  const save = useSave("notifications", (action: typeof notificationMarkRead) =>
    action({ path: recordPath(item.id), throwOnError: true }),
  );
  return (
    <Space wrap size="small">
      {internalPath(item.actionUrl) && (
        <Button
          size="small"
          onClick={() => {
            close?.();
            void navigate({ href: item.actionUrl });
          }}
        >
          去处理
        </Button>
      )}
      {item.todoStatus === "pending" && (
        <>
          <Button
            size="small"
            disabled={save.isPending}
            onClick={() => save.mutate(notificationCompleteTodo)}
          >
            标记完成
          </Button>
          {!close && (
            <Button
              size="small"
              disabled={save.isPending}
              onClick={() => save.mutate(notificationDismissTodo)}
            >
              忽略
            </Button>
          )}
        </>
      )}
      {!item.isRead && (
        <Button
          size="small"
          disabled={save.isPending}
          onClick={() => save.mutate(notificationMarkRead)}
        >
          标为已读
        </Button>
      )}
      {!close && (
        <Button
          size="small"
          disabled={save.isPending}
          onClick={() => save.mutate(notificationArchive)}
        >
          归档
        </Button>
      )}
    </Space>
  );
}
/** 全部已读仅变更阅读状态。 */
export function ReadAll() {
  const save = useSave("notifications", () =>
    notificationReadAll({ body: {}, throwOnError: true }),
  );
  return (
    <Button loading={save.isPending} onClick={() => save.mutate(undefined)}>
      全部已读
    </Button>
  );
}
const tabs = [
  { key: "all", label: "全部" },
  { key: "alert", label: "紧急提醒" },
  { key: "todo", label: "待办与倒计时" },
  { key: "system", label: "系统通知" },
];
/** 两类待办分别请求并按创建时间合并，避免遗漏。 */
export function NotificationDrawer({ close }: { close: () => void }) {
  const [tab, setTab] = useState("all");
  const navigate = useNavigate();
  const interval = useContext(PollContext);
  const queries = useQueries({
    queries: (tab === "todo"
      ? ["todo", "countdown_todo"]
      : [tab === "all" ? undefined : tab]
    ).map((category) =>
      inboxOptions({ category, page: 1, pageSize: 20 }, interval),
    ),
  });
  const rows = queries
    .flatMap((q) => q.data?.items ?? [])
    .sort((a, b) => Date.parse(b.createdAt) - Date.parse(a.createdAt))
    .slice(0, 20);
  return (
    <Drawer
      open
      size={480}
      title="消息中心"
      extra={<ReadAll />}
      onClose={close}
      footer={
        <Button
          block
          type="primary"
          onClick={() => {
            close();
            void navigate({ href: "/notifications" });
          }}
        >
          进入完整消息中心
        </Button>
      }
    >
      <Tabs activeKey={tab} items={tabs} onChange={setTab} />
      {queries.some((q) => q.isError) ? (
        <StatusView
          kind="server-error"
          onRetry={() => queries.forEach((q) => void q.refetch())}
        />
      ) : (
        <Spin spinning={queries.some((q) => q.isFetching)}>
          <Flex vertical gap="small">
            {!rows.length && !queries.some((q) => q.isPending) && (
              <Empty description="暂无消息" />
            )}
            {rows.map((item) => (
              <Card key={item.id} size="small">
                <Flex vertical gap="small">
                  <Space wrap>
                    <Category item={item} />
                    {!item.isRead && <Tag color="processing">未读</Tag>}
                    <Typography.Text strong>{item.title}</Typography.Text>
                  </Space>
                  <Typography.Text>{item.content}</Typography.Text>
                  <Todo item={item} />
                  <Actions item={item} close={close} />
                </Flex>
              </Card>
            ))}
          </Flex>
        </Spin>
      )}
    </Drawer>
  );
}
