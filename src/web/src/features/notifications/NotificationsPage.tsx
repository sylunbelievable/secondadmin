import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { getRouteApi } from "@tanstack/react-router";
import {
  App,
  Button,
  Card,
  Checkbox,
  DatePicker,
  Flex,
  Form,
  Input,
  Select,
  Space,
  Spin,
  Statistic,
  Tag,
  TreeSelect,
  Typography,
} from "antd";
import type { Dayjs } from "dayjs";
import { useContext, useState } from "react";
import { z } from "zod";
import { newIdempotencyKey } from "@/api/client";
import {
  type NotificationDispatchData,
  type NotificationItem,
  notificationDispatch,
} from "@/api/generated";
import { DataTableCard } from "@/components/pro/DataTableCard";
import { FormDrawer } from "@/components/pro/FormDrawer";
import { Permission } from "@/components/pro/Permission";
import { StatusView } from "@/components/status/StatusView";
import { requiredText } from "@/features/dashboard/catalog";
import {
  departments,
  departmentTree,
  directoryOptions,
} from "@/features/departments/DepartmentsPage";
import { applyServerFieldErrors, zodRule } from "@/lib/zodRule";
import {
  Actions,
  Category,
  categories,
  inboxOptions,
  internalPath,
  PollContext,
  priorities,
  ReadAll,
  summaryOptions,
  Todo,
} from "./NotificationDrawer";

const route = getRouteApi("/_app/notifications");
const targets = {
  users: "用户",
  roles: "角色",
  departments: "部门",
  all_tenant: "全租户",
};
const states = {
  pending: "待处理",
  done: "已完成",
  dismissed: "已忽略",
  none: "非待办",
};
const options = (labels: Record<string, string>) =>
  Object.entries(labels).map(([value, label]) => ({ value, label }));
const initial = {
  targetType: "users",
  category: "system",
  priority: "normal",
  includeSubDepts: true,
};
type Draft = Omit<
  NotificationDispatchData["body"],
  "dueAt" | "remindAt" | "meta"
> & { dueAt?: Dayjs; remindAt?: Dayjs; meta?: string };
const recipients = zodRule(z.array(z.string()).min(1, "请选择接收对象"));
const metadata = zodRule(
  z
    .string()
    .optional()
    .refine((raw) => {
      if (!raw) return true;
      try {
        return z.record(z.string(), z.unknown()).safeParse(JSON.parse(raw))
          .success;
      } catch {
        return false;
      }
    }, "请输入 JSON 对象"),
);
function Dispatch({ close }: { close: () => void }) {
  const [form] = Form.useForm<Draft>();
  const target = Form.useWatch("targetType", form) ?? initial.targetType;
  const category = Form.useWatch("category", form);
  const people = useQuery({
    ...directoryOptions(target === "roles" ? "roles" : "users"),
    enabled: target === "users" || target === "roles",
  });
  const depts = useQuery({ ...departments, enabled: target === "departments" });
  const choices = target === "departments" ? depts : people;
  const { message } = App.useApp();
  const qc = useQueryClient();
  const send = useMutation({
    mutationFn: ({ dueAt, remindAt, meta, ...values }: Draft) =>
      notificationDispatch({
        body: {
          ...values,
          dueAt: dueAt?.toISOString(),
          remindAt: remindAt?.toISOString(),
          meta: meta ? JSON.parse(meta) : undefined,
        },
        headers: { "Idempotency-Key": newIdempotencyKey() },
        throwOnError: true,
      }),
    onSuccess: ({ data }) => {
      message.success(`已发送 ${data.data.sentCount} 条通知`);
      close();
      void qc.invalidateQueries({ queryKey: ["notifications"] });
    },
    onError: (e) => {
      if (!applyServerFieldErrors(form, e)) message.error(e.message);
    },
  });
  return (
    <FormDrawer<Draft>
      title="发送通知 / 派发倒计时待办"
      open
      form={form}
      initialValues={initial}
      onCancel={close}
      onFinish={send.mutate}
      confirmLoading={send.isPending}
    >
      <Form.Item name="targetType" label="发送范围" rules={[requiredText]}>
        <Select options={options(targets)} />
      </Form.Item>
      {target !== "all_tenant" && choices.error && (
        <StatusView
          kind="server-error"
          onRetry={() => void choices.refetch()}
        />
      )}
      {target === "departments" ? (
        <>
          <Form.Item
            name="deptIds"
            label="部门"
            rules={[recipients]}
            preserve={false}
          >
            <TreeSelect
              multiple
              loading={depts.isFetching}
              treeData={departmentTree(depts.data ?? [])}
            />
          </Form.Item>
          <Form.Item name="includeSubDepts" valuePropName="checked">
            <Checkbox>包含子部门</Checkbox>
          </Form.Item>
        </>
      ) : (
        target !== "all_tenant" && (
          <Form.Item
            key={target}
            name={target === "roles" ? "roleIds" : "userIds"}
            label={target === "roles" ? "角色" : "用户"}
            rules={[recipients]}
            preserve={false}
          >
            <Select
              mode="multiple"
              showSearch={{ optionFilterProp: "label" }}
              loading={people.isFetching}
              options={people.data}
            />
          </Form.Item>
        )
      )}
      <Form.Item name="category" label="分类" rules={[requiredText]}>
        <Select options={options(categories)} />
      </Form.Item>
      <Form.Item name="priority" label="优先级">
        <Select options={options(priorities)} />
      </Form.Item>
      <Form.Item
        name="title"
        label="标题"
        rules={[
          zodRule(
            z
              .string()
              .trim()
              .min(1, "请填写标题")
              .refine((v) => Array.from(v).length <= 200, "标题最多 200 字"),
          ),
        ]}
      >
        <Input maxLength={200} />
      </Form.Item>
      <Form.Item name="content" label="内容">
        <Input.TextArea />
      </Form.Item>
      <Form.Item
        name="dueAt"
        label="截止时间"
        rules={
          category === "countdown_todo"
            ? [
                zodRule(
                  z.custom<Dayjs>((v) => !!v, "请选择截止时间"),
                  {
                    required: true,
                  },
                ),
              ]
            : []
        }
      >
        <DatePicker showTime />
      </Form.Item>
      <Form.Item name="remindAt" label="提醒时间">
        <DatePicker showTime />
      </Form.Item>
      <Form.Item name="bizType" label="业务类型">
        <Input />
      </Form.Item>
      <Form.Item name="bizId" label="业务编号">
        <Input />
      </Form.Item>
      <Form.Item
        name="actionUrl"
        label="处理地址"
        rules={[
          zodRule(
            z
              .string()
              .optional()
              .refine((v) => !v || internalPath(v), "请输入以 / 开头的站内路径")
              .refine(
                (v) => !v || new TextEncoder().encode(v).length <= 512,
                "处理地址最多 512 字节",
              ),
          ),
        ]}
      >
        <Input />
      </Form.Item>
      <Form.Item name="meta" label="附加信息（JSON 对象）" rules={[metadata]}>
        <Input.TextArea />
      </Form.Item>
    </FormDrawer>
  );
}
const metrics = {
  unreadCount: "未读数",
  pendingTodoCount: "待办数",
  urgentCount: "紧急提醒",
  overdueCount: "已逾期",
  dueSoonCount: "即将超时",
};
/** 租户收件箱和通知派发入口。 */
export function NotificationsPage() {
  const search = route.useSearch(),
    navigate = route.useNavigate();
  const [open, setOpen] = useState(false);
  const list = useQuery(inboxOptions(search, useContext(PollContext)));
  const summary = useQuery(summaryOptions);
  function filter(next: Partial<typeof search>) {
    void navigate({ search: { ...search, ...next, page: 1 } });
  }
  return (
    <Flex vertical gap="middle">
      {summary.error ? (
        <StatusView
          kind="server-error"
          onRetry={() => void summary.refetch()}
        />
      ) : (
        <Spin spinning={summary.isFetching}>
          <Flex wrap gap="small">
            {(Object.keys(metrics) as (keyof typeof metrics)[]).map((key) => (
              <Card key={key} size="small" style={{ flex: "1 1 120px" }}>
                <Statistic
                  title={metrics[key]}
                  value={summary.data?.[key] ?? "—"}
                />
              </Card>
            ))}
          </Flex>
        </Spin>
      )}
      <DataTableCard<NotificationItem>
        rowKey="id"
        title="消息中心"
        search={search}
        onSearchChange={(next) =>
          void navigate({ search: { ...search, ...next } })
        }
        loading={list.isPending}
        isRefetching={list.isRefetching}
        error={list.error}
        onRetry={() => void list.refetch()}
        dataSource={list.data?.items}
        total={list.data?.total ?? 0}
        toolbar={
          <>
            <Input.Search
              style={{ width: 200 }}
              aria-label="关键词"
              placeholder="标题或内容"
              key={search.keyword}
              defaultValue={search.keyword}
              allowClear
              onSearch={(keyword) => filter({ keyword })}
            />
            <Input.Search
              style={{ width: 200 }}
              aria-label="业务类型"
              placeholder="业务类型"
              key={`biz-${search.bizType}`}
              defaultValue={search.bizType}
              allowClear
              onSearch={(bizType) => filter({ bizType })}
            />
            {(
              [
                ["category", "分类", categories],
                ["priority", "优先级", priorities],
                ["todoStatus", "待办状态", states],
              ] as const
            ).map(([key, label, labels]) => (
              <Select
                key={key}
                style={{ minWidth: 128 }}
                aria-label={label}
                placeholder={label}
                allowClear
                value={search[key]}
                options={options(labels)}
                onChange={(value) => filter({ [key]: value })}
              />
            ))}
            <Checkbox
              checked={!!search.unreadOnly}
              onChange={(e) => filter({ unreadOnly: e.target.checked })}
            >
              仅未读
            </Checkbox>
            <ReadAll />
            <Permission code="notifications:dispatch">
              <Button type="primary" onClick={() => setOpen(true)}>
                发送通知 / 派发倒计时待办
              </Button>
            </Permission>
          </>
        }
        columns={[
          { title: "分类", render: (_, item) => <Category item={item} /> },
          {
            title: "消息",
            width: 320,
            render: (_, item) => (
              <Flex
                vertical
                style={{
                  maxWidth: 320,
                  whiteSpace: "pre-wrap",
                  overflowWrap: "anywhere",
                }}
              >
                <Typography.Text strong={!item.isRead}>
                  {item.isRead ? "已读" : "未读"} · {item.title}
                </Typography.Text>
                {item.content}
                <Typography.Text type="secondary">
                  {new Date(item.createdAt).toLocaleString()}
                </Typography.Text>
              </Flex>
            ),
          },
          {
            title: "优先级",
            render: (_, item) => (
              <Tag color={item.priority === "urgent" ? "error" : "default"}>
                {priorities[item.priority]}
              </Tag>
            ),
          },
          { title: "待办与倒计时", render: (_, item) => <Todo item={item} /> },
          {
            title: "关联业务",
            render: (_, item) => (
              <Space>
                {item.bizType && <Tag>{item.bizType}</Tag>}
                {item.bizId && <Tag>{item.bizId}</Tag>}
              </Space>
            ),
          },
          { title: "操作", render: (_, item) => <Actions item={item} /> },
        ]}
      />
      {open && <Dispatch close={() => setOpen(false)} />}
    </Flex>
  );
}
