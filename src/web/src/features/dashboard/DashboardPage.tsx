import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { Card, Col, Descriptions, Flex, Row, Spin, Statistic } from "antd";
import { identityOptions, systemPingOptions } from "@/api/session";
import { Permission } from "@/components/pro/Permission";
import { StatusView } from "@/components/status/StatusView";
import { useAppStore } from "@/store/appStore";
/** 工作台与个人中心共享布局已验证的身份；单租户模式下自动隐藏租户相关字段。 */
export function AccountSummary() {
  const mode = useAppStore((s) => s.workspaceMode);
  const { data } = useQuery(identityOptions(mode));
  const ping = useQuery({ ...systemPingOptions, retry: false });
  if (!data) return null;
  const { tenant, displayName, principal } = data;
  const singleTenant =
    ping.data?.tenancyMode === "single" && mode !== "platform";
  return (
    <Descriptions
      column={{ xs: 1, sm: 2, lg: 3 }}
      items={[
        {
          key: "name",
          label: "显示名称",
          children: displayName || principal.username,
        },
        { key: "user", label: "用户名", children: principal.username },
        ...(!singleTenant
          ? [
              {
                key: "mode",
                label: "工作区",
                children:
                  mode === "platform"
                    ? "平台控制面"
                    : principal.isImpersonation
                      ? "租户代理"
                      : "租户工作台",
              },
              ...(tenant
                ? [
                    { key: "tenant", label: "租户", children: tenant.name },
                    { key: "code", label: "租户编码", children: tenant.code },
                    {
                      key: "plan",
                      label: "套餐",
                      children: tenant.plan || "未提供",
                    },
                  ]
                : []),
            ]
          : []),
      ]}
    />
  );
}
/** 展示实时服务信息和当前工作区入口。 */
export function DashboardPage() {
  const platform = useAppStore((s) => s.workspaceMode === "platform");
  const ping = useQuery({
    ...systemPingOptions,
    refetchInterval: 60000,
  });
  return (
    <Flex vertical gap="middle">
      <Card title="工作台" extra={<Link to="/profile">个人中心</Link>}>
        <AccountSummary />
      </Card>
      <Card
        title="服务状态"
        loading={ping.isPending}
        extra={ping.isRefetching && <Spin size="small" />}
      >
        {ping.isError ? (
          <StatusView kind="server-error" onRetry={() => void ping.refetch()} />
        ) : ping.data ? (
          <Row gutter={[16, 16]}>
            {[
              ["运行状态", ping.data.status],
              ["服务引擎", ping.data.engine],
              ["部署环境", ping.data.environment],
            ].map(([title, value]) => (
              <Col key={title} xs={24} sm={8}>
                <Statistic title={title} value={value} />
              </Col>
            ))}
          </Row>
        ) : (
          <StatusView kind="empty" />
        )}
      </Card>
      <Row gutter={[16, 16]}>
        {platform ? (
          <>
            <Col flex="auto">
              <Card>
                <Link to="/platform/tenants">租户管理</Link>
              </Card>
            </Col>
            <Col flex="auto">
              <Card>
                <Link to="/platform/menus">菜单管理</Link>
              </Card>
            </Col>
            <Col flex="auto">
              <Card>
                <Link to="/platform/apis">接口管理</Link>
              </Card>
            </Col>
          </>
        ) : (
          <>
            <Permission code="users:read">
              <Col flex="auto">
                <Card>
                  <Link to="/system/users">用户管理</Link>
                </Card>
              </Col>
            </Permission>
            <Permission code="roles:read">
              <Col flex="auto">
                <Card>
                  <Link to="/system/roles">角色权限</Link>
                </Card>
              </Col>
            </Permission>
          </>
        )}
      </Row>
    </Flex>
  );
}
