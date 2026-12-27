import { useQuery } from "@tanstack/react-query";
import { getRouteApi } from "@tanstack/react-router";
import {
  Button,
  Form,
  Input,
  Popconfirm,
  Select,
  Skeleton,
  Space,
  Tooltip,
} from "antd";
import { useState } from "react";
import { z } from "zod";
import {
  type RoleRecord,
  roleList,
  type UserCreateData,
  type UserRecord,
  type UserResetData,
  type UserSetRolesData,
  userCreate,
  userList,
  userPatch,
  userRemove,
  userReset,
  userSetRoles,
} from "@/api/generated";
import { identityOptions } from "@/api/session";
import { DataTableCard } from "@/components/pro/DataTableCard";
import { FormModal } from "@/components/pro/FormModal";
import { StatusView } from "@/components/status/StatusView";
import { passwordRule } from "@/features/auth/password";
import {
  Filters,
  recordPath,
  requiredText,
  StatusField,
  statusColumn,
  useSave,
} from "@/features/dashboard/catalog";
import { zodRule } from "@/lib/zodRule";
import { useAppStore } from "@/store/appStore";

const defaults = { status: 1 };
const route = getRouteApi("/_app/system/users");
function RolePicker({ user, close }: { user: UserRecord; close: () => void }) {
  const roles = useQuery({
    queryKey: ["roles", "options"],
    queryFn: async ({ signal }) => {
      const result: RoleRecord[] = [];
      for (let page = 1; ; page++) {
        const { items, total } = (
          await roleList({
            query: { page, pageSize: 200 },
            signal,
            throwOnError: true,
          })
        ).data.data;
        result.push(...items);
        if (!items.length || result.length >= total) return result;
      }
    },
  });
  const save = useSave(
    "users",
    (body: UserSetRolesData["body"]) =>
      userSetRoles({ path: recordPath(user.id), body, throwOnError: true }),
    close,
  );
  return (
    <FormModal<UserSetRolesData["body"]>
      title={`分配角色 · ${user.username}`}
      open
      initialValues={user}
      confirmLoading={save.isPending || roles.isFetching}
      onCancel={close}
      onFinish={(v) => {
        if (roles.isSuccess) save.mutate(v);
      }}
    >
      {roles.isPending ? (
        <Skeleton active />
      ) : roles.error ? (
        <StatusView kind="server-error" onRetry={() => void roles.refetch()} />
      ) : (
        <Form.Item
          name="roleIds"
          label="角色"
          rules={[zodRule(z.array(z.string()))]}
        >
          <Select
            mode="multiple"
            allowClear
            showSearch={{ optionFilterProp: "label" }}
            options={roles.data.map((r) => ({
              value: r.id,
              label: r.status === 1 ? r.name : `${r.name}（停用）`,
            }))}
          />
        </Form.Item>
      )}
    </FormModal>
  );
}
/** 租户用户维护和密码重置。 */
export function UsersPage() {
  const search = route.useSearch();
  const navigate = route.useNavigate();
  const change = (next: typeof search) => void navigate({ search: next });
  const [edit, setEdit] = useState<UserRecord | null>();
  const [target, setTarget] = useState<UserRecord>();
  const [roles, setRoles] = useState<UserRecord>();
  const mode = useAppStore((s) => s.workspaceMode);
  const identity = useQuery(identityOptions(mode));
  const proxy =
    useAppStore((s) => !!s.impersonationToken) ||
    identity.data?.principal.isImpersonation;
  const list = useQuery({
    queryKey: ["users", search],
    queryFn: async ({ signal }) =>
      (await userList({ query: search, signal, throwOnError: true })).data.data,
  });
  const save = useSave(
    "users",
    async ({
      displayName,
      email,
      phone,
      status,
      username,
      password,
    }: UserCreateData["body"]) => {
      const fields = { displayName, email, phone, status };
      return edit
        ? userPatch({
            path: recordPath(edit.id),
            body: fields,
            throwOnError: true,
          })
        : userCreate({
            body: { ...fields, username, password },
            throwOnError: true,
          });
    },
    () => setEdit(undefined),
  );
  const remove = useSave("users", (id: string) =>
    userRemove({ path: recordPath(id), throwOnError: true }),
  );
  const reset = useSave(
    "users",
    async (body: UserResetData["body"]) => {
      if (!target || proxy) throw new Error("禁止重置密码");
      return userReset({
        path: recordPath(target.id),
        body,
        throwOnError: true,
      });
    },
    () => setTarget(undefined),
  );
  return (
    <>
      <DataTableCard<UserRecord>
        title="用户管理"
        rowKey="id"
        toolbar={
          <Filters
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
          { title: "用户名", dataIndex: "username" },
          { title: "用户 ID", dataIndex: "id" },
          { title: "显示名称", dataIndex: "displayName" },
          { title: "邮箱", dataIndex: "email" },
          { title: "电话", dataIndex: "phone" },
          statusColumn,
          {
            title: "操作",
            render: (_, user) => (
              <Space>
                <Button onClick={() => setEdit(user)}>编辑</Button>
                <Button onClick={() => setRoles(user)}>分配角色</Button>
                <Tooltip title={proxy ? "代理期间不能重置密码" : undefined}>
                  <span>
                    <Button disabled={proxy} onClick={() => setTarget(user)}>
                      重置密码
                    </Button>
                  </span>
                </Tooltip>
                <Popconfirm
                  title={`删除用户 ${user.username}？`}
                  onConfirm={() => remove.mutate(user.id)}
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
      {roles && <RolePicker user={roles} close={() => setRoles(undefined)} />}
      {target && !proxy && (
        <FormModal<UserResetData["body"]>
          title={`重置密码 · ${target.username}`}
          open
          onCancel={() => setTarget(undefined)}
          onFinish={reset.mutate}
          confirmLoading={reset.isPending}
        >
          <Form.Item name="password" label="新密码" rules={[passwordRule]}>
            <Input.Password autoComplete="new-password" />
          </Form.Item>
        </FormModal>
      )}
      {edit !== undefined && (
        <FormModal<UserCreateData["body"]>
          title={edit ? "编辑用户" : "新建用户"}
          open
          initialValues={edit ?? defaults}
          onCancel={() => setEdit(undefined)}
          onFinish={save.mutate}
          confirmLoading={save.isPending}
        >
          <Form.Item label="用户名" name="username" rules={[requiredText]}>
            <Input disabled={!!edit} />
          </Form.Item>
          {!edit && (
            <Form.Item label="初始密码" name="password" rules={[passwordRule]}>
              <Input.Password autoComplete="new-password" />
            </Form.Item>
          )}
          <Form.Item label="显示名称" name="displayName">
            <Input />
          </Form.Item>
          <Form.Item
            label="邮箱"
            name="email"
            rules={[zodRule(z.union([z.email(), z.literal("")]).optional())]}
          >
            <Input />
          </Form.Item>
          <Form.Item label="电话" name="phone">
            <Input />
          </Form.Item>
          <StatusField />
        </FormModal>
      )}
    </>
  );
}
