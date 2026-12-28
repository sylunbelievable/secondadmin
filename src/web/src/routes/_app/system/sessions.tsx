import { createFileRoute } from "@tanstack/react-router";
import { requireWorkspace } from "@/features/auth/workspace";
import { decimalId, pagination, textFilter } from "@/features/logs/ops";
import { SessionsPage } from "@/features/sessions/SessionsPage";
/** 限制工作区并校验列表筛选。 */
export const Route = createFileRoute("/_app/system/sessions")({
  beforeLoad: requireWorkspace("tenant"),
  validateSearch: pagination.extend({
    keyword: textFilter,
    userId: textFilter.pipe(decimalId.optional()).catch(undefined),
  }),
  component: SessionsPage,
});
