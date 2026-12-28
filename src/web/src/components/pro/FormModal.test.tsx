// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { Form, Input } from "antd";
import { StrictMode } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { FormDrawer } from "./FormDrawer";
import { FormModal } from "./FormModal";

afterEach(cleanup);

type ApiForm = {
  code: string;
  path: string;
};

describe("FormModal / FormDrawer StrictMode 回显", () => {
  it("React 19 StrictMode 下打开 FormModal 正确回显 initialValues 并支持切换与重置", () => {
    const first: ApiForm = { code: "users.list", path: "/api/v1/users" };
    const second: ApiForm = { code: "roles.list", path: "/api/v1/roles" };
    const onFinish = vi.fn();

    const ui = (props: { open: boolean; initialValues: ApiForm }) => (
      <StrictMode>
        <FormModal<ApiForm>
          title="编辑接口"
          open={props.open}
          initialValues={props.initialValues}
          onCancel={() => undefined}
          onFinish={onFinish}
        >
          <Form.Item label="接口编码" name="code">
            <Input />
          </Form.Item>
          <Form.Item label="路径" name="path">
            <Input />
          </Form.Item>
        </FormModal>
      </StrictMode>
    );

    const { rerender } = render(ui({ open: true, initialValues: first }));

    // 首次挂载（经历 StrictMode 双重 effect + clearOnDestroy）后仍必须回显初始值
    expect((screen.getByLabelText("接口编码") as HTMLInputElement).value).toBe(
      "users.list",
    );
    expect((screen.getByLabelText("路径") as HTMLInputElement).value).toBe(
      "/api/v1/users",
    );

    // 同一记录重渲染时保留用户已修改的草稿
    fireEvent.change(screen.getByLabelText("路径"), {
      target: { value: "/api/v1/users-draft" },
    });
    rerender(ui({ open: true, initialValues: first }));
    expect((screen.getByLabelText("路径") as HTMLInputElement).value).toBe(
      "/api/v1/users-draft",
    );

    // 切换到另一条记录时重置为新记录值
    rerender(ui({ open: true, initialValues: second }));
    expect((screen.getByLabelText("接口编码") as HTMLInputElement).value).toBe(
      "roles.list",
    );
    expect((screen.getByLabelText("路径") as HTMLInputElement).value).toBe(
      "/api/v1/roles",
    );

    // 关闭再打开同一记录时丢弃草稿并重新回显
    fireEvent.change(screen.getByLabelText("路径"), {
      target: { value: "/api/v1/discard-me" },
    });
    rerender(ui({ open: false, initialValues: second }));
    rerender(ui({ open: true, initialValues: second }));
    expect((screen.getByLabelText("路径") as HTMLInputElement).value).toBe(
      "/api/v1/roles",
    );
  });

  it("React 19 StrictMode 下打开 FormDrawer 正确回显 initialValues", () => {
    const initial: ApiForm = { code: "menus.list", path: "/api/v1/menus" };
    render(
      <StrictMode>
        <FormDrawer<ApiForm>
          title="编辑菜单"
          open
          initialValues={initial}
          onCancel={() => undefined}
          onFinish={() => undefined}
        >
          <Form.Item label="接口编码" name="code">
            <Input />
          </Form.Item>
        </FormDrawer>
      </StrictMode>,
    );

    expect((screen.getByLabelText("接口编码") as HTMLInputElement).value).toBe(
      "menus.list",
    );
  });
});
