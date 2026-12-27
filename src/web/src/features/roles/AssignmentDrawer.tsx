import { useQuery, useQueryClient } from "@tanstack/react-query";
import { getRouteApi } from "@tanstack/react-router";
import {
  Checkbox,
  Empty,
  Flex,
  Form,
  Input,
  Select,
  Skeleton,
  Tree,
} from "antd";
import { z } from "zod";
import {
  type ApiRecord,
  apiEnabled,
  menuEnabled,
  type RoleRecord,
  roleApis,
  roleMenus,
  roleSetApis,
  roleSetMenus,
} from "@/api/generated";
import { FormDrawer } from "@/components/pro/FormDrawer";
import { VirtualList } from "@/components/pro/VirtualList";
import { StatusView } from "@/components/status/StatusView";
import { recordPath, useSave } from "@/features/dashboard/catalog";
import { menuTree } from "@/features/menus/tree";
import { zodRule } from "@/lib/zodRule";

const route = getRouteApi("/_app/system/roles");
type Selection = { value?: string[]; onChange?: (ids: string[]) => void };
function ApiSelection({
  items,
  value = [],
  onChange,
}: Selection & { items: ApiRecord[] }) {
  const search = route.useSearch();
  const navigate = route.useNavigate();
  const { apiKeyword, apiGroup } = search;
  const keyword = apiKeyword?.trim().toLowerCase() ?? "";
  const visible = items.filter(
    (a) =>
      (!apiGroup || a.groupName === apiGroup) &&
      [a.code, a.description, a.method, a.path]
        .join(" ")
        .toLowerCase()
        .includes(keyword),
  );
  const groups = Array.from(
    new Set(items.map((a) => a.groupName).filter(Boolean)),
  );
  // 由完整表单值驱动勾选，过滤和虚拟行卸载均不能丢失授权。
  const checked = new Set(value);
  return (
    <Flex vertical gap="small">
      <Input.Search
        enterButton="搜索"
        key={apiKeyword}
        onPressEnter={(event) => event.preventDefault()}
        aria-label="搜索接口"
        placeholder="编码、方法、路径或说明"
        allowClear
        defaultValue={apiKeyword}
        onSearch={(apiKeyword) =>
          void navigate({ search: { ...search, apiKeyword }, replace: true })
        }
      />
      <Select
        aria-label="分组"
        allowClear
        placeholder="全部分组"
        options={groups.map((value) => ({ value }))}
        value={apiGroup}
        onChange={(apiGroup) =>
          void navigate({ search: { ...search, apiGroup }, replace: true })
        }
      />
      <span>已选择 {value.length} 项</span>
      <VirtualList
        label="接口权限"
        items={visible}
        itemKey={(a) => a.id}
        renderItem={(a) => (
          <Checkbox
            checked={checked.has(a.id)}
            onChange={(e) =>
              onChange?.(
                e.target.checked
                  ? [...value, a.id]
                  : value.filter((id) => id !== a.id),
              )
            }
          >
            {a.method} {a.path} · {a.description || a.code}
          </Checkbox>
        )}
      />
    </Flex>
  );
}
type Assignment = {
  role: RoleRecord;
  kind: "menus" | "apis";
  close: () => void;
};
/** 租户只能读取启用目录，绑定接口独立返回完整授权。 */
export function AssignmentDrawer({ role, kind, close }: Assignment) {
  const client = useQueryClient();
  const query = useQuery({
    queryKey: ["bindings", role.id, kind],
    staleTime: 0,
    refetchOnWindowFocus: false,
    queryFn: async ({ signal }) => {
      const options = { signal, throwOnError: true } as const;
      const path = recordPath(role.id);
      if (kind === "apis") {
        const [catalog, bound] = await Promise.all([
          apiEnabled(options),
          roleApis({ ...options, path }),
        ]);
        return {
          kind,
          items: catalog.data.data,
          initial: { ids: bound.data.data.apiIds },
        };
      }
      const [catalog, bound] = await Promise.all([
        menuEnabled(options),
        roleMenus({ ...options, path }),
      ]);
      return {
        kind,
        items: catalog.data.data,
        initial: { ids: bound.data.data.menuIds },
      };
    },
  });
  const save = useSave(
    "bindings",
    async ({ ids }: { ids: string[] }) => {
      const path = recordPath(role.id);
      if (kind === "apis")
        return roleSetApis({ path, body: { apiIds: ids }, throwOnError: true });
      await roleSetMenus({ path, body: { menuIds: ids }, throwOnError: true });
      await client.invalidateQueries({ queryKey: ["menus"] });
    },
    close,
  );
  const { data } = query;
  const available = new Set(data?.items.map((item) => item.id));
  const busy = query.isFetching || save.isPending;
  return (
    <FormDrawer<{ ids: string[] }>
      open
      title={`${role.name} · ${kind === "apis" ? "接口" : "菜单"}授权`}
      onCancel={close}
      initialValues={data?.initial}
      confirmLoading={busy}
      onFinish={(values) => {
        if (data && !query.error && !busy) save.mutate(values);
      }}
    >
      {query.isPending ? (
        <Skeleton active />
      ) : query.error ? (
        <StatusView kind="server-error" onRetry={() => void query.refetch()} />
      ) : (
        data && (
          <>
            <Form.Item
              name="ids"
              label="授权范围"
              rules={[zodRule(z.array(z.string()))]}
              valuePropName={kind === "menus" ? "checkedKeys" : "value"}
              trigger={kind === "menus" ? "onCheck" : "onChange"}
              getValueFromEvent={(v) => (Array.isArray(v) ? v : v.checked)}
            >
              {data.kind === "apis" ? (
                <ApiSelection items={data.items} />
              ) : (
                <Tree
                  checkable
                  checkStrictly
                  defaultExpandAll
                  fieldNames={{ key: "id", title: "name" }}
                  treeData={menuTree(data.items)}
                />
              )}
            </Form.Item>
            {!data.items.length && kind === "menus" && <Empty />}
            {data.initial.ids
              .filter((id) => !available.has(id))
              .map((id) => (
                <Form.Item key={id} noStyle shouldUpdate>
                  {(form) => (
                    <Checkbox
                      checked={form.getFieldValue("ids")?.includes(id)}
                      onChange={(e) => {
                        const ids: string[] = form.getFieldValue("ids");
                        form.setFieldValue(
                          "ids",
                          e.target.checked
                            ? [...ids, id]
                            : ids.filter((v) => v !== id),
                        );
                      }}
                    >
                      已停用 · {id}
                    </Checkbox>
                  )}
                </Form.Item>
              ))}
          </>
        )
      )}
    </FormDrawer>
  );
}
