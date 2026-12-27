import { createFileRoute } from "@tanstack/react-router";
import { requireWorkspace } from "@/features/auth/workspace";
import { MenusPage } from "@/features/menus/MenusPage";

/** 工作区页面路由。 */
export const Route = createFileRoute("/_app/platform/menus")({
  beforeLoad: requireWorkspace("platform"),
  component: MenusPage,
});
