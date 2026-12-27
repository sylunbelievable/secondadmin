import { createFileRoute } from "@tanstack/react-router";
import { z } from "zod";
import { DictionariesPage } from "@/features/dictionaries/DictionariesPage";
import { decimalId, pagination, textFilter } from "@/features/logs/ops";
export const Route = createFileRoute("/_app/system/dictionaries")({
  validateSearch: pagination.extend({
    keyword: textFilter,
    status: z.coerce.number().int().min(1).max(2).optional().catch(undefined),
    dictId: textFilter.pipe(decimalId.optional()).catch(undefined),
  }),
  component: DictionariesPage,
});
