// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { Button, Form, Input } from "antd";
import { afterEach, expect, it, vi } from "vitest";
import { z } from "zod";
import { ApiError } from "@/api/client";
import { applyServerFieldErrors, zodRule } from "./zodRule";

afterEach(cleanup);

it("校验成功时通过，失败时返回首条中文提示", async () => {
  const rule = zodRule(z.string().min(2, "请输入姓名"));
  expect(rule.required).toBe(true);
  await expect(rule.validator(rule, "用户")).resolves.toBeUndefined();
  await expect(rule.validator(rule, "")).rejects.toThrow("请输入姓名");
  await expect(rule.validator(rule, undefined)).rejects.toThrow("请填写此项");
  await expect(rule.validator(rule, 42)).rejects.toThrow(/[\u4e00-\u9fff]/);
});

it("可选字段不标记 required，自定义必填提示不被覆盖", async () => {
  const optional = zodRule(z.string().optional());
  expect(optional.required).toBeUndefined();
  const custom = zodRule(z.string({ error: "请上传头像" }).min(1));
  expect(custom.required).toBe(true);
  await expect(custom.validator(custom, undefined)).rejects.toThrow(
    "请上传头像",
  );
});

it("在 AntD Form 中渲染必填星号并拦截空提交", async () => {
  const onFinish = vi.fn();
  render(
    <Form onFinish={onFinish}>
      <Form.Item
        label="编码"
        name="code"
        rules={[zodRule(z.string().regex(/^[a-z]+$/, "仅限小写字母"))]}
      >
        <Input />
      </Form.Item>
      <Form.Item
        label="备注"
        name="remark"
        rules={[zodRule(z.string().optional())]}
      >
        <Input />
      </Form.Item>
      <Button htmlType="submit">提交</Button>
    </Form>,
  );
  expect(
    screen
      .getByText("编码")
      .closest("label")
      ?.classList.contains("ant-form-item-required"),
  ).toBe(true);
  expect(
    screen
      .getByText("备注")
      .closest("label")
      ?.classList.contains("ant-form-item-required"),
  ).toBe(false);
  fireEvent.click(screen.getByRole("button", { name: /提\s*交/ }));
  expect(await screen.findByText("请填写此项")).toBeTruthy();
  expect(onFinish).not.toHaveBeenCalled();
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
