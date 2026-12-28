import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { getRouteApi } from "@tanstack/react-router";
import {
  App,
  Button,
  Drawer,
  Form,
  Input,
  InputNumber,
  Popconfirm,
  Select,
  Space,
  Spin,
  Table,
  Tag,
} from "antd";
import { useRef, useState } from "react";
import { z } from "zod";
import { ApiError } from "@/api/client";
import {
  type DictionaryCreateData,
  type DictionaryCreateItemData,
  type DictionaryRecord,
  dictionaryCreate,
  dictionaryCreateItem,
  dictionaryItems,
  dictionaryList,
  dictionaryPatch,
  dictionaryPatchItem,
  dictionaryRemove,
  dictionaryRemoveItem,
  type ItemRecord,
} from "@/api/generated";
import { DataTableCard } from "@/components/pro/DataTableCard";
import { FormModal } from "@/components/pro/FormModal";
import { Permission } from "@/components/pro/Permission";
import { useTableScrollY } from "@/components/pro/useTableScrollY";
import { StatusView } from "@/components/status/StatusView";
import { codeRule } from "@/features/dashboard/catalog";
import { applyServerFieldErrors, zodRule } from "@/lib/zodRule";
import { Filters, sdkId, TextFilter } from "../logs/ops";

const route = getRouteApi("/_app/system/dictionaries");
const options = [
  { label: "启用", value: 1 },
  { label: "停用", value: 2 },
];
const initial = { status: 1, sort: 0 };
const required = [zodRule(z.string().trim().min(1, "不能为空"))];
const statusColumn = {
  title: "状态",
  dataIndex: "status",
  render: (s: number) => (
    <Tag color={s === 1 ? "success" : "default"}>
      {s === 1 ? "启用" : "停用"}
    </Tag>
  ),
};
type Values = DictionaryCreateData["body"] & DictionaryCreateItemData["body"];
function Editor({
  parent,
  row,
  close,
}: {
  parent?: string;
  row?: DictionaryRecord | ItemRecord;
  close: () => void;
}) {
  const [form] = Form.useForm<Values>();
  const { message } = App.useApp();
  const cache = useQueryClient();
  const save = useMutation({
    mutationFn: async (body: Values) => {
      if (parent) {
        const id = sdkId(parent);
        if (row)
          await dictionaryPatchItem({
            path: { id, itemId: sdkId(row.id) },
            body,
            throwOnError: true,
          });
        else
          await dictionaryCreateItem({
            path: { id },
            body,
            throwOnError: true,
          });
      } else if (row)
        await dictionaryPatch({
          path: { id: sdkId(row.id) },
          body,
          throwOnError: true,
        });
      else await dictionaryCreate({ body, throwOnError: true });
    },
    onSuccess: () => {
      message.success("保存成功");
      close();
      void cache.invalidateQueries({
        queryKey: parent ? ["dictionaryItems", parent] : ["dictionaries"],
      });
    },
    onError: (e) => {
      if (!applyServerFieldErrors(form, e)) message.error(e.message);
    },
  });
  return (
    <FormModal<Values>
      form={form}
      open
      title={(row ? "编辑" : "新增") + (parent ? "字典项" : "字典")}
      initialValues={row ?? initial}
      confirmLoading={save.isPending}
      onCancel={() => {
        if (!save.isPending) close();
      }}
      onFinish={save.mutate}
    >
      <Form.Item
        label={parent ? "标签" : "名称"}
        name={parent ? "label" : "name"}
        required
        rules={required}
      >
        <Input />
      </Form.Item>
      <Form.Item
        label={parent ? "值" : "编码"}
        name={parent ? "value" : "code"}
        required
        rules={parent ? required : [codeRule]}
      >
        <Input />
      </Form.Item>
      {parent && (
        <Form.Item
          label="排序"
          name="sort"
          required
          rules={[zodRule(z.int32())]}
        >
          <InputNumber />
        </Form.Item>
      )}
      <Form.Item
        label="状态"
        name="status"
        required
        rules={[zodRule(z.union([z.literal(1), z.literal(2)]))]}
      >
        <Select options={options} />
      </Form.Item>
      <Form.Item
        label={parent ? "备注" : "描述"}
        name={parent ? "remark" : "description"}
        rules={[zodRule(z.string().optional())]}
      >
        <Input.TextArea />
      </Form.Item>
    </FormModal>
  );
}
function Actions({ row }: { row: DictionaryRecord | ItemRecord }) {
  const [open, setOpen] = useState(false);
  const parent = "dictionaryId" in row ? row.dictionaryId : undefined;
  const { message } = App.useApp();
  const cache = useQueryClient();
  const remove = useMutation({
    mutationFn: async () => {
      if (parent)
        await dictionaryRemoveItem({
          path: { id: sdkId(parent), itemId: sdkId(row.id) },
          throwOnError: true,
        });
      else
        await dictionaryRemove({
          path: { id: sdkId(row.id) },
          throwOnError: true,
        });
    },
    onSuccess: () => {
      message.success("删除成功");
      return cache.invalidateQueries({
        queryKey: parent ? ["dictionaryItems", parent] : ["dictionaries"],
      });
    },
    onError: (e) => {
      message.error(
        !parent && e instanceof ApiError && e.status === 409
          ? "字典仍有关联项，请先删除字典项再重试"
          : e.message,
      );
    },
  });
  return (
    <>
      <Permission code="dictionaries:update">
        <Button type="link" onClick={() => setOpen(true)}>
          编辑
        </Button>
      </Permission>
      <Permission code="dictionaries:delete">
        <Popconfirm
          title={parent ? "确定删除字典项？" : "确定删除字典？"}
          onConfirm={() => remove.mutate()}
        >
          <Button type="link" danger loading={remove.isPending}>
            删除
          </Button>
        </Popconfirm>
      </Permission>
      {open && (
        <Editor parent={parent} row={row} close={() => setOpen(false)} />
      )}
    </>
  );
}
function Items({ id }: { id: string }) {
  const [open, setOpen] = useState(false);
  const tableWrapRef = useRef<HTMLDivElement>(null);
  const scrollY = useTableScrollY(tableWrapRef, {
    hasPagination: false,
    bottomReserve: 32,
  });
  const items = useQuery({
    queryKey: ["dictionaryItems", id],
    queryFn: async ({ signal }) =>
      (
        await dictionaryItems({
          signal,
          path: { id: sdkId(id) },
          throwOnError: true,
        })
      ).data.data,
  });
  if (items.isError)
    return (
      <StatusView kind="server-error" onRetry={() => void items.refetch()} />
    );
  return (
    <>
      <Permission code="dictionaries:create">
        <Button type="primary" onClick={() => setOpen(true)}>
          新增字典项
        </Button>
      </Permission>
      {items.isRefetching && <Spin aria-label="刷新中" />}
      <div ref={tableWrapRef}>
        <Table<ItemRecord>
          rowKey="id"
          loading={items.isPending}
          dataSource={items.data ?? []}
          pagination={false}
          scroll={{ x: "max-content", y: scrollY }}
          locale={{
            emptyText: items.isPending ? null : <StatusView kind="empty" />,
          }}
          columns={[
            { title: "标签", dataIndex: "label" },
            { title: "值", dataIndex: "value" },
            { title: "排序", dataIndex: "sort" },
            statusColumn,
            { title: "备注", dataIndex: "remark" },
            { title: "操作", render: (_, row) => <Actions row={row} /> },
          ]}
        />
      </div>
      {open && <Editor parent={id} close={() => setOpen(false)} />}
    </>
  );
}
/** 字典接口返回全量记录，按路由条件过滤后交给表格分页。 */
export function DictionariesPage() {
  const search = route.useSearch(),
    navigate = route.useNavigate();
  const { dictId, status, keyword } = search;
  const [open, setOpen] = useState(false);
  const list = useQuery({
    queryKey: ["dictionaries"],
    queryFn: async ({ signal }) =>
      (await dictionaryList({ signal, throwOnError: true })).data.data,
  });
  const rows = (list.data ?? []).filter(
    (row) =>
      (!status || status === row.status) &&
      (!keyword ||
        [row.name, row.code].some((v) =>
          v.toLowerCase().includes(keyword.toLowerCase()),
        )),
  );
  return (
    <>
      <DataTableCard<DictionaryRecord>
        title="数据字典"
        search={search}
        rowKey="id"
        dataSource={rows}
        total={rows.length}
        loading={list.isPending}
        error={list.error}
        isRefetching={list.isRefetching}
        onRetry={() => void list.refetch()}
        onSearchChange={(next) => navigate({ search: { ...search, ...next } })}
        toolbar={
          <>
            <Filters
              search={search}
              submit={(v) => navigate({ search: { ...search, ...v, page: 1 } })}
            >
              <TextFilter name="keyword" label="名称或编码" />
              <Form.Item label="状态" name="status">
                <Select allowClear placeholder="全部状态" options={options} />
              </Form.Item>
            </Filters>
            <Permission code="dictionaries:create">
              <Button onClick={() => setOpen(true)}>新增字典</Button>
            </Permission>
          </>
        }
        columns={[
          { title: "名称", dataIndex: "name" },
          { title: "编码", dataIndex: "code" },
          statusColumn,
          { title: "描述", dataIndex: "description" },
          {
            title: "操作",
            render: (_, row) => (
              <Space>
                <Button
                  type="link"
                  onClick={() =>
                    navigate({ search: { ...search, dictId: row.id } })
                  }
                >
                  字典项
                </Button>
                <Actions row={row} />
              </Space>
            ),
          },
        ]}
      />
      {open && <Editor close={() => setOpen(false)} />}
      <Drawer
        title={`字典项 · ${list.data?.find((row) => row.id === dictId)?.name ?? dictId ?? ""}`}
        size="large"
        open={!!dictId}
        onClose={() => navigate({ search: { ...search, dictId: undefined } })}
      >
        {dictId && <Items key={dictId} id={dictId} />}
      </Drawer>
    </>
  );
}
