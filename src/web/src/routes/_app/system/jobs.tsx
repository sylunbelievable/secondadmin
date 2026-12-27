import { createFileRoute } from "@tanstack/react-router";
import { z } from "zod";
import { JobsPage } from "@/features/jobs/JobsPage";
import { pagination, textFilter } from "@/features/logs/ops";
export const Route = createFileRoute("/_app/system/jobs")({
  validateSearch: pagination.extend({
    keyword: textFilter,
    kind: textFilter,
    status: z
      .enum(["pending", "running", "succeeded", "failed", "dead_letter"])
      .optional()
      .catch(undefined),
  }),
  component: JobsPage,
});
