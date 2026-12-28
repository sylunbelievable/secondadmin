import type { FormInstance } from "antd";
import type { Rule } from "antd/es/form";
import { z } from "zod";
import { ApiError } from "@/api/client";

/** 将同步或异步校验转换为表单规则，优先展示业务自定义提示，并对必填项自动标记 required 以显示必填红星。 */
export function zodRule(schema: z.ZodType, options?: { required?: boolean }) {
  let required = options?.required;
  if (required === undefined) {
    try {
      required = !schema.safeParse(undefined).success;
    } catch {
      required = false;
    }
  }
  return {
    ...(required ? { required: true } : {}),
    async validator(_rule: unknown, value: unknown) {
      const result = await schema.safeParseAsync(value, {
        error: z.locales.zhCN().localeError,
      });
      if (!result.success) {
        const issue = result.error.issues[0];
        const empty =
          value === undefined ||
          value === null ||
          (typeof value === "string" && value.trim() === "");
        if (
          required &&
          empty &&
          issue?.code === "invalid_type" &&
          issue.message.startsWith("无效输入")
        ) {
          throw new Error("请填写此项");
        }
        throw new Error(issue?.message ?? "输入不正确");
      }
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
