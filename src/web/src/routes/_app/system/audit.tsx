import { createFileRoute } from "@tanstack/react-router";
import { z } from "zod";
import { pagination, textFilter } from "@/features/logs/ops";
import { TenantAuditPage } from "@/features/logs/TenantAuditPage";
export const Route = createFileRoute("/_app/system/audit")({
  validateSearch: pagination.extend({
    tab: z.enum(["login", "operation"]).catch("login"),
    username: textFilter,
    status: z.coerce.number().int().min(1).max(599).optional().catch(undefined),
    method: textFilter,
    requestId: textFilter,
  }),
  component: TenantAuditPage,
});
