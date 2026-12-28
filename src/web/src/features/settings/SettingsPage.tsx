import { useQuery } from "@tanstack/react-query";
import { getRouteApi } from "@tanstack/react-router";
import {
  Button,
  Form,
  Input,
  Popconfirm,
  Select,
  Space,
  Switch,
  Tag,
  Typography,
} from "antd";
import dayjs from "dayjs";
import { useMemo, useState } from "react";
import { z } from "zod";
import {
  platformSettingCreate,
  platformSettingList,
  platformSettingPatch,
  platformSettingRemove,
  type SettingCreateData,
  type SettingItem,
  settingCreate,
  settingList,
  settingPatch,
  settingRemove,
} from "@/api/generated";
import { DataTableCard } from "@/components/pro/DataTableCard";
import { FormDrawer } from "@/components/pro/FormDrawer";
import { Permission } from "@/components/pro/Permission";
import {
  recordPath,
  requiredText,
  useSave,
} from "@/features/dashboard/catalog";
import { Filters, pageProps, TextFilter } from "@/features/logs/ops";
import { zodRule } from "@/lib/zodRule";

const routes = {
  tenant: getRouteApi("/_app/system/settings"),
  platform: getRouteApi("/_app/platform/settings"),
};
type Scope = keyof typeof routes;
type Values = SettingCreateData["body"] & { clearValue?: boolean };
const types = ["string", "number", "boolean", "json"];
const numeric = z
  .string()
  .regex(/^[+-]?(?:\d+\.?\d*|\.\d+)(?:[eE][+-]?\d+)?$/)
  .refine((v) => Number.isFinite(Number(v)));
const json = z.string().refine((v) => {
  try {
    JSON.parse(v);
    return true;
  } catch {
    return false;
  }
});
/** 脱敏字段留空时仅允许保留原类型的密文。 */
function valueRule(
  row: SettingItem | null,
  { valueType, isSecret, clearValue }: Values,
) {
  const mustFill = row?.isSecret
    ? (!isSecret && !(valueType === "string" && clearValue)) ||
      (isSecret && valueType !== row.valueType)
    : valueType !== "string";
  return zodRule(
    z
      .string()
      .optional()
      .superRefine((v, ctx) => {
        if (valueType === "string" && clearValue) return;
        if (!v && row?.isSecret) {
          if (!isSecret)
            ctx.addIssue({
              code: "custom",
              message: "取消密文时请输入新值或勾选清空",
            });
          else if (valueType !== row.valueType)
            ctx.addIssue({ code: "custom", message: "切换类型时请输入新值" });
          return;
        }
        const error =
          valueType === "number" && !numeric.safeParse(v).success
            ? "请输入有限数字"
            : valueType === "json" && !json.safeParse(v).success
              ? "请输入有效的 JSON"
              : valueType === "boolean" && v !== "true" && v !== "false"
                ? "请选择布尔值"
                : null;
        if (error) ctx.addIssue({ code: "custom", message: error });
      }),
    { required: mustFill },
  );
}
function Editor({
  scope,
  row,
  close,
}: {
  scope: Scope;
  row: SettingItem | null;
  close: () => void;
}) {
  const platform = scope === "platform";
  const initial = useMemo<Values>(
    () =>
      row
        ? {
            groupName: row.groupName,
            key: row.key,
            name: row.name,
            description: row.description,
            valueType: row.valueType,
            isSecret: row.isSecret,
            value: row.isSecret ? undefined : row.value,
          }
        : {
            groupName: "general",
            name: "",
            key: "",
            valueType: "string",
            isSecret: false,
          },
    [row],
  );
  const save = useSave(
    "settings",
    async ({ clearValue, ...body }: Values) => {
      if (!row)
        return (platform ? platformSettingCreate : settingCreate)({
          body,
          throwOnError: true,
        });
      const clear = body.valueType === "string" && !!clearValue;
      return (platform ? platformSettingPatch : settingPatch)({
        path: recordPath(row.id),
        body: {
          ...body,
          clearValue: clear,
          value:
            clear || (row.isSecret && !body.value) ? undefined : body.value,
        },
        throwOnError: true,
      });
    },
    close,
  );
  return (
    <FormDrawer<Values>
      open
      title={row ? "编辑参数" : "新建参数"}
      initialValues={initial}
      onCancel={close}
      onFinish={save.mutate}
      confirmLoading={save.isPending}
    >
      <Form.Item
        name="groupName"
        label="分组"
        rules={[
          zodRule(
            z.string().regex(/^[a-z0-9][a-z0-9._-]{0,63}$/, "分组格式无效"),
          ),
        ]}
      >
        <Input />
      </Form.Item>
      <Form.Item
        name="key"
        label="参数键"
        rules={[
          zodRule(
            z.string().regex(/^[a-z0-9][a-z0-9._-]{0,127}$/, "参数键格式无效"),
          ),
        ]}
      >
        <Input />
      </Form.Item>
      <Form.Item name="name" label="名称" rules={[requiredText]}>
        <Input maxLength={128} />
      </Form.Item>
      <Form.Item name="valueType" label="类型" rules={[zodRule(z.enum(types))]}>
        <Select options={types.map((value) => ({ value, label: value }))} />
      </Form.Item>
      <Form.Item name="isSecret" label="密文" valuePropName="checked">
        <Switch />
      </Form.Item>
      <Form.Item noStyle shouldUpdate>
        {(form) => {
          const values: Values = form.getFieldsValue(true);
          const { valueType, isSecret, clearValue } = values;
          const canClear = row?.isSecret && valueType === "string";
          return (
            <>
              {canClear && (
                <Form.Item
                  name="clearValue"
                  label="清空"
                  valuePropName="checked"
                  preserve={false}
                >
                  <Switch />
                </Form.Item>
              )}
              <Form.Item
                name="value"
                label="参数值"
                dependencies={["clearValue", "valueType", "isSecret"]}
                rules={[valueRule(row, values)]}
                extra={
                  row?.isSecret
                    ? canClear
                      ? "留空则保留原密文；勾选清空则清除"
                      : "留空则保留原密文"
                    : undefined
                }
              >
                {valueType === "boolean" ? (
                  <Select
                    allowClear
                    options={[
                      { value: "true", label: "true" },
                      { value: "false", label: "false" },
                    ]}
                  />
                ) : valueType === "number" ? (
                  <Input inputMode="decimal" />
                ) : isSecret && valueType === "string" ? (
                  <Input.Password
                    disabled={!!clearValue}
                    autoComplete="new-password"
                  />
                ) : (
                  <Input.TextArea
                    disabled={!!(canClear && clearValue)}
                    rows={4}
                  />
                )}
              </Form.Item>
            </>
          );
        }}
      </Form.Item>
      <Form.Item name="description" label="说明">
        <Input.TextArea maxLength={500} />
      </Form.Item>
    </FormDrawer>
  );
}
function displayValue(row: SettingItem) {
  if (row.isSecret)
    return row.hasValue ? (
      <Tag color="success">已配置（密文）</Tag>
    ) : (
      <Tag>未配置</Tag>
    );
  if (row.valueType === "boolean") return <Tag>{row.value}</Tag>;
  return (
    <Typography.Text ellipsis style={{ maxWidth: 260 }}>
      {row.value}
    </Typography.Text>
  );
}
/** 平台和租户共用参数维护界面，按工作区隔离缓存。 */
export function SettingsPage({ scope }: { scope: Scope }) {
  const route = routes[scope];
  const search = route.useSearch();
  const navigate = route.useNavigate();
  const change = (next: Partial<typeof search>) =>
    void navigate({ search: { ...search, ...next } });
  const [edit, setEdit] = useState<SettingItem | null>();
  const platform = scope === "platform";
  const list = useQuery({
    queryKey: ["settings", scope, search],
    queryFn: async ({ signal }) =>
      (
        await (platform ? platformSettingList : settingList)({
          query: search,
          signal,
          throwOnError: true,
        })
      ).data.data,
  });
  const remove = useSave("settings", (id: string) =>
    (platform ? platformSettingRemove : settingRemove)({
      path: recordPath(id),
      throwOnError: true,
    }),
  );
  return (
    <>
      <DataTableCard<SettingItem>
        title="系统参数"
        {...pageProps(list)}
        search={search}
        onSearchChange={change}
        toolbar={
          <>
            <Filters search={search} submit={(v) => change({ ...v, page: 1 })}>
              <TextFilter name="groupName" label="分组" />
              <TextFilter name="keyword" label="关键词" />
            </Filters>
            <Permission code="settings:create">
              <Button type="primary" onClick={() => setEdit(null)}>
                新建参数
              </Button>
            </Permission>
          </>
        }
        columns={[
          { title: "分组", render: (_, r) => <Tag>{r.groupName}</Tag> },
          {
            title: "参数键",
            render: (_, r) => <Typography.Text code>{r.key}</Typography.Text>,
          },
          { title: "名称", dataIndex: "name" },
          { title: "类型", render: (_, r) => <Tag>{r.valueType}</Tag> },
          { title: "参数值", render: (_, r) => displayValue(r) },
          {
            title: "更新时间",
            render: (_, r) => dayjs(r.updatedAt).format("YYYY-MM-DD HH:mm:ss"),
          },
          {
            title: "操作",
            render: (_, r) => (
              <Space>
                <Permission code="settings:update">
                  <Button onClick={() => setEdit(r)}>编辑</Button>
                </Permission>
                <Permission code="settings:delete">
                  <Popconfirm
                    title={`确认删除参数 ${r.key}？`}
                    okText="确认删除"
                    onConfirm={() => remove.mutate(r.id)}
                  >
                    <Button disabled={remove.isPending} danger>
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
        <Editor scope={scope} row={edit} close={() => setEdit(undefined)} />
      )}
    </>
  );
}
