import { createFileRoute } from "@tanstack/react-router";
import { z } from "zod";
import { CronJobsPage } from "@/features/cron/CronJobsPage";
import { pagination, textFilter } from "@/features/logs/ops";

export const Route = createFileRoute("/_app/platform/cron")({
  validateSearch: pagination.extend({
    keyword: textFilter,
    kind: textFilter,
    enabled: z
      .union([
        z
          .boolean()
          .transform((v) => (v ? ("true" as const) : ("false" as const))),
        z.enum(["true", "false"]),
      ])
      .optional()
      .catch(undefined),
  }),
  component: () => <CronJobsPage scope="platform" />,
});
