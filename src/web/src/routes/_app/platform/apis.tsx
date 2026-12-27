import { createFileRoute } from "@tanstack/react-router";
import { z } from "zod";
import { ApisPage } from "@/features/apis/ApisPage";
import { requireWorkspace } from "@/features/auth/workspace";
import { listSearch } from "@/features/dashboard/catalog";
/** 工作区页面路由。 */
export const Route = createFileRoute("/_app/platform/apis")({
  beforeLoad: requireWorkspace("platform"),
  validateSearch: listSearch.extend({
    groupName: z.string().optional().catch(undefined),
  }),
  component: ApisPage,
});
