// @vitest-environment jsdom
import { fireEvent, screen, waitFor } from "@testing-library/react";
import { expect, it, vi } from "vitest";
import * as sdk from "@/api/generated";
import { renderPage } from "../renderPage.testUtils";
import { SettingsPage } from "./SettingsPage";

vi.mock("@tanstack/react-router", () => ({
  getRouteApi: () => ({
    useSearch: () => ({ page: 1, pageSize: 20 }),
    useNavigate: () => vi.fn(),
  }),
}));
vi.mock("@/api/generated", async (original) => {
  const result = (data: unknown = {}) =>
    vi.fn(async () => ({ data: { data } }));
  const rows = {
    total: 1,
    items: [
      {
        id: "12",
        key: "api.token",
        name: "令牌",
        groupName: "general",
        valueType: "string",
        isSecret: true,
        hasValue: true,
        value: "敏感原文",
      },
    ],
  };
  return {
    ...(await original<typeof sdk>()),
    settingList: result(rows),
    platformSettingList: result(rows),
    settingPatch: result(),
    settingRemove: result(),
    settingCreate: result(),
  };
});
const change = (label: string, value: string) =>
  fireEvent.change(screen.getByLabelText(label), { target: { value } });
const submit = () =>
  fireEvent.click(screen.getByRole("button", { name: /确\s*定/ }));
it("只读权限隐藏写入口且不显示密文", async () => {
  renderPage(<SettingsPage scope="tenant" />, ["settings:read"]);
  expect(await screen.findByText("已配置（密文）")).toBeTruthy();
  expect(screen.queryByText("敏感原文")).toBeNull();
  for (const name of ["新建参数", /编\s*辑/, /删\s*除/])
    expect(screen.queryByRole("button", { name })).toBeNull();
});
it("取消密文必须提供新值或明确清空", async () => {
  renderPage(<SettingsPage scope="tenant" />, ["settings:update"]);
  fireEvent.click(await screen.findByRole("button", { name: /编\s*辑/ }));
  expect(screen.queryByDisplayValue("敏感原文")).toBeNull();
  fireEvent.click(await screen.findByLabelText("密文"));
  submit();
  expect(
    await screen.findByText("取消密文时请输入新值或勾选清空"),
  ).toBeTruthy();
  expect(sdk.settingPatch).not.toHaveBeenCalled();
  fireEvent.click(screen.getByLabelText("清空"));
  submit();
  await waitFor(() =>
    expect(sdk.settingPatch).toHaveBeenCalledWith(
      expect.objectContaining({
        path: { id: "12" },
        body: expect.objectContaining({
          clearValue: true,
          isSecret: false,
          value: undefined,
        }),
      }),
    ),
  );
});
it.each([
  ["number", "NaN", "请输入有限数字", "12.3"],
  ["json", "{", "请输入有效的 JSON", '{"x":1}'],
])("新建参数校验 %s", async (type, bad, message, good) => {
  renderPage(<SettingsPage scope="tenant" />, ["settings:create"]);
  fireEvent.click(await screen.findByText("新建参数"));
  change("参数键", "test");
  change("名称", "示例");
  fireEvent.mouseDown(screen.getByLabelText("类型"));
  fireEvent.click(
    await screen.findByText(type, {
      selector: ".ant-select-item-option-content",
    }),
  );
  change("参数值", bad);
  submit();
  expect(await screen.findByText(message)).toBeTruthy();
  expect(sdk.settingCreate).not.toHaveBeenCalled();
  change("参数值", good);
  submit();
  await waitFor(() =>
    expect(sdk.settingCreate).toHaveBeenCalledWith(
      expect.objectContaining({
        body: expect.objectContaining({ valueType: type, value: good }),
      }),
    ),
  );
});
it("确认后删除参数", async () => {
  renderPage(<SettingsPage scope="tenant" />, ["settings:delete"]);
  fireEvent.click(await screen.findByRole("button", { name: /删\s*除/ }));
  fireEvent.click(await screen.findByText("确认删除"));
  await waitFor(() =>
    expect(sdk.settingRemove).toHaveBeenCalledWith({
      path: { id: "12" },
      throwOnError: true,
    }),
  );
});
it("平台管理员使用平台接口", async () => {
  renderPage(<SettingsPage scope="platform" />, [], true);
  expect(await screen.findByText("令牌")).toBeTruthy();
  expect(sdk.platformSettingList).toHaveBeenCalledOnce();
  expect(screen.getByText("新建参数")).toBeTruthy();
});

it("仅修改名称时不回传原密文", async () => {
  renderPage(<SettingsPage scope="tenant" />, ["settings:update"]);
  fireEvent.click(await screen.findByRole("button", { name: /编\s*辑/ }));
  change("名称", "新名称");
  submit();
  await waitFor(() =>
    expect(sdk.settingPatch).toHaveBeenCalledWith(
      expect.objectContaining({
        body: expect.objectContaining({
          name: "新名称",
          isSecret: true,
          value: undefined,
          clearValue: false,
        }),
      }),
    ),
  );
});
