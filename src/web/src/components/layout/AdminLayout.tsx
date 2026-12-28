import {
  MenuFoldOutlined,
  MenuUnfoldOutlined,
  MoonOutlined,
  SunOutlined,
  UserOutlined,
} from "@ant-design/icons";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  CatchBoundary as ErrorBoundary,
  Outlet,
  useLocation,
  useNavigate,
} from "@tanstack/react-router";
import {
  Alert,
  App,
  Breadcrumb,
  Button,
  Drawer,
  Dropdown,
  Flex,
  Grid,
  Layout,
  Menu,
  type MenuProps,
  Skeleton,
  Spin,
  Tabs,
  Typography,
} from "antd";
import { useEffect, useMemo, useState } from "react";
import {
  authLogout,
  type Identity,
  type MenuRecord,
  platformLogout,
} from "@/api/generated";
import { menuOptions } from "@/api/session";
import {
  isSessionInvalidated,
  publishSessionChange,
  resetWorkspaceSession,
  useAppStore,
} from "@/store/appStore";
import { useThemeStore } from "@/store/themeStore";
import { PermissionContext } from "../pro/Permission";
import { StatusView } from "../status/StatusView";
import styles from "./AdminLayout.module.css";

const platformPages = [
  { key: "/platform/tenants", label: "租户管理" },
  { key: "/platform/menus", label: "菜单管理" },
  { key: "/platform/apis", label: "接口管理" },
  { key: "/platform/cron", label: "定时任务" },
  { key: "/platform/audit", label: "平台审计" },
];
function navigation(platform: boolean, tree: (MenuRecord | null)[] = []) {
  const codes = new Set<string>();
  const titles = new Map([
    ["/", "工作台"],
    ["/profile", "个人中心"],
  ]);
  function build(
    nodes: (MenuRecord | null)[],
  ): NonNullable<MenuProps["items"]> {
    const items: NonNullable<MenuProps["items"]> = [];
    for (const node of nodes) {
      if (!node) continue;
      if (node.code) codes.add(node.code);
      if (node.permission) codes.add(node.permission);
      const children = build(node.children ?? []);
      if (!node.visible) continue;
      if (children.length)
        items.push({ key: `group-${node.id}`, label: node.name, children });
      else if (/^\/(?!\/)/.test(node.path) && node.path !== "/") {
        titles.set(node.path, node.name);
        items.push({ key: node.path, label: node.name });
      }
    }
    return items;
  }
  if (platform)
    for (const item of platformPages) titles.set(item.key, item.label);
  return {
    items: [
      { key: "/", label: "工作台" },
      ...(platform ? platformPages : build(tree)),
    ],
    titles,
    access: { platform, codes },
  };
}

function WorkspaceTabs({ title }: { title: string }) {
  const { pathname, href } = useLocation();
  const navigate = useNavigate();
  const tabs = useAppStore((s) => s.tabs);
  const open = useAppStore((s) => s.openTab);
  useEffect(() => {
    open({ key: pathname, title, href });
  }, [pathname, title, href, open]);
  function close(key: string, action: string) {
    const s = useAppStore.getState();
    if (action === "others") s.closeOtherTabs(key);
    else if (action === "right") s.closeRightTabs(key);
    else if (action === "all") s.closeAllTabs();
    else s.closeTab(key);
    const next = useAppStore.getState();
    const target = next.tabs.find((t) => t.key === next.activeTabKey);
    if (target?.key !== pathname) void navigate({ href: target?.href ?? "/" });
  }
  return (
    <Tabs
      type="editable-card"
      hideAdd
      size="small"
      activeKey={pathname}
      onChange={(key) =>
        void navigate({
          href: tabs.find((tab) => tab.key === key)?.href ?? key,
        })
      }
      onEdit={(key, action) => {
        if (action === "remove") close(String(key), "close");
      }}
      items={tabs.map((tab) => ({
        key: tab.key,
        label: (
          <Dropdown
            trigger={["contextMenu"]}
            menu={{
              items: [
                { key: "others", label: "关闭其他" },
                { key: "right", label: "关闭右侧" },
                { key: "all", label: "关闭全部" },
              ],
              onClick: ({ key }) => close(tab.key, key),
            }}
          >
            <span>{tab.title}</span>
          </Dropdown>
        ),
      }))}
    />
  );
}

/** 后台导航、身份操作及工作区页面的错误隔离边界。 */
export function AdminLayout({
  identity,
  refreshing,
}: {
  identity: Identity;
  refreshing: boolean;
}) {
  const qc = useQueryClient();
  const navigate = useNavigate();
  const path = useLocation({ select: (l) => l.pathname });
  const mobile = Grid.useBreakpoint().lg === false;
  const [drawerOpen, setDrawerOpen] = useState(false);
  const desktopCollapsed = useAppStore((s) => s.collapsed);
  const collapsed = mobile ? !drawerOpen : desktopCollapsed;
  const setCollapsed = useAppStore((s) => s.setCollapsed);
  const version = useAppStore((s) => s.keepAliveVersion);
  const info = useAppStore((s) => s.impersonationInfo);
  const mode = useAppStore((s) => s.workspaceMode);
  const platform =
    mode === "platform" && identity.principal.isPlatformAdmin && !info;
  const menus = useQuery({ ...menuOptions(), enabled: !platform });
  const { items, titles, access } = useMemo(
    () => navigation(platform, menus.data),
    [platform, menus.data],
  );
  const title = titles.get(path) ?? "当前页面";
  const { message } = App.useApp();
  const setTheme = useThemeStore((s) => s.setMode);
  const dark = useThemeStore((s) => s.resolvedTheme() === "dark");
  const logout = useMutation({
    mutationFn: async () => {
      await (platform ? platformLogout : authLogout)({ throwOnError: true });
    },
    onSuccess: () => {
      resetWorkspaceSession(qc);
      void navigate({ to: "/login", replace: true });
    },
    onError: () => void message.error("退出失败，请重试"),
  });
  const menu = menus.isLoading ? (
    <Skeleton active />
  ) : menus.isError && !platform ? (
    <Button onClick={() => void menus.refetch()}>重试菜单</Button>
  ) : (
    <Menu
      mode="inline"
      items={items}
      selectedKeys={[path]}
      onClick={({ key }) => {
        setDrawerOpen(false);
        void navigate({ to: key });
      }}
    />
  );
  return (
    <Layout className={styles.shell}>
      {mobile ? (
        <Drawer
          title="SecondAdmin"
          placement="left"
          size={260}
          open={drawerOpen}
          onClose={() => setDrawerOpen(false)}
        >
          {menu}
        </Drawer>
      ) : (
        <Layout.Sider
          theme="light"
          width={220}
          collapsedWidth={64}
          collapsed={collapsed}
        >
          <Flex className={styles.brand} justify="center" align="center">
            {collapsed ? "SA" : "SecondAdmin"}
          </Flex>
          {menu}
        </Layout.Sider>
      )}
      <Layout>
        <Layout.Header className={styles.header}>
          <Flex align="center" gap="small">
            <Button
              type="text"
              aria-label={collapsed ? "展开导航" : "收起导航"}
              icon={collapsed ? <MenuUnfoldOutlined /> : <MenuFoldOutlined />}
              onClick={() =>
                mobile ? setDrawerOpen(true) : setCollapsed(!collapsed)
              }
            />
            <Breadcrumb
              className={styles.crumb}
              items={[{ title: platform ? "平台管理" : "租户空间" }, { title }]}
            />
            {(refreshing || menus.isRefetching) && (
              <Spin size="small" aria-label="刷新中" />
            )}
          </Flex>
          <Flex align="center">
            <Button
              type="text"
              aria-label="切换主题"
              icon={dark ? <SunOutlined /> : <MoonOutlined />}
              onClick={() => setTheme(dark ? "light" : "dark")}
            />
            <Dropdown
              menu={{
                items: [
                  { key: "profile", label: "个人中心" },
                  { key: "logout", label: "退出登录", danger: true },
                ],
                onClick: ({ key }) =>
                  key === "logout"
                    ? logout.mutate()
                    : void navigate({ href: "/profile" }),
              }}
            >
              <Button
                type="text"
                loading={logout.isPending}
                icon={<UserOutlined />}
              >
                <Typography.Text ellipsis className={styles.username}>
                  {identity.displayName || identity.principal.username}
                </Typography.Text>
              </Button>
            </Dropdown>
          </Flex>
        </Layout.Header>
        {info && (
          <Alert
            banner
            title={`正在代理 ${info.tenantName} · ${info.username}（${info.reason}）`}
            action={
              <Button
                onClick={() => {
                  const previous = useAppStore.getState().platformIdentity;
                  if (!previous?.sessionId || isSessionInvalidated()) {
                    resetWorkspaceSession(qc);
                    void navigate({ to: "/login", replace: true });
                    return;
                  }
                  publishSessionChange({ ...previous, mode: "platform" });
                  resetWorkspaceSession(qc, "platform");
                  void navigate({ to: "/", replace: true });
                }}
              >
                退出代理
              </Button>
            }
          />
        )}
        <Layout.Content className={styles.content}>
          <WorkspaceTabs title={title} />
          <PermissionContext.Provider value={access}>
            <ErrorBoundary
              key={version}
              getResetKey={() => path}
              errorComponent={({ reset }) => (
                <StatusView kind="server-error" onRetry={reset} />
              )}
            >
              <Outlet />
            </ErrorBoundary>
          </PermissionContext.Provider>
        </Layout.Content>
      </Layout>
    </Layout>
  );
}
