import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { getRouteApi } from "@tanstack/react-router";
import {
  Alert,
  Button,
  DatePicker,
  Divider,
  Form,
  Input,
  InputNumber,
  Select,
  Space,
  Spin,
} from "antd";
import dayjs, { type Dayjs } from "dayjs";
import { useMemo, useState } from "react";
import { z } from "zod";
import {
  type CreateTenantData,
  createTenant,
  listTenants,
  listTenantUsers,
  type PlatformImpersonateData,
  platformImpersonate,
  type Tenant,
  type UpdateTenantData,
  updateTenant,
} from "@/api/generated";
import { DataTableCard } from "@/components/pro/DataTableCard";
import { FormDrawer } from "@/components/pro/FormDrawer";
import { FormModal } from "@/components/pro/FormModal";
import {
  Filters,
  recordPath,
  requiredText,
  StatusField,
  statusColumn,
  useSave,
} from "@/features/dashboard/catalog";
import { zodRule } from "@/lib/zodRule";
import { publishSessionChange, resetWorkspaceSession } from "@/store/appStore";

const route = getRouteApi("/_app/platform/tenants");
const mb = 1024 * 1024;
type Values = Pick<
  CreateTenantData["body"],
  | "name"
  | "code"
  | "plan"
  | "adminUsername"
  | "adminDisplayName"
  | "adminPassword"
> &
  Pick<UpdateTenantData["body"], "status"> & {
    storage: number;
    expiry?: Dayjs | null;
  };
function TenantEditor({
  tenant,
  close,
}: {
  tenant: Tenant | null;
  close: () => void;
}) {
  const initial = useMemo(
    () => ({
      code: tenant?.code,
      name: tenant?.name,
      plan: tenant?.plan ?? "standard",
      status: tenant?.status ?? 1,
      storage: Number(tenant?.quota?.maxStorageBytes ?? 0) / mb,
      expiry: tenant?.expiresAt ? dayjs(tenant.expiresAt) : null,
    }),
    [tenant],
  );
  const save = useSave(
    "tenants",
    async ({
      name,
      code,
      plan,
      status,
      storage,
      expiry,
      adminUsername,
      adminDisplayName,
      adminPassword,
    }: Values) => {
      const maxStorageBytes = Math.round(storage * mb);
      if (!tenant)
        return createTenant({
          body: {
            code,
            name,
            plan,
            quota: { maxStorageBytes },
            ...(adminUsername?.trim() && {
              adminUsername: adminUsername.trim(),
              adminDisplayName,
              adminPassword,
            }),
            expiresAt: expiry?.toISOString(),
          },
          throwOnError: true,
        });
      const path = recordPath(tenant.id);
      const body: UpdateTenantData["body"] = { name, plan, status };
      if (expiry) body.expiresAt = expiry.toISOString();
      else if (tenant.expiresAt) {
        // @ts-expect-error 服务端用显式空值清除到期时间，生成类型遗漏了空值
        body.expiresAt = null;
      }
      // 用量由服务端维护，编辑时只提交变更的上限。
      if (storage !== initial.storage) body.quota = { maxStorageBytes };
      return updateTenant({ path, body, throwOnError: true });
    },
    close,
  );
  return (
    <FormDrawer<Values>
      title={tenant ? "编辑租户" : "新建租户"}
      open
      initialValues={initial}
      onCancel={close}
      onFinish={save.mutate}
      confirmLoading={save.isPending}
    >
      <Form.Item
        label="租户编码"
        name="code"
        normalize={(v: string) => v.toLowerCase()}
        rules={
          tenant
            ? []
            : [
                requiredText,
                zodRule(
                  z
                    .string()
                    .regex(
                      /^[a-z0-9_-]+$/,
                      "仅支持小写字母、数字、下划线和短横线",
                    ),
                ),
              ]
        }
      >
        <Input disabled={!!tenant} />
      </Form.Item>
      <Form.Item label="租户名称" name="name" rules={[requiredText]}>
        <Input />
      </Form.Item>
      <Form.Item label="套餐" name="plan" rules={[requiredText]}>
        <Input />
      </Form.Item>
      <StatusField disabled={!tenant} />
      <Form.Item
        label="存储配额（MB，0 表示不限）"
        name="storage"
        rules={[
          zodRule(
            z
              .number()
              .min(0)
              .max(Number.MAX_SAFE_INTEGER / mb),
          ),
        ]}
      >
        <InputNumber min={0} />
      </Form.Item>
      <Form.Item label="到期时间" name="expiry">
        <DatePicker showTime />
      </Form.Item>
      {!tenant && (
        <>
          <Divider>初始管理员（可选）</Divider>
          <Form.Item
            noStyle
            shouldUpdate={(a, b) =>
              a.adminUsername !== b.adminUsername ||
              a.adminPassword !== b.adminPassword
            }
          >
            {({ getFieldValue }) => {
              const hasUser = Boolean(getFieldValue("adminUsername")?.trim());
              const hasPass = Boolean(getFieldValue("adminPassword"));
              return (
                <>
                  <Form.Item
                    name="adminUsername"
                    label="初始管理员用户名"
                    dependencies={["adminPassword"]}
                    rules={[
                      zodRule(
                        z
                          .string()
                          .optional()
                          .superRefine((raw, ctx) => {
                            const v = raw?.trim() ?? "";
                            if (!v) {
                              if (hasPass)
                                ctx.addIssue({
                                  code: "custom",
                                  message: "请填写初始管理员用户名",
                                });
                              return;
                            }
                            if (/[\s\p{Cc}]/u.test(v))
                              ctx.addIssue({
                                code: "custom",
                                message: "用户名不能包含空格或控制字符",
                              });
                            else if (new TextEncoder().encode(v).length > 128)
                              ctx.addIssue({
                                code: "custom",
                                message: "用户名最多 128 字节",
                              });
                          }),
                        { required: hasPass },
                      ),
                    ]}
                  >
                    <Input autoComplete="off" />
                  </Form.Item>
                  <Form.Item name="adminDisplayName" label="初始管理员显示名">
                    <Input />
                  </Form.Item>
                  <Form.Item
                    name="adminPassword"
                    label="初始管理员密码"
                    dependencies={["adminUsername"]}
                    rules={[
                      zodRule(
                        z
                          .string()
                          .optional()
                          .refine(
                            (v) =>
                              (!v && !hasUser) ||
                              Array.from(v ?? "").length >= 12,
                            "密码至少 12 个字符",
                          )
                          .refine(
                            (v) =>
                              new TextEncoder().encode(v ?? "").length <= 72,
                            "密码最多 72 字节",
                          ),
                        { required: hasUser },
                      ),
                    ]}
                  >
                    <Input.Password autoComplete="new-password" />
                  </Form.Item>
                </>
              );
            }}
          </Form.Item>
        </>
      )}
    </FormDrawer>
  );
}
/** 二次验证完成后原子切换身份，令牌只保存在内存。 */
export function ImpersonationModal({
  tenant,
  close,
}: {
  tenant: Tenant;
  close: () => void;
}) {
  const client = useQueryClient();
  const navigate = route.useNavigate();
  const [keyword, setKeyword] = useState("");
  const users = useQuery({
    queryKey: ["tenants", tenant.id, "users", keyword],
    queryFn: async ({ signal }) =>
      (
        await listTenantUsers({
          path: recordPath(tenant.id),
          query: { keyword, page: 1, pageSize: 50 },
          signal,
          throwOnError: true,
        })
      ).data.data.items,
  });
  const proxy = useMutation({
    mutationFn: (
      input: Omit<PlatformImpersonateData["body"], "targetTenantId">,
    ) =>
      platformImpersonate({
        body: { ...input, targetTenantId: tenant.id },
        throwOnError: true,
      }),
    onSuccess: (
      {
        data: {
          data: { principal, accessToken },
        },
      },
      input,
    ) => {
      resetWorkspaceSession(client, "tenant", {
        token: accessToken,
        info: {
          tenantName: tenant.name,
          username: principal.username,
          reason: principal.impersonationReason ?? input.reason.trim(),
        },
      });
      publishSessionChange({
        sessionId: principal.sessionId,
        tenantId: principal.tenantId,
        mode: "tenant",
      });
      return navigate({ to: "/", replace: true });
    },
  });
  return (
    <FormModal
      title={`代理登录 · ${tenant.name}`}
      open
      onCancel={() => {
        if (!proxy.isPending) close();
      }}
      confirmLoading={proxy.isPending}
      onFinish={proxy.mutate}
    >
      <Form.Item
        name="targetUserId"
        label="目标用户"
        rules={[
          zodRule(z.string().regex(/^[1-9]\d{0,18}$/, "请输入有效的用户编号")),
        ]}
      >
        <Select
          showSearch={{ filterOption: false, onSearch: setKeyword }}
          placeholder="搜索用户名或显示名"
          loading={users.isFetching}
          notFoundContent={
            users.isFetching ? (
              <Spin size="small" />
            ) : users.error ? (
              "加载失败"
            ) : (
              "未找到用户"
            )
          }
          options={users.data?.map((u) => ({
            label: `${u.displayName} (${u.username}) · ${u.id}`,
            value: u.id,
            disabled: u.status !== 1,
          }))}
        />
      </Form.Item>
      {users.error && (
        <Alert
          type="error"
          title="用户加载失败"
          action={<Button onClick={() => void users.refetch()}>重试</Button>}
        />
      )}
      <Form.Item
        name="reason"
        label="代理原因"
        rules={[
          zodRule(
            z
              .string()
              .trim()
              .refine((v) => Array.from(v).length >= 4, "原因至少 4 个字符"),
          ),
        ]}
      >
        <Input.TextArea />
      </Form.Item>
      <Form.Item name="password" label="平台密码" rules={[requiredText]}>
        <Input.Password autoComplete="current-password" />
      </Form.Item>
      {proxy.error && <Alert type="error" title={proxy.error.message} />}
    </FormModal>
  );
}
/** 平台租户管理。 */
export function TenantsPage() {
  const search = route.useSearch();
  const navigate = route.useNavigate();
  const change = (next: typeof search) => void navigate({ search: next });
  const [edit, setEdit] = useState<Tenant | null>();
  const [proxy, setProxy] = useState<Tenant>();
  const list = useQuery({
    queryKey: ["tenants", search],
    queryFn: async ({ signal }) =>
      (await listTenants({ query: search, signal, throwOnError: true })).data
        .data,
  });
  return (
    <>
      <DataTableCard<Tenant>
        title="租户管理"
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
          { title: "租户", dataIndex: "name" },
          { title: "编码", dataIndex: "code" },
          { title: "套餐", dataIndex: "plan" },
          statusColumn,
          {
            title: "到期时间",
            render: (_, t) =>
              t.expiresAt
                ? dayjs(t.expiresAt).format("YYYY-MM-DD HH:mm")
                : "长期有效",
          },
          {
            title: "操作",
            render: (_, t) => (
              <Space>
                <Button onClick={() => setEdit(t)}>编辑</Button>
                <Button disabled={t.status !== 1} onClick={() => setProxy(t)}>
                  代理登录
                </Button>
              </Space>
            ),
          },
        ]}
      />
      {edit !== undefined && (
        <TenantEditor tenant={edit} close={() => setEdit(undefined)} />
      )}
      {proxy && (
        <ImpersonationModal tenant={proxy} close={() => setProxy(undefined)} />
      )}
    </>
  );
}
