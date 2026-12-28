import {
  CheckCircleOutlined,
  ClockCircleOutlined,
  CloseCircleOutlined,
  StopOutlined,
  SyncOutlined,
} from "@ant-design/icons";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { getRouteApi } from "@tanstack/react-router";
import {
  App,
  Button,
  Descriptions,
  Drawer,
  Form,
  Input,
  Popconfirm,
  Select,
  Skeleton,
  Space,
  Spin,
  Tag,
  Typography,
} from "antd";
import { type ReactNode, useState } from "react";
import { z } from "zod";
import { newIdempotencyKey } from "@/api/client";
import {
  fileDownloadUrl,
  type JobExportUsersData,
  type JobItem,
  jobExportUsers,
  jobGet,
  jobList,
  jobReplay,
} from "@/api/generated";
import { DataTableCard } from "@/components/pro/DataTableCard";
import { FormModal } from "@/components/pro/FormModal";
import { Permission } from "@/components/pro/Permission";
import { StatusView } from "@/components/status/StatusView";
import { applyServerFieldErrors, zodRule } from "@/lib/zodRule";
import { decimalId, Filters, pageProps, sdkId, TextFilter } from "../logs/ops";

const route = getRouteApi("/_app/system/jobs");
const states: Record<string, [string, string, ReactNode]> = {
  pending: [
    "等待中",
    "default",
    <ClockCircleOutlined key="ClockCircleOutlined" />,
  ],
  running: ["执行中", "processing", <SyncOutlined key="SyncOutlined" />],
  succeeded: [
    "成功",
    "success",
    <CheckCircleOutlined key="CheckCircleOutlined" />,
  ],
  failed: ["失败", "error", <CloseCircleOutlined key="CloseCircleOutlined" />],
  dead_letter: ["死信", "warning", <StopOutlined key="StopOutlined" />],
};
function statusTag(status: string) {
  const [label, color, icon] = states[status] ?? [status];
  return (
    <Tag color={color} icon={icon}>
      {label}
    </Tag>
  );
}
const exportFileSchema = z.object({
  fileId: decimalId,
  fileName: z.string().optional().catch(undefined),
  rowCount: z.int().nonnegative().optional().catch(undefined),
});
/** 只接受无损的十进制文件编号，忽略无效的附加信息。 */
export function extractExportFileId(
  result: unknown,
): { fileId: string; fileName?: string; rowCount?: number } | null {
  const parsed = exportFileSchema.safeParse(result);
  return parsed.success ? parsed.data : null;
}
function DownloadButton({
  job,
  primary = false,
}: {
  job: JobItem;
  primary?: boolean;
}) {
  const { message } = App.useApp();
  const download = useMutation({
    mutationFn: async (fileId: string) =>
      (
        await fileDownloadUrl({
          path: { id: sdkId(fileId) },
          throwOnError: true,
        })
      ).data.data,
    onSuccess: ({ url }) => {
      window.open(url, "_blank", "noopener,noreferrer");
    },
    onError: (e) => void message.error(e.message),
  });
  const file = job.status === "succeeded" && extractExportFileId(job.result);
  if (!file) return null;
  return (
    <Button
      type={primary ? "primary" : "link"}
      loading={download.isPending}
      onClick={() => download.mutate(file.fileId)}
    >
      {primary ? "下载导出文件" : "下载"}
    </Button>
  );
}
type ExportFilters = JobExportUsersData["body"];
function ExportUsers({ onCreated }: { onCreated: (id: string) => void }) {
  const [open, setOpen] = useState(false);
  const [form] = Form.useForm<ExportFilters>();
  const cache = useQueryClient();
  const { message } = App.useApp();
  const submit = useMutation({
    mutationFn: async (body: ExportFilters) =>
      (
        await jobExportUsers({
          body,
          headers: { "Idempotency-Key": newIdempotencyKey() },
          throwOnError: true,
        })
      ).data.data,
    onSuccess: (job) => {
      message.success(`导出任务已创建，任务 ID：${job.id}`);
      setOpen(false);
      onCreated(job.id);
      return cache.invalidateQueries({ queryKey: ["jobs", "list"] });
    },
    onError: (e) => {
      if (!applyServerFieldErrors(form, e)) message.error(e.message);
    },
  });
  return (
    <>
      <Button type="primary" onClick={() => setOpen(true)}>
        导出用户 CSV
      </Button>
      <FormModal<ExportFilters>
        title="导出用户 CSV"
        open={open}
        form={form}
        onCancel={() => setOpen(false)}
        onFinish={(v) => submit.mutate(v)}
        confirmLoading={submit.isPending}
      >
        <Form.Item
          name="keyword"
          label="用户关键词"
          htmlFor="export-keyword"
          rules={[zodRule(z.string().optional())]}
        >
          <Input id="export-keyword" allowClear />
        </Form.Item>
        <Form.Item
          name="status"
          label="用户状态"
          htmlFor="export-status"
          rules={[zodRule(z.int().min(0).max(2).optional())]}
        >
          <Select
            id="export-status"
            placeholder="全部"
            options={["全部", "启用", "停用"].map((label, value) => ({
              label,
              value,
            }))}
          />
        </Form.Item>
      </FormModal>
    </>
  );
}
function JobDetail({ id, interval }: { id: string; interval: number }) {
  const detail = useQuery({
    queryKey: ["jobs", "detail", id],
    refetchInterval: interval || false,
    queryFn: async ({ signal }) =>
      (await jobGet({ signal, path: { id }, throwOnError: true })).data.data,
  });
  if (detail.isPending) return <Skeleton active />;
  if (detail.error)
    return (
      <StatusView kind="server-error" onRetry={() => void detail.refetch()} />
    );
  const row = detail.data;
  if (!row) return <StatusView kind="empty" />;
  return (
    <Spin spinning={detail.isRefetching}>
      <Descriptions
        column={1}
        items={[
          { label: "任务 ID", children: row.id },
          { label: "类型", children: row.kind },
          { label: "幂等键", children: row.idemKey },
          { label: "状态", children: statusTag(row.status) },
          { label: "尝试次数", children: row.attempts },
          { label: "消息序号", children: row.streamSeq },
          { label: "重放来源", children: row.replayOf ?? "—" },
        ]}
      />
      <Typography.Title level={5}>任务参数</Typography.Title>
      <Typography>
        <pre>{JSON.stringify(row.payload, null, 2)}</pre>
      </Typography>
      <Typography.Title level={5}>执行结果</Typography.Title>
      <Typography>
        <pre>{JSON.stringify(row.result ?? null, null, 2)}</pre>
      </Typography>
      <DownloadButton primary job={row} />
      <Typography.Title level={5}>最近错误</Typography.Title>
      <Typography>
        <pre>{row.lastError || "无"}</pre>
      </Typography>
    </Spin>
  );
}
/** 只有失败或死信任务可创建新的重放任务，最终鉴权由服务端执行。 */
export function ReplayButton({ job }: { job: JobItem }) {
  const cache = useQueryClient();
  const { message } = App.useApp();
  const replay = useMutation({
    mutationFn: async () =>
      (await jobReplay({ path: { id: job.id }, throwOnError: true })).data.data,
    onSuccess: (row) => {
      message.success(`重放任务已创建，任务 ID：${row.id}`);
      return cache.invalidateQueries({ queryKey: ["jobs"] });
    },
    onError: (e) => {
      message.error(e.message);
    },
  });
  const disabled =
    !(job.status === "failed" || job.status === "dead_letter") ||
    replay.isPending;
  return (
    <Permission code="jobs:replay">
      <Popconfirm
        title="确认创建新的重放任务？"
        okText="确认重放"
        disabled={disabled}
        onConfirm={() => {
          if (!disabled) replay.mutate();
        }}
      >
        <Button type="link" loading={replay.isPending} disabled={disabled}>
          重放
        </Button>
      </Popconfirm>
    </Permission>
  );
}
/** 按状态和类型检索异步任务。 */
export function JobsPage() {
  const search = route.useSearch(),
    navigate = route.useNavigate();
  const [id, setId] = useState<string>();
  const [interval, setIntervalMs] = useState(0);
  const list = useQuery({
    refetchInterval: interval || false,
    queryKey: ["jobs", "list", search],
    queryFn: async ({ signal }) =>
      (await jobList({ signal, query: search, throwOnError: true })).data.data,
  });
  return (
    <>
      <DataTableCard<JobItem>
        title="异步任务"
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
              <TextFilter name="kind" label="任务类型" />
              <Form.Item name="status" label="状态">
                <Select
                  allowClear
                  placeholder="全部状态"
                  options={Object.entries(states).map(([value, [label]]) => ({
                    value,
                    label,
                  }))}
                />
              </Form.Item>
            </Filters>
            <Space>
              自动刷新
              <Select
                aria-label="自动刷新"
                value={interval}
                onChange={setIntervalMs}
                options={[0, 3, 10].map((s) => ({
                  label: s ? `${s} 秒` : "关闭",
                  value: s * 1000,
                }))}
              />
            </Space>
            <Permission code="jobs:export">
              <ExportUsers onCreated={setId} />
            </Permission>
            <Button
              onClick={() => void list.refetch()}
              loading={list.isFetching}
            >
              刷新
            </Button>
          </>
        }
        columns={[
          { title: "任务 ID", dataIndex: "id" },
          { title: "类型", dataIndex: "kind" },
          { title: "状态", render: (_, row) => statusTag(row.status) },
          { title: "尝试次数", dataIndex: "attempts" },
          { title: "更新时间", dataIndex: "updatedAt" },
          {
            title: "操作",
            render: (_, row) => (
              <Space>
                <Button type="link" onClick={() => setId(row.id)}>
                  详情
                </Button>
                <DownloadButton job={row} />
                <ReplayButton job={row} />
              </Space>
            ),
          },
        ]}
      />
      <Drawer
        title="任务详情"
        open={!!id}
        onClose={() => setId(undefined)}
        size="large"
      >
        {id && <JobDetail id={id} interval={interval} />}
      </Drawer>
    </>
  );
}
