import { createRootRoute, Outlet } from "@tanstack/react-router";
import { Devtools } from "@/components/Devtools";
export const Route = createRootRoute({
  component: () => (
    <>
      <Outlet />
      {import.meta.env.DEV && <Devtools />}
    </>
  ),
});
