import { createFileRoute } from "@tanstack/react-router";
import { Card } from "antd";
export const Route = createFileRoute("/_app/")({
  component: () => <Card title="工作台">欢迎使用 SecondAdmin</Card>,
});
