import { createFileRoute } from "@tanstack/react-router";
import { z } from "zod";
import { LoginPage } from "@/features/auth/LoginPage";

/** 登录页面路由。 */
export const Route = createFileRoute("/login")({
  validateSearch: z.object({
    mode: z.enum(["tenant", "platform"]).catch("tenant").default("tenant"),
  }),
  component: LoginPage,
});
