import "antd/dist/reset.css";
import "./styles.css";
import { QueryClientProvider } from "@tanstack/react-query";
import { RouterProvider } from "@tanstack/react-router";
import { App, ConfigProvider, theme } from "antd";
import zhCN from "antd/locale/zh_CN";
import "dayjs/locale/zh-cn";
import { StrictMode, useSyncExternalStore } from "react";
import { createRoot } from "react-dom/client";
import { queryClient } from "./lib/queryClient";
import { router } from "./router";
import { resolvedTheme, subscribeTheme } from "./store/themeStore";

const themes = {
  dark: { algorithm: theme.darkAlgorithm, cssVar: { prefix: "ant" } },
  light: { algorithm: theme.defaultAlgorithm, cssVar: { prefix: "ant" } },
};
function Root() {
  const mode = useSyncExternalStore(subscribeTheme, resolvedTheme);
  return (
    <ConfigProvider locale={zhCN} theme={themes[mode]}>
      <App>
        <QueryClientProvider client={queryClient}>
          <RouterProvider router={router} />
        </QueryClientProvider>
      </App>
    </ConfigProvider>
  );
}
const root = document.getElementById("root");
if (!root) throw new Error("缺少挂载节点");
createRoot(root).render(
  <StrictMode>
    <Root />
  </StrictMode>,
);
