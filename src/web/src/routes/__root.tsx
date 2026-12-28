import { createRootRoute, Outlet } from "@tanstack/react-router";
import { Flex } from "antd";
import { Devtools } from "@/components/Devtools";
import { StatusView } from "@/components/status/StatusView";
export const Route = createRootRoute({
  notFoundComponent: () => (
    <Flex align="center" justify="center" className="fullscreen">
      <StatusView
        kind="not-found"
        description="请检查访问地址或返回工作台继续操作"
        home
      />
    </Flex>
  ),
  component: () => (
    <>
      <Outlet />
      {import.meta.env.DEV && <Devtools />}
    </>
  ),
});
