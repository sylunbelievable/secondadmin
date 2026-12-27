import { createFileRoute } from "@tanstack/react-router";
import { decimalId, pagination, textFilter } from "@/features/logs/ops";
import { PlatformAuditPage } from "@/features/logs/PlatformAuditPage";

export const Route = createFileRoute("/_app/platform/audit")({
  validateSearch: pagination.extend({
    action: textFilter,
    targetTenantId: textFilter.pipe(decimalId.optional()).catch(undefined),
  }),
  component: PlatformAuditPage,
});
