import { createFileRoute } from "@tanstack/react-router";
import { requireWorkspace } from "@/features/auth/workspace";
import { listSearch } from "@/features/dashboard/catalog";
import { TenantsPage } from "@/features/tenants/TenantsPage";
/** 工作区页面路由。 */
export const Route = createFileRoute("/_app/platform/tenants")({
  beforeLoad: requireWorkspace("platform"),
  validateSearch: listSearch,
  component: TenantsPage,
});
