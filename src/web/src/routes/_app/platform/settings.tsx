import { createFileRoute } from "@tanstack/react-router";
import { requireWorkspace } from "@/features/auth/workspace";
import { pagination, textFilter } from "@/features/logs/ops";
import { SettingsPage } from "@/features/settings/SettingsPage";
/** 限制工作区并校验列表筛选。 */
export const Route = createFileRoute("/_app/platform/settings")({
  beforeLoad: requireWorkspace("platform"),
  validateSearch: pagination.extend({
    keyword: textFilter,
    groupName: textFilter,
  }),
  component: () => <SettingsPage scope="platform" />,
});
