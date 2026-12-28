import { createFileRoute } from "@tanstack/react-router";
import { requireWorkspace } from "@/features/auth/workspace";
import { listSearch } from "@/features/dashboard/catalog";
import { DepartmentsPage } from "@/features/departments/DepartmentsPage";
/** 租户部门维护路由。 */
export const Route = createFileRoute("/_app/system/departments")({
  beforeLoad: requireWorkspace("tenant"),
  validateSearch: listSearch,
  component: DepartmentsPage,
});
