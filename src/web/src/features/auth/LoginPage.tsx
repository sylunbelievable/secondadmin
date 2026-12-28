import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { getRouteApi } from "@tanstack/react-router";
import { Alert, Button, Card, Flex, Form, Input, Tabs } from "antd";
import { type AuthLoginData, authLogin, platformLogin } from "@/api/generated";
import { systemPingOptions } from "@/api/session";
import { requiredText } from "@/features/dashboard/catalog";
import { publishSessionChange, resetWorkspaceSession } from "@/store/appStore";
import styles from "./LoginPage.module.css";

const route = getRouteApi("/login");
/** 登录成功后切换工作区并清除上次会话；单租户模式下自动隐藏租户编码与平台切换标签。 */
export function LoginPage() {
  const { mode } = route.useSearch();
  const navigate = route.useNavigate();
  const client = useQueryClient();
  const ping = useQuery({ ...systemPingOptions, retry: false });
  const singleTenant = ping.data?.tenancyMode === "single";
  const showPlatformLogin = mode === "platform";
  const showTenantCode = !showPlatformLogin && !singleTenant;
  const login = useMutation({
    mutationFn: (body: AuthLoginData["body"]) =>
      (showPlatformLogin ? platformLogin : authLogin)({
        body: showPlatformLogin
          ? body
          : { ...body, tenantCode: singleTenant ? "" : body.tenantCode },
        throwOnError: true,
      }),
    onSuccess: ({
      data: {
        data: { principal },
      },
    }) => {
      publishSessionChange({
        sessionId: principal.sessionId,
        tenantId: principal.tenantId,
        mode,
      });
      resetWorkspaceSession(client, mode);
      return navigate({ to: "/", replace: true });
    },
  });
  return (
    <Flex align="center" justify="center" className="fullscreen">
      <Card title="SecondAdmin" className={styles.card}>
        {(!singleTenant || showPlatformLogin) && (
          <Tabs
            activeKey={mode}
            items={[
              {
                key: "tenant",
                label: singleTenant ? "管理后台登录" : "租户工作台登录",
                disabled: login.isPending,
              },
              {
                key: "platform",
                label: "平台控制面登录",
                disabled: login.isPending,
              },
            ]}
            onChange={(key) => {
              login.reset();
              void navigate({
                search: { mode: key === "tenant" ? "tenant" : "platform" },
                replace: true,
              });
            }}
          />
        )}
        <Form
          key={`${mode}-${singleTenant ? "single" : "multi"}`}
          layout="vertical"
          disabled={login.isPending}
          onFinish={login.mutate}
        >
          {showTenantCode && (
            <Form.Item
              label="租户编码"
              name="tenantCode"
              rules={[requiredText]}
            >
              <Input autoComplete="organization" />
            </Form.Item>
          )}
          <Form.Item label="用户名" name="username" rules={[requiredText]}>
            <Input autoComplete="username" />
          </Form.Item>
          <Form.Item label="密码" name="password" rules={[requiredText]}>
            <Input.Password autoComplete="current-password" />
          </Form.Item>
          {login.error && (
            <Alert type="error" title={login.error.message} showIcon />
          )}
          <Button
            block
            type="primary"
            htmlType="submit"
            loading={login.isPending}
          >
            登录
          </Button>
        </Form>
      </Card>
    </Flex>
  );
}
