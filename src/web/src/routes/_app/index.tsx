import { createFileRoute } from "@tanstack/react-router";
import { DashboardPage } from "@/features/dashboard/DashboardPage";

/** 工作区页面路由。 */
export const Route = createFileRoute("/_app/")({ component: DashboardPage });
