import { createFileRoute } from "@tanstack/react-router";
import { z } from "zod";
import { FilesPage } from "@/features/files/FilesPage";
import { pagination, textFilter } from "@/features/logs/ops";
export const Route = createFileRoute("/_app/system/files")({
  validateSearch: pagination.extend({
    keyword: textFilter,
    bizCode: textFilter,
    status: z
      .enum(["pending", "ready", "failed", "deleted"])
      .optional()
      .catch(undefined),
  }),
  component: FilesPage,
});
