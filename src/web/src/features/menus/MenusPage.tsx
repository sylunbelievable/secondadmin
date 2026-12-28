import {
  ControlOutlined,
  FolderOutlined,
  MenuOutlined,
} from "@ant-design/icons";
import { useQuery } from "@tanstack/react-query";
import {
  Button,
  Card,
  Form,
  Input,
  InputNumber,
  Popconfirm,
  Select,
  Space,
  Spin,
  Switch,
  Table,
  Tag,
  TreeSelect,
} from "antd";
import { type ReactNode, useMemo, useRef, useState } from "react";
import {
  type MenuCreateData,
  menuCreate,
  menuList,
  menuPatch,
  menuRemove,
} from "@/api/generated";
import { FormDrawer } from "@/components/pro/FormDrawer";
import { useTableScrollY } from "@/components/pro/useTableScrollY";
import { StatusView } from "@/components/status/StatusView";
import {
  recordPath,
  requiredText,
  StatusField,
  statusColumn,
  useSave,
} from "@/features/dashboard/catalog";
import { type MenuNode, menuTree } from "./tree";

// 菜单类型选项与 Tag 语义色、图标映射，配合文字与图标区分层级类型。
const menuTypeMeta: Record<
  number,
  { label: string; color: string; icon: ReactNode }
> = {
  1: { label: "目录", color: "blue", icon: <FolderOutlined /> },
  2: { label: "菜单", color: "green", icon: <MenuOutlined /> },
  3: { label: "按钮", color: "orange", icon: <ControlOutlined /> },
};
const types = Object.entries(menuTypeMeta).map(([value, meta]) => ({
  label: meta.label,
  value: Number(value),
}));
/** 平台菜单目录，编辑时禁止选择自身或后代。 */
export function MenusPage() {
  const [edit, setEdit] = useState<MenuNode | null>();
  const tableWrapRef = useRef<HTMLDivElement>(null);
  const scrollY = useTableScrollY(tableWrapRef, { hasPagination: false });
  const initial = useMemo(
    () =>
      edit
        ? { ...edit, parentId: edit.parentId ?? undefined }
        : { type: 2, visible: true, sort: 0, status: 1 },
    [edit],
  );
  const list = useQuery({
    queryKey: ["platformMenus"],
    queryFn: async ({ signal }) =>
      (await menuList({ signal, throwOnError: true })).data.data,
  });
  const save = useSave(
    "platformMenus",
    async (body: MenuCreateData["body"]) => {
      if (!edit) return menuCreate({ body, throwOnError: true });
      if (edit.parentId && !body.parentId) {
        // @ts-expect-error 服务端要求显式空值才能移到根级，生成类型遗漏了空值
        body.parentId = null;
      }
      return menuPatch({ path: recordPath(edit.id), body, throwOnError: true });
    },
    () => setEdit(undefined),
  );
  const remove = useSave(
    "platformMenus",
    (id: string) => menuRemove({ path: recordPath(id), throwOnError: true }),
    undefined,
    "菜单仍有子菜单或授权关联，请解除关联后再删除",
  );
  return (
    <Card
      title="菜单管理"
      extra={
        <Space>
          {list.isRefetching && <Spin size="small" />}
          <Button type="primary" onClick={() => setEdit(null)}>
            新建菜单
          </Button>
        </Space>
      }
    >
      {list.error ? (
        <StatusView kind="server-error" onRetry={() => void list.refetch()} />
      ) : (
        <div ref={tableWrapRef}>
          <Table<MenuNode>
            rowKey="id"
            pagination={false}
            loading={list.isPending}
            scroll={{ x: "max-content", y: scrollY }}
            dataSource={menuTree(list.data ?? [])}
            columns={[
              { title: "名称", dataIndex: "name" },
              { title: "编码", dataIndex: "code" },
              {
                title: "类型",
                render: (_, m) => {
                  const meta = menuTypeMeta[m.type];
                  return meta ? (
                    <Tag icon={meta.icon} color={meta.color}>
                      {meta.label}
                    </Tag>
                  ) : (
                    <Tag>{m.type}</Tag>
                  );
                },
              },
              { title: "路径", dataIndex: "path" },
              { title: "排序", dataIndex: "sort" },
              {
                title: "可见性",
                render: (_, m) => (m.visible ? "显示" : "隐藏"),
              },
              statusColumn,
              {
                title: "操作",
                render: (_, m) => (
                  <Space>
                    <Button onClick={() => setEdit(m)}>编辑</Button>
                    <Popconfirm
                      title={`删除菜单 ${m.name}？`}
                      onConfirm={() => remove.mutate(m.id)}
                    >
                      <Button danger disabled={remove.isPending}>
                        删除
                      </Button>
                    </Popconfirm>
                  </Space>
                ),
              },
            ]}
          />
        </div>
      )}
      {edit !== undefined && (
        <FormDrawer<MenuCreateData["body"]>
          title={edit ? "编辑菜单" : "新建菜单"}
          open
          initialValues={initial}
          onCancel={() => setEdit(undefined)}
          onFinish={save.mutate}
          confirmLoading={save.isPending}
        >
          <Form.Item name="parentId" label="父菜单">
            <TreeSelect
              allowClear
              placeholder="根级"
              treeData={menuTree(list.data ?? [], edit?.id)}
              fieldNames={{ label: "name", value: "id" }}
            />
          </Form.Item>
          <Form.Item name="code" label="编码" rules={[requiredText]}>
            <Input />
          </Form.Item>
          <Form.Item name="name" label="名称" rules={[requiredText]}>
            <Input />
          </Form.Item>
          <Form.Item name="type" label="类型">
            <Select options={types} />
          </Form.Item>
          {[
            ["path", "路径"],
            ["component", "组件"],
            ["icon", "图标"],
            ["permission", "权限标识"],
          ].map(([name, label]) => (
            <Form.Item key={name} name={name} label={label}>
              <Input />
            </Form.Item>
          ))}
          <Form.Item name="sort" label="排序">
            <InputNumber precision={0} />
          </Form.Item>
          <Form.Item name="visible" label="显示" valuePropName="checked">
            <Switch />
          </Form.Item>
          <StatusField />
        </FormDrawer>
      )}
    </Card>
  );
}
