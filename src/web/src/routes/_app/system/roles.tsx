import { createFileRoute } from "@tanstack/react-router";
import { z } from "zod";
import { requireWorkspace } from "@/features/auth/workspace";
import { listSearch } from "@/features/dashboard/catalog";
import { RolesPage } from "@/features/roles/RolesPage";
/** 工作区页面路由。 */
export const Route = createFileRoute("/_app/system/roles")({
  beforeLoad: requireWorkspace("tenant"),
  validateSearch: listSearch.extend({
    apiKeyword: z.string().optional().catch(undefined),
    apiGroup: z.string().optional().catch(undefined),
  }),
  component: RolesPage,
});
