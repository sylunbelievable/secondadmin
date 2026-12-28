import { useQuery } from "@tanstack/react-query";
import { getRouteApi } from "@tanstack/react-router";
import { Button, Form, Input, Popconfirm, Select, Space } from "antd";
import { useState } from "react";
import { z } from "zod";
import {
  type ApiCreateData,
  type ApiRecord,
  apiCreate,
  apiList,
  apiPatch,
  apiRemove,
} from "@/api/generated";
import { DataTableCard } from "@/components/pro/DataTableCard";
import { FormDrawer } from "@/components/pro/FormDrawer";
import {
  codeRule,
  Filters,
  recordPath,
  requiredText,
  StatusField,
  statusColumn,
  useSave,
} from "@/features/dashboard/catalog";
import { zodRule } from "@/lib/zodRule";

const defaults = { status: 1, method: "GET" };
const route = getRouteApi("/_app/platform/apis");
/** 平台目录接口返回全量匹配项，状态与分页在本地应用。 */
export function ApisPage() {
  const search = route.useSearch();
  const { page, pageSize, keyword, groupName, status } = search;
  const navigate = route.useNavigate();
  const change = (next: typeof search) => void navigate({ search: next });
  const [edit, setEdit] = useState<ApiRecord | null>();
  const list = useQuery({
    queryKey: ["apis", { keyword, groupName }],
    queryFn: async ({ signal }) =>
      (
        await apiList({
          query: { keyword, groupName },
          signal,
          throwOnError: true,
        })
      ).data.data,
  });
  const rows = list.data?.filter((a) => !status || a.status === status) ?? [];
  const save = useSave(
    "apis",
    async (body: ApiCreateData["body"]) =>
      edit
        ? apiPatch({ path: recordPath(edit.id), body, throwOnError: true })
        : apiCreate({ body, throwOnError: true }),
    () => setEdit(undefined),
  );
  const remove = useSave("apis", (id: string) =>
    apiRemove({ path: recordPath(id), throwOnError: true }),
  );
  return (
    <>
      <DataTableCard<ApiRecord>
        title="接口管理"
        rowKey="id"
        toolbar={
          <>
            <Input.Search
              style={{ width: 240, maxWidth: "100%" }}
              enterButton="搜索"
              key={groupName}
              aria-label="接口分组"
              placeholder="按分组精确搜索"
              allowClear
              defaultValue={groupName}
              onSearch={(groupName) =>
                change({ ...search, groupName, page: 1 })
              }
            />
            <Filters
              search={search}
              change={change}
              create={() => setEdit(null)}
            />
          </>
        }
        search={search}
        onSearchChange={change}
        total={rows.length}
        dataSource={rows.slice((page - 1) * pageSize, page * pageSize)}
        loading={list.isPending}
        isRefetching={list.isRefetching}
        error={list.error}
        onRetry={() => void list.refetch()}
        columns={[
          { title: "编码", dataIndex: "code" },
          { title: "分组", dataIndex: "groupName" },
          { title: "方法", dataIndex: "method" },
          { title: "路径", dataIndex: "path" },
          { title: "说明", dataIndex: "description" },
          statusColumn,
          {
            title: "操作",
            render: (_, a) => (
              <Space>
                <Button onClick={() => setEdit(a)}>编辑</Button>
                <Popconfirm
                  title={`删除接口 ${a.code}？`}
                  onConfirm={() => remove.mutate(a.id)}
                >
                  <Button danger disabled={remove.isPending}>
                    删除
                  </Button>
                </Popconfirm>
              </Space>
            ),
          },
        ]}
      />
      {edit !== undefined && (
        <FormDrawer
          title={edit ? "编辑接口" : "新建接口"}
          open
          initialValues={edit ?? defaults}
          onCancel={() => setEdit(undefined)}
          onFinish={save.mutate}
          confirmLoading={save.isPending}
        >
          <Form.Item label="接口编码" name="code" rules={[codeRule]}>
            <Input />
          </Form.Item>
          <Form.Item label="分组" name="groupName">
            <Input />
          </Form.Item>
          <Form.Item label="方法" name="method" rules={[requiredText]}>
            <Select
              options={[
                "GET",
                "POST",
                "PUT",
                "PATCH",
                "DELETE",
                "HEAD",
                "OPTIONS",
              ].map((value) => ({ value }))}
            />
          </Form.Item>
          <Form.Item
            label="路径"
            name="path"
            rules={[
              zodRule(
                z.string().regex(/^\/[^\s?#]*$/, "请输入以 / 开头的路径"),
              ),
            ]}
          >
            <Input />
          </Form.Item>
          <Form.Item label="说明" name="description">
            <Input.TextArea />
          </Form.Item>
          <StatusField />
        </FormDrawer>
      )}
    </>
  );
}
