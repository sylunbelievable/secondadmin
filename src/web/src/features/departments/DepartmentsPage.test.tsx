import { expect, it } from "vitest";
import type { Record as Dept } from "@/api/generated";
import { departmentTree } from "./DepartmentsPage";

function node(id: string, parentId: string | null = null): Dept {
  return {
    id,
    parentId,
    name: id,
    code: id,
    ancestors: "",
    createdAt: "",
    updatedAt: "",
    status: 1,
    email: "",
    phone: "",
    leaderName: "",
    leaderUserId: null,
    userCount: 0,
    sort: 0,
  };
}
it("父节点后到时仍禁用整个编辑子树，保留兄弟部门", () => {
  const rows = [node("c", "b"), node("b", "a"), node("a"), node("d", "a")];
  const [root] = departmentTree(rows, "b");
  expect(root.disabled).toBe(false);
  expect(root.children?.map((x) => x.disabled)).toEqual([true, false]);
  expect(root.children?.[0].children?.[0].disabled).toBe(true);
  expect(rows[2]).not.toHaveProperty("children");
});
it("筛选后父节点缺失仍显示命中的部门", () => {
  expect(departmentTree([node("3", "1")])[0].key).toBe("3");
  expect(departmentTree([])).toEqual([]);
});
