import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { Alert, App, Button, Card, Flex, Form, Input } from "antd";
import { z } from "zod";
import {
  type AuthChangePasswordData,
  authChangePassword,
} from "@/api/generated";
import { identityOptions } from "@/api/session";
import { passwordRule } from "@/features/auth/password";
import { requiredText } from "@/features/dashboard/catalog";
import { AccountSummary } from "@/features/dashboard/DashboardPage";
import { zodRule } from "@/lib/zodRule";
import { resetWorkspaceSession, useAppStore } from "@/store/appStore";
/** 仅允许本人修改租户密码。 */
export function ProfilePage() {
  const mode = useAppStore((s) => s.workspaceMode);
  const { data } = useQuery(identityOptions(mode));
  const blocked =
    mode === "platform" || !data || data.principal.isImpersonation;
  const client = useQueryClient();
  const navigate = useNavigate();
  const { message } = App.useApp();
  const change = useMutation({
    mutationFn: ({
      oldPassword,
      newPassword,
    }: AuthChangePasswordData["body"]) =>
      authChangePassword({
        body: { oldPassword, newPassword },
        throwOnError: true,
      }),
    onSuccess: () => {
      resetWorkspaceSession(client);
      message.success("密码已修改，请重新登录");
      return navigate({ to: "/login", replace: true });
    },
  });
  return (
    <Flex vertical gap="middle">
      <Card title="个人中心">
        <AccountSummary />
      </Card>
      <Card title="修改密码">
        {blocked && (
          <Alert
            type="info"
            showIcon
            title={
              mode === "platform"
                ? "平台账户暂不支持在线修改密码"
                : "代理期间不能修改密码"
            }
          />
        )}
        <Form
          layout="vertical"
          disabled={blocked || change.isPending}
          onFinish={(values) => {
            if (!blocked) change.mutate(values);
          }}
        >
          <Form.Item label="当前密码" name="oldPassword" rules={[requiredText]}>
            <Input.Password autoComplete="current-password" />
          </Form.Item>
          <Form.Item label="新密码" name="newPassword" rules={[passwordRule]}>
            <Input.Password autoComplete="new-password" />
          </Form.Item>
          <Form.Item
            label="确认新密码"
            name="confirmPassword"
            dependencies={["newPassword"]}
            rules={[
              ({ getFieldValue }) =>
                zodRule(
                  z
                    .string()
                    .refine(
                      (v) => v === getFieldValue("newPassword"),
                      "两次密码不一致",
                    ),
                ),
            ]}
          >
            <Input.Password autoComplete="new-password" />
          </Form.Item>
          {change.error && <Alert type="error" title={change.error.message} />}
          <Button htmlType="submit" type="primary" loading={change.isPending}>
            修改密码
          </Button>
        </Form>
      </Card>
    </Flex>
  );
}
