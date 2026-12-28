import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { getRouteApi } from "@tanstack/react-router";
import {
  Alert,
  App,
  Button,
  Form,
  Input,
  Popconfirm,
  Select,
  Space,
  Steps,
  Tag,
  Upload,
  type UploadFile,
} from "antd";
import { useState } from "react";
import { z } from "zod";
import {
  type FileItem,
  fileDownloadUrl,
  fileList,
  fileRemove,
} from "@/api/generated";
import { DataTableCard } from "@/components/pro/DataTableCard";
import { FormModal } from "@/components/pro/FormModal";
import { Permission } from "@/components/pro/Permission";
import { zodRule } from "@/lib/zodRule";
import { Filters, pageProps, sdkId, TextFilter } from "../logs/ops";
import { directUpload } from "./upload";

const route = getRouteApi("/_app/system/files");
const states: Record<string, [string, string]> = {
  pending: ["待确认", "processing"],
  ready: ["可下载", "success"],
  failed: ["失败", "error"],
  deleted: ["已删除", "default"],
};
const steps = ["初始化", "直传对象存储", "服务端校验确认"];
function UploadModal({ close }: { close: () => void }) {
  const [step, setStep] = useState(-1);
  const { message } = App.useApp();
  const cache = useQueryClient();
  const upload = useMutation({
    mutationFn: ({
      files,
      bizCode,
    }: {
      files: UploadFile[];
      bizCode?: string;
    }) => {
      const file = files[0].originFileObj;
      if (!file) throw new Error("请重新选择文件");
      return directUpload(file, bizCode?.trim(), setStep);
    },
    onSuccess: () => {
      message.success("上传成功");
      close();
    },
    onSettled: () => {
      void cache.invalidateQueries({ queryKey: ["files"] });
    },
  });
  return (
    <FormModal
      title="上传文件"
      open
      confirmLoading={upload.isPending}
      onCancel={() => {
        if (!upload.isPending) close();
      }}
      onFinish={upload.mutate}
    >
      <Form.Item
        label="业务编码"
        name="bizCode"
        rules={[zodRule(z.string().optional())]}
      >
        <Input />
      </Form.Item>
      <Form.Item
        label="文件"
        name="files"
        required
        valuePropName="fileList"
        getValueFromEvent={(event) => event.fileList}
        rules={[
          zodRule(
            z
              .array(z.unknown(), { error: "请选择文件" })
              .length(1, "请选择文件"),
          ),
        ]}
      >
        <Upload maxCount={1} beforeUpload={() => false}>
          <Button>选择文件</Button>
        </Upload>
      </Form.Item>
      <div aria-live="polite">
        <Steps
          size="small"
          orientation="vertical"
          current={step}
          status={upload.isError ? "error" : "process"}
          items={steps.map((title) => ({ title }))}
        />
        {upload.error && (
          <Alert type="error" showIcon title={upload.error.message} />
        )}
      </div>
    </FormModal>
  );
}
/** 租户文件的直传、短时下载和软删除。 */
export function FilesPage() {
  const search = route.useSearch(),
    navigate = route.useNavigate();
  const { message } = App.useApp();
  const cache = useQueryClient();
  const [open, setOpen] = useState(false);
  const list = useQuery({
    queryKey: ["files", search],
    queryFn: async ({ signal }) =>
      (await fileList({ signal, query: search, throwOnError: true })).data.data,
  });
  const remove = useMutation({
    mutationFn: (id: string) =>
      fileRemove({ path: { id: sdkId(id) }, throwOnError: true }),
    onSuccess: () => {
      message.success("文件已删除");
      return cache.invalidateQueries({ queryKey: ["files"] });
    },
    onError: (e) => {
      message.error(e.message);
    },
  });
  const download = useMutation({
    mutationFn: async (id: string) =>
      (await fileDownloadUrl({ path: { id: sdkId(id) }, throwOnError: true }))
        .data.data,
    onSuccess: ({ url }) => {
      window.open(url, "_blank", "noopener,noreferrer");
    },
    onError: (e) => {
      message.error(e.message);
    },
  });
  return (
    <>
      <DataTableCard<FileItem>
        title="文件管理"
        search={search}
        {...pageProps(list)}
        onSearchChange={(next) => navigate({ search: { ...search, ...next } })}
        toolbar={
          <>
            <Filters
              search={search}
              submit={(v) => navigate({ search: { ...search, ...v, page: 1 } })}
            >
              <TextFilter name="keyword" label="文件名" />
              <TextFilter name="bizCode" label="业务编码" />
              <Form.Item label="状态" name="status">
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
            <Permission code="files:upload">
              <Button onClick={() => setOpen(true)}>上传文件</Button>
            </Permission>
          </>
        }
        columns={[
          { title: "文件名", dataIndex: "originalName" },
          { title: "业务编码", dataIndex: "bizCode" },
          { title: "类型", dataIndex: "mimeType" },
          {
            title: "大小（字节）",
            render: (_, r) => r.actualSize || r.expectedSize,
          },
          {
            title: "状态",
            render: (_, r) => (
              <Tag color={states[r.status]?.[1]}>
                {states[r.status]?.[0] ?? r.status}
              </Tag>
            ),
          },
          { title: "创建时间", dataIndex: "createdAt" },
          {
            title: "操作",
            render: (_, r) => (
              <Space>
                <Button
                  type="link"
                  disabled={r.status !== "ready"}
                  loading={download.isPending && download.variables === r.id}
                  onClick={() => download.mutate(r.id)}
                >
                  下载
                </Button>
                <Permission code="files:delete">
                  <Popconfirm
                    title="确定删除此文件？"
                    onConfirm={() => remove.mutate(r.id)}
                  >
                    <Button
                      danger
                      type="link"
                      disabled={remove.isPending || r.status === "deleted"}
                    >
                      删除
                    </Button>
                  </Popconfirm>
                </Permission>
              </Space>
            ),
          },
        ]}
      />
      {open && <UploadModal close={() => setOpen(false)} />}
    </>
  );
}
