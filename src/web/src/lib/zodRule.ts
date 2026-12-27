import type { FormInstance } from "antd";
import type { Rule } from "antd/es/form";
import { z } from "zod";
import { ApiError } from "@/api/client";

/** 将同步或异步校验转换为表单规则，优先展示业务自定义提示。 */
export function zodRule(schema: z.ZodType) {
  return {
    async validator(_rule: unknown, value: unknown) {
      const result = await schema.safeParseAsync(value, {
        error: z.locales.zhCN().localeError,
      });
      if (!result.success)
        throw new Error(result.error.issues[0]?.message ?? "输入不正确");
    },
  } satisfies Rule;
}
/** 将字段映射或逐项返回的错误写入表单，返回是否存在可展示的字段错误。 */
export function applyServerFieldErrors(
  form: Pick<FormInstance, "setFields">,
  err: unknown,
) {
  if (!(err instanceof ApiError)) return false;
  const details = err.details;
  if (!details || typeof details !== "object") return false;
  const source = "fields" in details ? details.fields : details;
  if (!source || typeof source !== "object") return false;
  const fields: { name: string[]; errors: string[] }[] = [];
  function add(name: unknown, message: unknown) {
    const errors = (Array.isArray(message) ? message : [message]).filter(
      (v): v is string => typeof v === "string",
    );
    if (typeof name === "string" && errors.length)
      fields.push({ name: name.split("."), errors });
  }
  if (Array.isArray(source)) {
    for (const item of source) add(item?.field, item?.message);
  } else
    for (const [name, message] of Object.entries(source)) add(name, message);
  if (fields.length) form.setFields(fields);
  return fields.length > 0;
}
