import type { MenuRecord } from "@/api/generated";
/** 菜单表和授权树使用相同的父子关系，缺失父节点时提升至根级。 */
export type MenuNode = Omit<MenuRecord, "children"> & { children?: MenuNode[] };
/** 保持接口的排序，选择父节点时排除正在编辑的子树。 */
export function menuTree(rows: MenuRecord[], exclude?: string) {
  const index = new Map<string, MenuNode>();
  for (const row of rows) index.set(row.id, { ...row, children: undefined });
  const roots: MenuNode[] = [];
  for (const node of index.values()) {
    if (node.id === exclude) continue;
    const parent = node.parentId ? index.get(node.parentId) : undefined;
    if (parent) {
      parent.children ??= [];
      parent.children.push(node);
    } else roots.push(node);
  }
  return roots;
}
