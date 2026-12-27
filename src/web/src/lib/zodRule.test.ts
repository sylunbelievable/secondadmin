import { expect, it, vi } from "vitest";
import { z } from "zod";
import { ApiError } from "@/api/client";
import { applyServerFieldErrors, zodRule } from "./zodRule";

it("校验成功时通过，失败时返回首条中文提示", async () => {
  const rule = zodRule(z.string().min(2, "请输入姓名"));
  await expect(rule.validator(rule, "用户")).resolves.toBeUndefined();
  await expect(rule.validator(rule, "")).rejects.toThrow("请输入姓名");
  await expect(rule.validator(rule, 42)).rejects.toThrow(/[\u4e00-\u9fff]/);
});
it("回填嵌套字段", () => {
  const setFields = vi.fn();
  expect(
    applyServerFieldErrors(
      { setFields },
      new ApiError(400, "INVALID", "无效", undefined, { "user.name": "重复" }),
    ),
  ).toBe(true);
  expect(setFields).toHaveBeenCalledWith([
    { name: ["user", "name"], errors: ["重复"] },
  ]);
});
