import { createFileRoute } from "@tanstack/react-router";
import { ProfilePage } from "@/features/profile/ProfilePage";

/** 工作区页面路由。 */
export const Route = createFileRoute("/_app/profile")({
  component: ProfilePage,
});
