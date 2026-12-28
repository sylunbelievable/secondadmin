import {
  queryOptions,
  useMutation,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { getRouteApi } from "@tanstack/react-router";
import {
  App,
  Button,
  Card,
  Flex,
  Form,
  Input,
  InputNumber,
  Popconfirm,
  Select,
  Space,
  Table,
  TreeSelect,
} from "antd";
import { useRef, useState } from "react";
import { z } from "zod";
import {
  type Record as Dept,
  type DeptCreateData,
  deptCreate,
  deptList,
  deptPatch,
  deptRemove,
  roleList,
  userList,
} from "@/api/generated";
import { FormDrawer } from "@/components/pro/FormDrawer";
import { Permission } from "@/components/pro/Permission";
import { useTableScrollY } from "@/components/pro/useTableScrollY";
import { StatusView } from "@/components/status/StatusView";
import {
  codeRule,
  Filters,
  optionalEmailRule,
  optionalPhoneRule,
  recordPath,
  requiredText,
  StatusField,
  statusColumn,
} from "@/features/dashboard/catalog";
import { applyServerFieldErrors, zodRule } from "@/lib/zodRule";

const route = getRouteApi("/_app/system/departments");
type Node = Dept & {
  key: string;
  value: string;
  title: string;
  disabled: boolean;
  children?: Node[];
};
/** 一次建索引，筛选后缺失父节点的部门归入根层。 */
export function departmentTree(items: Dept[], editing?: string) {
  const nodes = new Map<string, Node>(
    items.map((d) => [
      d.id,
      {
        ...d,
        key: d.id,
        value: d.id,
        title: d.name,
        disabled: d.id === editing,
      },
    ]),
  );
  const roots: Node[] = [];
  for (const node of nodes.values()) {
    const parent = node.parentId && nodes.get(node.parentId);
    if (parent) {
      parent.children ??= [];
      parent.children.push(node);
    } else roots.push(node);
  }
  function disable(node: Node) {
    node.disabled = true;
    node.children?.forEach(disable);
  }
  const current = editing && nodes.get(editing);
  if (current) disable(current);
  return roots;
}
/** 下拉选择器始终使用未筛选的完整部门树。 */
export const departments = queryOptions({
  queryKey: ["departments", "all"],
  queryFn: async ({ signal }) =>
    (await deptList({ signal, throwOnError: true })).data.data,
});
/** 分页收集用户或角色，保留原始编号。 */
export function directoryOptions(kind: "users" | "roles") {
  return queryOptions({
    queryKey: [kind, "choices"],
    queryFn: async ({ signal }) => {
      const options: { value: string; label: string }[] = [];
      for (let page = 1; ; page++) {
        const params = {
          signal,
          query: { page, pageSize: 100 },
          throwOnError: true as const,
        };
        const { items, total } =
          kind === "users"
            ? (await userList(params)).data.data
            : (await roleList(params)).data.data;
        for (const item of items)
          options.push({
            value: item.id,
            label:
              "username" in item
                ? `${item.displayName}（${item.username}）`
                : item.name,
          });
        if (!items.length || options.length >= total) return options;
      }
    },
  });
}
type Body = DeptCreateData["body"];
function Editor({
  draft,
  close,
  refresh,
}: {
  draft: Partial<Dept>;
  close: () => void;
  refresh: () => void;
}) {
  const [form] = Form.useForm<Body>();
  const { message } = App.useApp();
  const all = useQuery(departments);
  const users = useQuery(directoryOptions("users"));
  const save = useMutation({
    mutationFn: async (values: Body) => {
      const body = {
        ...values,
        parentId: values.parentId || "",
        leaderUserId: values.leaderUserId || "",
      };
      if (draft.id)
        await deptPatch({
          body,
          path: recordPath(draft.id),
          throwOnError: true,
        });
      else await deptCreate({ body, throwOnError: true });
    },
    onSuccess: () => {
      close();
      refresh();
    },
    onError: (e) => {
      if (!applyServerFieldErrors(form, e)) message.error(e.message);
    },
  });
  return (
    <FormDrawer<Body>
      form={form}
      open
      title={draft.id ? "编辑部门" : draft.parentId ? "新建子部门" : "新建部门"}
      initialValues={draft}
      onCancel={close}
      onFinish={save.mutate}
      confirmLoading={save.isPending || all.isPending || users.isPending}
    >
      {all.error || users.error ? (
        <StatusView
          kind="server-error"
          onRetry={() => {
            void all.refetch();
            void users.refetch();
          }}
        />
      ) : null}
      <Form.Item name="parentId" label="上级部门">
        <TreeSelect
          allowClear
          placeholder="顶级部门"
          loading={all.isFetching}
          treeData={departmentTree(all.data ?? [], draft.id)}
        />
      </Form.Item>
      <Form.Item name="name" label="部门名称" rules={[requiredText]}>
        <Input />
      </Form.Item>
      <Form.Item name="code" label="编码" rules={[codeRule]}>
        <Input />
      </Form.Item>
      <Form.Item name="leaderUserId" label="负责人">
        <Select
          allowClear
          showSearch={{ optionFilterProp: "label" }}
          options={users.data}
          loading={users.isFetching}
        />
      </Form.Item>
      <Form.Item name="phone" label="联系电话" rules={[optionalPhoneRule]}>
        <Input />
      </Form.Item>
      <Form.Item name="email" label="邮箱" rules={[optionalEmailRule]}>
        <Input />
      </Form.Item>
      <Form.Item
        name="sort"
        label="排序"
        rules={[
          zodRule(
            z
              .number({ error: "请输入排序" })
              .int("排序必须为整数")
              .min(0, "排序不能小于 0")
              .optional(),
          ),
        ]}
      >
        <InputNumber min={0} precision={0} />
      </Form.Item>
      <StatusField />
    </FormDrawer>
  );
}
/** 维护层级与负责人，变更后同步刷新用户所属部门。 */
export function DepartmentsPage() {
  const search = route.useSearch(),
    navigate = route.useNavigate();
  const [draft, setDraft] = useState<Partial<Dept>>();
  const tableWrapRef = useRef<HTMLDivElement>(null);
  const scrollY = useTableScrollY(tableWrapRef, { hasPagination: false });
  const qc = useQueryClient();
  const { message } = App.useApp();
  const { keyword, status } = search;
  const list = useQuery({
    queryKey: ["departments", { keyword, status }],
    queryFn: async ({ signal }) =>
      (
        await deptList({
          query: { keyword, status },
          signal,
          throwOnError: true,
        })
      ).data.data,
  });
  function refresh() {
    message.success("操作成功");
    for (const key of ["departments", "users"])
      void qc.invalidateQueries({ queryKey: [key] });
  }
  const remove = useMutation({
    mutationFn: (id: string) =>
      deptRemove({ path: recordPath(id), throwOnError: true }),
    onSuccess: refresh,
    onError: (e) => void message.error(e.message),
  });
  function create(parentId?: string) {
    setDraft({ parentId, status: 1, sort: 0 });
  }
  return (
    <Card title="部门管理">
      <Flex vertical gap="middle">
        <Flex wrap gap="small" align="center">
          <Filters
            createCode="departments:create"
            search={search}
            change={(search) => void navigate({ search })}
            create={() => create()}
          />
        </Flex>
        {list.error ? (
          <StatusView kind="server-error" onRetry={() => void list.refetch()} />
        ) : (
          <div ref={tableWrapRef}>
            <Table<Node>
              key={JSON.stringify(search) + !!list.data}
              rowKey="id"
              pagination={false}
              scroll={{ x: "max-content", y: scrollY }}
              expandable={{ defaultExpandAllRows: true }}
              loading={list.isFetching}
              dataSource={list.data && departmentTree(list.data)}
              columns={[
                { title: "部门名称", dataIndex: "name" },
                { title: "编码", dataIndex: "code" },
                { title: "负责人", dataIndex: "leaderName" },
                { title: "成员数", dataIndex: "userCount" },
                { title: "联系电话", dataIndex: "phone" },
                { title: "排序", dataIndex: "sort" },
                statusColumn,
                {
                  title: "操作",
                  render: (_, row) => (
                    <Space>
                      <Permission code="departments:create">
                        <Button onClick={() => create(row.id)}>
                          新建子部门
                        </Button>
                      </Permission>
                      <Permission code="departments:update">
                        <Button onClick={() => setDraft(row)}>编辑</Button>
                      </Permission>
                      <Permission code="departments:delete">
                        <Popconfirm
                          title={`删除部门 ${row.name}？`}
                          onConfirm={() => remove.mutate(row.id)}
                        >
                          <Button danger disabled={remove.isPending}>
                            删除
                          </Button>
                        </Popconfirm>
                      </Permission>
                    </Space>
                  ),
                },
              ]}
            />
          </div>
        )}
      </Flex>
      {draft && (
        <Editor
          draft={draft}
          close={() => setDraft(undefined)}
          refresh={refresh}
        />
      )}
    </Card>
  );
}
