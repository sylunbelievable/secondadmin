import { createFileRoute } from "@tanstack/react-router";
import { Card, Flex, Typography } from "antd";
export const Route = createFileRoute("/login")({ component: Login });
function Login() {
  return (
    <Flex align="center" justify="center" className="fullscreen">
      <Card title="SecondAdmin">
        <Typography.Title level={3}>登录管理后台</Typography.Title>
      </Card>
    </Flex>
  );
}
