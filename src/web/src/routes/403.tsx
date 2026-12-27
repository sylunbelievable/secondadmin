import { createFileRoute } from "@tanstack/react-router";
import { StatusView } from "@/components/status/StatusView";
export const Route = createFileRoute("/403")({
  component: () => <StatusView kind="forbidden" home />,
});
