import {
  ApartmentOutlined,
  ApiOutlined,
  AppstoreOutlined,
  AuditOutlined,
  BellOutlined,
  BookOutlined,
  ClockCircleOutlined,
  ControlOutlined,
  DashboardOutlined,
  FileProtectOutlined,
  FolderOpenOutlined,
  LaptopOutlined,
  MenuFoldOutlined,
  MenuOutlined,
  MenuUnfoldOutlined,
  MoonOutlined,
  SafetyOutlined,
  ScheduleOutlined,
  SettingOutlined,
  SunOutlined,
  TeamOutlined,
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
import { menuOptions, systemPingOptions } from "@/api/session";
import {
  internalPath,
  NotificationDrawer,
  PollContext,
  summaryOptions,
} from "@/features/notifications/NotificationDrawer";
import { notificationStream, type StreamMode } from "@/lib/notificationStream";
import {
  isSessionInvalidated,
  publishSessionChange,
  resetWorkspaceSession,
  useAppStore,
} from "@/store/appStore";
import { useThemeStore } from "@/store/themeStore";
import { PermissionContext } from "../pro/Permission";
import { UserAvatar } from "../pro/UserAvatar";
import { StatusView } from "../status/StatusView";
import styles from "./AdminLayout.module.css";

const menuIcons = new Map(
  Object.entries({
    DashboardOutlined,
    SettingOutlined,
    ApartmentOutlined,
    UserOutlined,
    SafetyOutlined,
    BookOutlined,
    FolderOpenOutlined,
    ScheduleOutlined,
    ClockCircleOutlined,
    AuditOutlined,
    ControlOutlined,
    LaptopOutlined,
    BellOutlined,
    TeamOutlined,
    ApiOutlined,
    MenuOutlined,
    FileProtectOutlined,
    AppstoreOutlined,
  }),
);
const platformPages = [
  { key: "/platform/tenants", icon: <ApartmentOutlined />, label: "租户管理" },
  { key: "/platform/menus", icon: <MenuOutlined />, label: "菜单管理" },
  { key: "/platform/apis", icon: <ApiOutlined />, label: "接口管理" },
  { key: "/platform/cron", icon: <ClockCircleOutlined />, label: "定时任务" },
  { key: "/platform/audit", icon: <AuditOutlined />, label: "平台审计" },
  { key: "/platform/settings", label: "系统参数", icon: <ControlOutlined /> },
];
/** 先收集整棵菜单树的权限，再筛选可见导航。 */
export function navigation(
  platform: boolean,
  tree: (MenuRecord | null)[] = [],
) {
  const codes = new Set<string>();
  const titles = new Map([
    ["/", "工作台"],
    ["/system/settings", "系统参数"],
    ["/system/sessions", "在线会话"],
    ["/profile", "个人中心"],
    ["/notifications", "消息中心"],
    ["/system/departments", "部门管理"],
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
      if (!node.visible || node.type === 3 || node.path === "/dashboard")
        continue;
      const Icon = menuIcons.get(node.icon) ?? AppstoreOutlined;
      const icon = <Icon />;
      if (children.length)
        items.push({
          key: `group-${node.id}`,
          label: node.name,
          icon,
          children,
        });
      else if (
        node.type === 2 &&
        internalPath(node.path) &&
        node.path !== "/"
      ) {
        titles.set(node.path, node.name);
        items.push({ key: node.path, label: node.name, icon });
      }
    }
    return items;
  }
  const dynamic = build(tree);
  if (platform)
    for (const item of platformPages) titles.set(item.key, item.label);
  return {
    items: [
      { key: "/", label: "工作台", icon: <DashboardOutlined /> },
      ...(platform ? platformPages : dynamic),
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
      tabBarStyle={{ marginBottom: 0 }}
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
  const ping = useQuery({ ...systemPingOptions, retry: false });
  const singleTenant = ping.data?.tenancyMode === "single";
  const { items, titles, access } = useMemo(
    () => navigation(platform, menus.data),
    [platform, menus.data],
  );
  const title = titles.get(path) ?? "当前页面";
  const { message, notification } = App.useApp();
  const [notificationsOpen, setNotificationsOpen] = useState(false);
  const [streamMode, setStreamMode] = useState<StreamMode>("polling");
  const sessionId = identity.principal.sessionId;
  const impersonating = !!info || identity.principal.isImpersonation;
  useEffect(() => {
    if (platform) return;
    let disconnected = false;
    const stream = notificationStream({
      sessionId,
      impersonating,
      onModeChange: (mode) => {
        setStreamMode(mode);
        // 事件流不重放断线期间的消息，恢复后主动补查。
        if (mode === "stream" && disconnected)
          void qc.invalidateQueries({ queryKey: ["notifications"] });
        disconnected = mode === "polling";
      },
      onEvent: () => void qc.invalidateQueries({ queryKey: ["notifications"] }),
      onUrgentEvent: (event) => {
        const key = event.notificationId ?? event.title;
        notification[event.priority === "urgent" ? "error" : "warning"]({
          key,
          title: event.title || "紧急提醒",
          actions: (
            <Button
              onClick={() => {
                notification.destroy(key);
                void navigate({
                  href: internalPath(event.actionUrl)
                    ? event.actionUrl
                    : "/notifications",
                });
              }}
            >
              去查看
            </Button>
          ),
        });
      },
    });
    return () => stream.stop();
  }, [sessionId, impersonating, platform, qc, notification, navigate]);
  // 断线时每 15 秒轮询；即便 SSE 正常连接，仍保留周期对账，避免待办倒计时（即将超时/已逾期）计数随时间推移陈旧。
  const interval: number | false = streamMode === "polling" ? 15000 : 60000;
  const summaryQuery = useQuery({
    ...summaryOptions,
    enabled: !platform,
    refetchInterval: (query) => {
      if (streamMode === "polling") return 15000;
      const data = query.state.data;
      if (data && (data.pendingTodoCount > 0 || data.dueSoonCount > 0)) {
        return 30000;
      }
      return 60000;
    },
  });
  const summary = platform ? undefined : summaryQuery.data;
  const urgent = summary ? summary.urgentCount + summary.overdueCount : 0;
  const tooltip = summary
    ? `未读 ${summary.unreadCount} · 待办 ${summary.pendingTodoCount} · 紧急/逾期 ${urgent}`
    : summaryQuery.error
      ? "消息刷新失败"
      : "消息中心";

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
          className={styles.sider}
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
              items={[
                {
                  title: platform
                    ? "平台管理"
                    : singleTenant
                      ? "管理后台"
                      : "租户空间",
                },
                { title },
              ]}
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
            {!platform && (
              <Button
                type="text"
                aria-label="打开消息中心"
                title={tooltip}
                danger={urgent > 0}
                icon={<BellOutlined />}
                onClick={() => setNotificationsOpen(true)}
              />
            )}
            <Dropdown
              trigger={["click"]}
              menu={{
                items: [
                  ...(!platform
                    ? [{ key: "notifications", label: "消息中心" }]
                    : []),
                  { key: "profile", label: "个人中心" },
                  { key: "logout", label: "退出登录", danger: true },
                ],
                onClick: ({ key }) =>
                  key === "logout"
                    ? logout.mutate()
                    : key === "notifications"
                      ? setNotificationsOpen(true)
                      : void navigate({ href: "/profile" }),
              }}
            >
              <Button
                type="text"
                loading={logout.isPending}
                title={platform ? "账户菜单" : tooltip}
                aria-label="账户菜单"
                icon={
                  <UserAvatar
                    avatar={identity.avatar}
                    avatarUrl={identity.avatarUrl}
                    fallbackName={
                      identity.displayName || identity.principal.username
                    }
                    badgeCount={summary?.badgeCount}
                    badgeStatus={urgent ? "error" : undefined}
                    badgeTitle={tooltip}
                  />
                }
              >
                <Typography.Text ellipsis className={styles.username}>
                  {identity.displayName || identity.principal.username}
                </Typography.Text>
              </Button>
            </Dropdown>
          </Flex>
        </Layout.Header>
        <div className={styles.tabBar}>
          <WorkspaceTabs title={title} />
        </div>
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
          <PermissionContext.Provider value={access}>
            <ErrorBoundary
              key={version}
              getResetKey={() => path}
              errorComponent={({ reset }) => (
                <StatusView kind="server-error" onRetry={reset} />
              )}
            >
              <PollContext.Provider value={interval}>
                <Outlet />
                {!platform && notificationsOpen && (
                  <NotificationDrawer
                    close={() => setNotificationsOpen(false)}
                  />
                )}
              </PollContext.Provider>
            </ErrorBoundary>
          </PermissionContext.Provider>
        </Layout.Content>
      </Layout>
    </Layout>
  );
}
