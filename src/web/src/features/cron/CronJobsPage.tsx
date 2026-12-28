import {
  CheckCircleOutlined,
  ClockCircleOutlined,
  CloseCircleOutlined,
  MinusCircleOutlined,
  SyncOutlined,
} from "@ant-design/icons";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { getRouteApi } from "@tanstack/react-router";
import {
  App,
  Button,
  Descriptions,
  Drawer,
  Flex,
  Form,
  Input,
  Popconfirm,
  Select,
  Space,
  Switch,
  Tag,
  Tooltip,
  Typography,
} from "antd";
import dayjs from "dayjs";
import { useEffect, useRef, useState } from "react";
import { z } from "zod";
import { newIdempotencyKey } from "@/api/client";
import {
  type CronJobItem,
  type CronTenantCreateData,
  cronTenantCreate,
  cronTenantHandlers,
  cronTenantList,
  cronTenantPatch,
  cronTenantRemove,
  cronTenantRunNow,
  type HandlerSpec,
  platformCronCreate,
  platformCronHandlers,
  platformCronList,
  platformCronPatch,
  platformCronRemove,
  platformCronRunNow,
} from "@/api/generated";
import { DataTableCard } from "@/components/pro/DataTableCard";
import { FormDrawer } from "@/components/pro/FormDrawer";
import { Permission } from "@/components/pro/Permission";
import { StatusView } from "@/components/status/StatusView";
import { applyServerFieldErrors, zodRule } from "@/lib/zodRule";
import { Filters, pageProps, sdkId, TextFilter } from "../logs/ops";

const endpoints = {
  tenant: {
    handlers: cronTenantHandlers,
    list: cronTenantList,
    create: cronTenantCreate,
    patch: cronTenantPatch,
    remove: cronTenantRemove,
    run: cronTenantRunNow,
  },
  platform: {
    handlers: platformCronHandlers,
    list: platformCronList,
    create: platformCronCreate,
    patch: platformCronPatch,
    remove: platformCronRemove,
    run: platformCronRunNow,
  },
};
type Scope = keyof typeof endpoints;
const statuses: Record<string, [string, string, typeof ClockCircleOutlined]> = {
  idle: ["未执行", "default", MinusCircleOutlined],
  enqueued: ["已入队", "blue", ClockCircleOutlined],
  running: ["执行中", "processing", SyncOutlined],
  succeeded: ["成功", "success", CheckCircleOutlined],
  failed: ["失败", "error", CloseCircleOutlined],
};
function statusTag(value: string) {
  const [label, color, Icon] = statuses[value] ?? [
    value,
    "default",
    MinusCircleOutlined,
  ];
  return (
    <Tag icon={<Icon />} color={color}>
      {label}
    </Tag>
  );
}
function relative(value: string | null, now: number, next = false) {
  if (!value) return "—";
  const date = dayjs(value);
  const seconds = date.diff(now, "second");
  const delta = Math.abs(seconds);
  const age =
    delta < 3600
      ? `${Math.floor(delta / 60)} 分钟`
      : delta < 86400
        ? `${Math.floor(delta / 3600)} 小时`
        : `${Math.floor(delta / 86400)} 天`;
  return (
    <Tooltip title={date.format("YYYY-MM-DD HH:mm:ss")}>
      <span>
        {next && seconds < 60
          ? "即将执行"
          : delta < 60
            ? "刚刚"
            : age + (seconds > 0 ? "后" : "前")}
      </span>
    </Tooltip>
  );
}
const presets = [
  ["每 5 分钟", "*/5 * * * *"],
  ["每小时", "0 * * * *"],
  ["每天 02:00", "0 2 * * *"],
  ["每周一 03:00", "0 3 * * 1"],
] as const;
const required = z.string().trim().min(1, "请填写此项");
/** 校验标准 5 段 Cron 表达式（分 时 日 月 周）。 */
const cronExprRule = zodRule(
  z
    .string()
    .trim()
    .min(1, "请填写 Cron 表达式")
    .regex(/^(\S+\s+){4}\S+$/, "请输入 5 段标准 Cron 表达式，如 */5 * * * *"),
);
const payloadRule = zodRule(
  z.string().refine((value) => {
    try {
      const parsed = JSON.parse(value);
      return (
        parsed !== null && typeof parsed === "object" && !Array.isArray(parsed)
      );
    } catch {
      return false;
    }
  }, "请输入合法的 JSON 对象"),
);
type Draft = Omit<CronTenantCreateData["body"], "payload"> & {
  payload: string;
};
function handlerOptions(handlers: HandlerSpec[]) {
  return handlers.map((h) => ({
    value: h.kind,
    label: `${h.name} · ${h.kind}`,
  }));
}
function CronEditor({
  scope,
  row,
  handlers,
  close,
}: {
  scope: Scope;
  row?: CronJobItem;
  handlers: HandlerSpec[];
  close: () => void;
}) {
  const api = endpoints[scope];
  const { message } = App.useApp();
  const cache = useQueryClient();
  const [form] = Form.useForm<Draft>();
  // 固定编辑快照，后台刷新不覆盖未提交的草稿。
  const [initial] = useState(() =>
    row
      ? { ...row, payload: JSON.stringify(row.payload, null, 2) }
      : { enabled: true, timezone: "Asia/Shanghai", payload: "{}" },
  );
  const edited = useRef(new Set<string>());
  function fill(kind: string) {
    const handler = handlers.find((h) => h.kind === kind);
    if (!handler || row) return;
    const defaults = {
      name: handler.name,
      cronExpr: handler.defaultCron,
      payload: JSON.stringify(handler.defaultPayload ?? {}, null, 2),
    };
    for (const field of ["name", "cronExpr", "payload"] as const)
      if (!edited.current.has(field))
        form.setFieldValue(field, defaults[field]);
  }
  const save = useMutation({
    mutationFn: async ({ code, kind, payload, ...fields }: Draft) => {
      const body = { ...fields, payload: JSON.parse(payload) };
      if (row)
        await api.patch({
          path: { id: sdkId(row.id) },
          body,
          throwOnError: true,
        });
      else
        await api.create({
          body: { code, kind, ...body },
          headers: { "Idempotency-Key": newIdempotencyKey() },
          throwOnError: true,
        });
    },
    onSuccess: () => {
      message.success("定时任务已保存");
      close();
      return cache.invalidateQueries({ queryKey: ["cron", scope, "list"] });
    },
    onError: (e) => {
      if (!applyServerFieldErrors(form, e)) message.error(e.message);
    },
  });
  return (
    <FormDrawer<Draft>
      title={row ? "编辑定时任务" : "新建定时任务"}
      open
      form={form}
      initialValues={initial}
      confirmLoading={save.isPending}
      onCancel={close}
      onFinish={(values) => save.mutate(values)}
    >
      <Form.Item
        name="code"
        label="编码"
        rules={[
          zodRule(
            z
              .string()
              .regex(/^[a-z0-9_-]+$/, "仅限小写字母、数字、下划线和短横线"),
          ),
        ]}
      >
        <Input disabled={!!row} />
      </Form.Item>
      <Form.Item
        name="kind"
        htmlFor="cron-kind"
        label="任务类型"
        rules={[zodRule(required)]}
      >
        <Select
          id="cron-kind"
          disabled={!!row}
          options={handlerOptions(handlers)}
          onChange={fill}
        />
      </Form.Item>
      <Form.Item name="name" label="名称" rules={[zodRule(required)]}>
        <Input onChange={() => edited.current.add("name")} />
      </Form.Item>
      <Form.Item
        name="cronExpr"
        label="Cron 表达式"
        rules={[cronExprRule]}
        extra={
          <Flex wrap>
            {presets.map(([label, expr]) => (
              <Button
                key={expr}
                type="link"
                size="small"
                onClick={() => {
                  edited.current.add("cronExpr");
                  form.setFieldValue("cronExpr", expr);
                }}
              >
                {label} ({expr})
              </Button>
            ))}
          </Flex>
        }
      >
        <Input onChange={() => edited.current.add("cronExpr")} />
      </Form.Item>
      <Form.Item name="timezone" label="时区" rules={[zodRule(required)]}>
        <Select
          options={[
            "Asia/Shanghai",
            "UTC",
            "America/New_York",
            "Europe/London",
          ].map((value) => ({ value }))}
        />
      </Form.Item>
      <Form.Item name="payload" label="任务参数 (JSON)" rules={[payloadRule]}>
        <Input.TextArea
          rows={5}
          onChange={() => edited.current.add("payload")}
        />
      </Form.Item>
      <Form.Item
        name="enabled"
        htmlFor="cron-enabled"
        label="启用"
        valuePropName="checked"
      >
        <Switch id="cron-enabled" />
      </Form.Item>
    </FormDrawer>
  );
}
function CronDetail({ row }: { row: CronJobItem }) {
  return (
    <>
      <Descriptions
        column={1}
        items={[
          { label: "任务 ID", children: row.id },
          { label: "名称", children: row.name },
          { label: "编码", children: row.code },
          { label: "范围", children: row.scope },
          { label: "租户 ID", children: row.tenantId ?? "—" },
          { label: "任务类型", children: row.kind },
          { label: "Cron 表达式", children: row.cronExpr },
          { label: "时区", children: row.timezone },
          { label: "状态", children: row.enabled ? "已启用" : "已暂停" },
          { label: "待手动触发", children: row.triggerNow ? "是" : "否" },
          { label: "下次执行", children: row.nextRunAt },
          { label: "上次执行", children: row.lastRunAt ?? "—" },
          { label: "执行状态", children: statusTag(row.lastStatus) },
          { label: "最近任务 ID", children: row.lastJobId ?? "—" },
          { label: "创建时间", children: row.createdAt },
          { label: "更新时间", children: row.updatedAt },
        ]}
      />
      <Typography.Title level={5}>任务参数</Typography.Title>
      <Typography>
        <pre>{JSON.stringify(row.payload, null, 2)}</pre>
      </Typography>
      <Typography.Title level={5}>最近错误</Typography.Title>
      <Typography>
        <pre>{row.lastError || "无"}</pre>
      </Typography>
    </>
  );
}
/** 租户权限检查通过后才加载任务与处理器。 */
export function CronJobsPage({ scope }: { scope: Scope }) {
  const page = <CronTable key={scope} scope={scope} />;
  return scope === "tenant" ? (
    <Permission code="cron:read" fallback={<StatusView kind="forbidden" />}>
      {page}
    </Permission>
  ) : (
    page
  );
}
function CronTable({ scope }: { scope: Scope }) {
  const route = getRouteApi(
    scope === "tenant" ? "/_app/system/cron" : "/_app/platform/cron",
  );
  const search = route.useSearch();
  const navigate = route.useNavigate();
  const api = endpoints[scope];
  const cache = useQueryClient();
  const { message } = App.useApp();
  const [interval, setIntervalMs] = useState(0);
  const [now, setNow] = useState(Date.now);
  useEffect(() => {
    const timer = setInterval(() => setNow(Date.now()), 15000);
    return () => clearInterval(timer);
  }, []);
  const [editor, setEditor] = useState<CronJobItem | null>();
  const [id, setId] = useState<string>();
  const handlers = useQuery({
    queryKey: ["cron", scope, "handlers"],
    queryFn: async ({ signal }) =>
      (await api.handlers({ signal, throwOnError: true })).data.data,
  });
  const list = useQuery({
    queryKey: ["cron", scope, "list", search],
    refetchInterval: interval || false,
    queryFn: async ({ signal }) =>
      (
        await api.list({
          signal,
          query: {
            ...search,
            enabled:
              search.enabled === undefined
                ? undefined
                : search.enabled === "true",
          },
          throwOnError: true,
        })
      ).data.data,
  });
  const detail = list.data?.items.find((row) => row.id === id);
  const action = useMutation({
    mutationFn: async ({
      row,
      type,
    }: {
      row: CronJobItem;
      type: "run" | "remove" | "toggle";
    }) => {
      const path = { id: sdkId(row.id) };
      if (type === "run")
        await api.run({
          path,
          headers: { "Idempotency-Key": newIdempotencyKey() },
          throwOnError: true,
        });
      else if (type === "remove")
        await api.remove({ path, throwOnError: true });
      else
        await api.patch({
          path,
          body: { enabled: !row.enabled },
          throwOnError: true,
        });
    },
    onSuccess: (_, { type }) => {
      message.success(
        {
          run: "已提交执行请求",
          remove: "定时任务已删除",
          toggle: "启用状态已更新",
        }[type],
      );
      return cache.invalidateQueries({ queryKey: ["cron", scope, "list"] });
    },
    onError: (e) => void message.error(e.message),
  });
  return (
    <>
      {handlers.error && (
        <StatusView
          kind="server-error"
          title="处理器加载失败"
          onRetry={() => void handlers.refetch()}
        />
      )}
      <DataTableCard<CronJobItem>
        title="定时任务"
        search={search}
        {...pageProps(list)}
        onSearchChange={(next) => navigate({ search: { ...search, ...next } })}
        toolbar={
          <>
            <Filters
              search={search}
              submit={(v) => navigate({ search: { ...search, ...v, page: 1 } })}
            >
              <TextFilter name="keyword" label="关键词" />
              <Form.Item name="kind" label="任务类型">
                <Select
                  allowClear
                  placeholder="全部类型"
                  loading={handlers.isFetching}
                  options={handlerOptions(handlers.data ?? [])}
                />
              </Form.Item>
              <Form.Item name="enabled" label="状态">
                <Select
                  allowClear
                  placeholder="全部"
                  options={[
                    { label: "已启用", value: "true" },
                    { label: "已暂停", value: "false" },
                  ]}
                />
              </Form.Item>
            </Filters>
            <Space>
              自动刷新
              <Select
                aria-label="自动刷新"
                value={interval}
                onChange={setIntervalMs}
                options={[0, 5, 10, 30].map((s) => ({
                  label: s ? `${s} 秒` : "关闭",
                  value: s * 1000,
                }))}
              />
            </Space>
            <Button
              loading={list.isFetching}
              onClick={() => void list.refetch()}
            >
              刷新
            </Button>
            <Permission code="cron:create">
              <Button
                type="primary"
                disabled={!handlers.data?.length}
                onClick={() => setEditor(null)}
              >
                新建定时任务
              </Button>
            </Permission>
          </>
        }
        columns={[
          {
            title: "名称与编码",
            render: (_, row) => (
              <Flex vertical>
                {row.name}
                <Typography.Text type="secondary">{row.code}</Typography.Text>
              </Flex>
            ),
          },
          { title: "任务类型", render: (_, row) => <Tag>{row.kind}</Tag> },
          {
            title: "Cron / 时区",
            render: (_, row) => (
              <Flex vertical>
                <Typography.Text code>{row.cronExpr}</Typography.Text>
                <Typography.Text type="secondary">
                  {row.timezone}
                </Typography.Text>
              </Flex>
            ),
          },
          {
            title: "启用状态",
            render: (_, row) => (
              <Permission
                code="cron:update"
                fallback={row.enabled ? "已启用" : "已暂停"}
              >
                <Switch
                  aria-label={`启用 ${row.name}`}
                  checked={row.enabled}
                  disabled={action.isPending}
                  loading={
                    action.isPending &&
                    action.variables.type === "toggle" &&
                    action.variables.row.id === row.id
                  }
                  onChange={() => action.mutate({ type: "toggle", row })}
                />
              </Permission>
            ),
          },
          {
            title: "下次执行",
            render: (_, row) =>
              row.enabled ? relative(row.nextRunAt, now, true) : "已暂停",
          },
          {
            title: "上次执行",
            render: (_, row) => (
              <Flex vertical align="start">
                {statusTag(row.lastStatus)}
                {relative(row.lastRunAt, now)}
              </Flex>
            ),
          },
          {
            title: "操作",
            render: (_, row) => (
              <Space size={0}>
                <Permission code="cron:run">
                  <Popconfirm
                    title="确认立即执行？"
                    okText="确认执行"
                    onConfirm={() => action.mutate({ type: "run", row })}
                  >
                    <Button type="link" disabled={action.isPending}>
                      立即执行
                    </Button>
                  </Popconfirm>
                </Permission>
                <Button type="link" onClick={() => setId(row.id)}>
                  详情
                </Button>
                {scope === "tenant" && (
                  <Button
                    type="link"
                    onClick={() =>
                      navigate({
                        to: "/system/jobs",
                        search: {
                          kind: row.kind,
                          page: 1,
                          pageSize: undefined,
                        },
                      })
                    }
                  >
                    执行记录
                  </Button>
                )}
                <Permission code="cron:update">
                  <Button type="link" onClick={() => setEditor(row)}>
                    编辑
                  </Button>
                </Permission>
                <Permission code="cron:delete">
                  <Popconfirm
                    title="确认删除定时任务？"
                    okText="确认删除"
                    onConfirm={() => action.mutate({ type: "remove", row })}
                  >
                    <Button type="link" danger disabled={action.isPending}>
                      删除
                    </Button>
                  </Popconfirm>
                </Permission>
              </Space>
            ),
          },
        ]}
      />
      {editor !== undefined && (
        <CronEditor
          scope={scope}
          handlers={handlers.data ?? []}
          row={editor ?? undefined}
          close={() => setEditor(undefined)}
        />
      )}
      <Drawer
        title="定时任务详情"
        open={!!id}
        onClose={() => setId(undefined)}
        size="large"
      >
        {detail ? <CronDetail row={detail} /> : <StatusView kind="empty" />}
      </Drawer>
    </>
  );
}
