import { useQuery } from "@tanstack/react-query";
import { getRouteApi } from "@tanstack/react-router";
import { Button, Form, Input, Popconfirm, Space } from "antd";
import { useState } from "react";
import {
  type RoleCreateData,
  type RoleRecord,
  roleCreate,
  roleList,
  rolePatch,
  roleRemove,
} from "@/api/generated";
import { DataTableCard } from "@/components/pro/DataTableCard";
import { FormModal } from "@/components/pro/FormModal";
import { Permission } from "@/components/pro/Permission";
import {
  codeRule,
  Filters,
  recordPath,
  requiredText,
  StatusField,
  statusColumn,
  useSave,
} from "@/features/dashboard/catalog";
import { AssignmentDrawer } from "./AssignmentDrawer";

const defaults = { status: 1 };
const route = getRouteApi("/_app/system/roles");
/** 租户角色和权限管理。 */
export function RolesPage() {
  const search = route.useSearch();
  const { page, pageSize, status, keyword } = search;
  const query = { page, pageSize, status, keyword };
  const navigate = route.useNavigate();
  const change = (next: typeof search) => void navigate({ search: next });
  const [edit, setEdit] = useState<RoleRecord | null>();
  const [assignment, setAssignment] = useState<{
    role: RoleRecord;
    kind: "menus" | "apis";
  }>();
  const list = useQuery({
    queryKey: ["roles", query],
    queryFn: async ({ signal }) =>
      (await roleList({ query, signal, throwOnError: true })).data.data,
  });
  const save = useSave(
    "roles",
    async (body: RoleCreateData["body"]) =>
      edit
        ? rolePatch({ path: recordPath(edit.id), body, throwOnError: true })
        : roleCreate({ body, throwOnError: true }),
    () => setEdit(undefined),
  );
  const remove = useSave("roles", (id: string) =>
    roleRemove({ path: recordPath(id), throwOnError: true }),
  );
  return (
    <>
      <DataTableCard<RoleRecord>
        title="角色权限"
        rowKey="id"
        toolbar={
          <Filters
            createCode="roles:create"
            search={search}
            change={change}
            create={() => setEdit(null)}
          />
        }
        search={search}
        onSearchChange={change}
        total={list.data?.total ?? 0}
        dataSource={list.data?.items}
        loading={list.isPending}
        isRefetching={list.isRefetching}
        error={list.error}
        onRetry={() => void list.refetch()}
        columns={[
          { title: "角色", dataIndex: "name" },
          { title: "编码", dataIndex: "code" },
          { title: "说明", dataIndex: "description" },
          statusColumn,
          {
            title: "操作",
            render: (_, role) => (
              <Space>
                <Permission code="roles:update">
                  <Button onClick={() => setEdit(role)}>编辑</Button>
                </Permission>
                <Permission code="roles:assign">
                  <Button
                    onClick={() => setAssignment({ role, kind: "menus" })}
                  >
                    菜单授权
                  </Button>
                </Permission>
                <Permission code="roles:assign">
                  <Button onClick={() => setAssignment({ role, kind: "apis" })}>
                    接口授权
                  </Button>
                </Permission>
                <Permission code="roles:delete">
                  <Popconfirm
                    title={`删除角色 ${role.name}？`}
                    onConfirm={() => remove.mutate(role.id)}
                  >
                    <Button danger disabled={remove.isPending}>
                      删除
                    </Button>
                  </Popconfirm>
                </Permission>
              </Space>
            ),
          },
        ]}
      />
      {edit !== undefined && (
        <FormModal<RoleCreateData["body"]>
          title={edit ? "编辑角色" : "新建角色"}
          open
          initialValues={edit ?? defaults}
          onCancel={() => setEdit(undefined)}
          onFinish={save.mutate}
          confirmLoading={save.isPending}
        >
          <Form.Item label="角色名称" name="name" rules={[requiredText]}>
            <Input />
          </Form.Item>
          <Form.Item label="编码" name="code" rules={[codeRule]}>
            <Input />
          </Form.Item>
          <Form.Item label="说明" name="description">
            <Input.TextArea />
          </Form.Item>
          <StatusField />
        </FormModal>
      )}
      {assignment && (
        <AssignmentDrawer
          {...assignment}
          close={() => setAssignment(undefined)}
        />
      )}
    </>
  );
}
