import type { UseQueryResult } from "@tanstack/react-query";
import { Button, Form, Input } from "antd";
import type { ReactNode } from "react";
import { z } from "zod";
import { zodRule } from "@/lib/zodRule";
import styles from "./ops.module.css";

/** 运维列表统一限制页大小，非法参数回退到首页。 */
export const pagination = z.object({
  page: z.coerce.number().int().positive().catch(1),
  pageSize: z.coerce.number().int().min(1).max(200).catch(20),
});
export const textFilter = z
  .union([z.string(), z.int()])
  .transform(String)
  .optional()
  .catch(undefined);
export const decimalId = z
  .string()
  .regex(/^[1-9]\d{0,18}$/, "请输入有效的数字编号");
/** 接口按整数声明路径和查询参数，响应中的雪花编号须无损序列化。 */
export function sdkId(raw: string): number {
  const id = decimalId.parse(raw);
  if (Number.isSafeInteger(Number(id))) return Number(id);
  // @ts-expect-error 生成器将长整数声明为数字，保留十进制文本交给路径和查询序列化器。
  return id;
}
/** 复用分页查询的五态与刷新入口。 */
export function pageProps<T extends object>(
  result: UseQueryResult<{ items: T[]; total: number }>,
) {
  return {
    rowKey: "id",
    dataSource: result.data?.items ?? [],
    total: result.data?.total ?? 0,
    loading: result.isPending,
    error: result.error,
    isRefetching: result.isRefetching,
    onRetry: () => void result.refetch(),
  };
}
/** 按路由重建查询草稿，提交时只更新表单内的筛选项。 */
export function Filters<T extends object>({
  search,
  submit,
  children,
}: {
  search: T;
  submit: (values: Partial<T>) => void;
  children: ReactNode;
}) {
  return (
    <Form
      key={JSON.stringify(search)}
      layout="inline"
      className={styles.filters}
      initialValues={search}
      onFinish={submit}
    >
      {children}
      <Form.Item>
        <Button htmlType="submit" type="primary">
          查询
        </Button>
      </Form.Item>
    </Form>
  );
}
/** 清空筛选时从地址中移除对应参数。 */
export function TextFilter({
  name,
  label,
  schema = z.string().optional(),
}: {
  name: string;
  label: string;
  schema?: z.ZodType;
}) {
  return (
    <Form.Item
      label={label}
      name={name}
      normalize={(v: string) => v || undefined}
      rules={[zodRule(schema)]}
    >
      <Input allowClear />
    </Form.Item>
  );
}
