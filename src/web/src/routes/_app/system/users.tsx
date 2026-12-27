import { createFileRoute } from "@tanstack/react-router";
import { requireWorkspace } from "@/features/auth/workspace";
import { listSearch } from "@/features/dashboard/catalog";
import { UsersPage } from "@/features/users/UsersPage";
/** 工作区页面路由。 */
export const Route = createFileRoute("/_app/system/users")({
  beforeLoad: requireWorkspace("tenant"),
  validateSearch: listSearch,
  component: UsersPage,
});
