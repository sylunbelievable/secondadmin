import { useMutation, useQueryClient } from "@tanstack/react-query";
import { App, Button, Form, Input, Select, Tag } from "antd";
import { z } from "zod";
import { ApiError } from "@/api/client";
import type { RoleDetailData } from "@/api/generated";
import { Permission } from "@/components/pro/Permission";
import { zodRule } from "@/lib/zodRule";

/** 目录列表通用的路由参数。 */
export const listSearch = z.object({
  page: z.coerce.number().int().positive().max(1e9).catch(1).default(1),
  pageSize: z.coerce.number().int().positive().max(100).catch(20).default(20),
  keyword: z.string().trim().catch("").optional(),
  status: z
    .union([z.literal(1), z.literal(2)])
    .optional()
    .catch(undefined),
});
/** 路径契约声明为数字，但序列化必须直接使用十进制字符串以免雪花编号舍入。 */
export function recordPath(id: string): RoleDetailData["path"] {
  if (!/^\d+$/.test(id)) throw new Error("记录编号无效");
  // @ts-expect-error 生成器尚未将路径的长整型标为字符串
  return { id };
}
const statuses = [
  { value: 1, label: "启用" },
  { value: 2, label: "停用" },
];
/** 复用目录状态列。 */
export const statusColumn = {
  title: "状态",
  dataIndex: "status",
  render: (value: number) => (
    <Tag color={value === 1 ? "success" : "default"}>
      {value === 1 ? "启用" : "停用"}
    </Tag>
  ),
};
/** 统一目录状态字段。 */
export function StatusField({ disabled = false }) {
  return (
    <Form.Item
      label="状态"
      name="status"
      rules={[zodRule(z.union([z.literal(1), z.literal(2)]))]}
    >
      <Select disabled={disabled} options={statuses} />
    </Form.Item>
  );
}
/** 目录必填文本。 */
export const requiredText = zodRule(
  z.string({ error: "请填写此项" }).trim().min(1, "请填写此项"),
);
/** 通用编码校验：必填、1-64 字符、禁止空白与控制字符。 */
export const codeRule = zodRule(
  z
    .string({ error: "请填写编码" })
    .trim()
    .min(1, "请填写编码")
    .max(64, "编码最多 64 个字符")
    .refine((v) => !/[\s\p{Cc}]/u.test(v), "编码不能包含空格或控制字符"),
);
/** 可选邮箱校验：留空放行，填写时校验合法邮箱格式。 */
export const optionalEmailRule = zodRule(
  z.union([z.email("请输入合法的邮箱地址"), z.literal("")]).optional(),
);
/** 可选联系电话校验：留空放行，填写时仅允许数字及常见分隔符。 */
export const optionalPhoneRule = zodRule(
  z
    .string()
    .trim()
    .regex(/^$|^[0-9+\-\s()]{5,24}$/, "请输入合法的联系电话")
    .optional(),
);
/** 搜索提交后回到第一页。 */
export function Filters({
  search,
  change,
  create,
  createCode,
}: {
  search: z.output<typeof listSearch>;
  change: (value: z.output<typeof listSearch>) => void;
  create: () => void;
  createCode?: string;
}) {
  const button = (
    <Button type="primary" onClick={create}>
      新建
    </Button>
  );
  return (
    <>
      <Input.Search
        style={{ width: 260, maxWidth: "100%" }}
        enterButton="搜索"
        key={search.keyword}
        aria-label="关键词"
        placeholder="搜索关键词"
        allowClear
        defaultValue={search.keyword}
        onSearch={(keyword) => change({ ...search, keyword, page: 1 })}
      />
      <Select
        style={{ minWidth: 120 }}
        aria-label="状态"
        placeholder="全部状态"
        allowClear
        options={statuses}
        value={search.status}
        onChange={(status) => change({ ...search, status, page: 1 })}
      />
      {createCode ? (
        <Permission code={createCode}>{button}</Permission>
      ) : (
        button
      )}
    </>
  );
}
/** 写入后刷新关联列表，失败保留表单。 */
export function useSave<T>(
  key: string,
  save: (input: T) => Promise<unknown>,
  close?: () => void,
  conflict?: string,
) {
  const client = useQueryClient();
  const { message } = App.useApp();
  return useMutation({
    mutationFn: save,
    onSuccess: () => {
      close?.();
      message.success("操作成功");
      // 角色启停与用户角色变更可能影响当前账户的导航。
      const keys = key === "roles" || key === "users" ? [key, "menus"] : [key];
      return Promise.all(
        keys.map((name) => client.invalidateQueries({ queryKey: [name] })),
      );
    },
    onError: (e) => {
      message.error(
        e instanceof ApiError && e.status === 409 && conflict
          ? conflict
          : e.message,
      );
    },
  });
}
