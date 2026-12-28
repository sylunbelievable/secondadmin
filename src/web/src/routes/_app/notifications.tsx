import { createFileRoute } from "@tanstack/react-router";
import { z } from "zod";
import { requireWorkspace } from "@/features/auth/workspace";
import { listSearch } from "@/features/dashboard/catalog";
import { NotificationsPage } from "@/features/notifications/NotificationsPage";
/** 消息筛选可通过网址分享。 */
export const Route = createFileRoute("/_app/notifications")({
  beforeLoad: requireWorkspace("tenant"),
  validateSearch: listSearch.omit({ status: true }).extend({
    category: z
      .enum(["system", "alert", "todo", "countdown_todo"])
      .optional()
      .catch(undefined),
    priority: z
      .enum(["low", "normal", "high", "urgent"])
      .optional()
      .catch(undefined),
    todoStatus: z
      .enum(["none", "pending", "done", "dismissed"])
      .optional()
      .catch(undefined),
    bizType: z.string().trim().optional().catch(undefined),
    unreadOnly: z.boolean().optional().catch(undefined),
  }),
  component: NotificationsPage,
});
