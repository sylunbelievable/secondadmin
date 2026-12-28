import { createFileRoute } from "@tanstack/react-router";
import { z } from "zod";
import { requireWorkspace } from "@/features/auth/workspace";
import { listSearch } from "@/features/dashboard/catalog";
import { decimalId } from "@/features/logs/ops";
import { UsersPage } from "@/features/users/UsersPage";
/** 工作区页面路由。 */
export const Route = createFileRoute("/_app/system/users")({
  beforeLoad: requireWorkspace("tenant"),
  validateSearch: listSearch.extend({
    deptId: decimalId.optional().catch(undefined),
    includeSubDepts: z.boolean().catch(true).default(true),
  }),
  component: UsersPage,
});
