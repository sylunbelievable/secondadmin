import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import {
  Alert,
  App,
  Button,
  Card,
  ColorPicker,
  Flex,
  Form,
  Input,
  Segmented,
  theme,
  Upload,
} from "antd";
import { useEffect, useState } from "react";
import { z } from "zod";
import {
  type AuthChangePasswordData,
  type Avatar,
  authChangePassword,
  authUpdateProfile,
  type Identity,
  platformUpdateProfile,
} from "@/api/generated";
import { identityOptions } from "@/api/session";
import {
  AVATAR_ICON_NAMES,
  renderAvatarIcon,
  UserAvatar,
  useAvatarPresets,
} from "@/components/pro/UserAvatar";
import { passwordRule } from "@/features/auth/password";
import { requiredText } from "@/features/dashboard/catalog";
import { AccountSummary } from "@/features/dashboard/DashboardPage";
import { directUpload } from "@/features/files/upload";
import { Devices } from "@/features/sessions/SessionsPage";
import { applyServerFieldErrors, zodRule } from "@/lib/zodRule";
import { resetWorkspaceSession, useAppStore } from "@/store/appStore";
import styles from "./ProfilePage.module.css";
/** 仅允许本人修改租户密码。 */
export function ProfilePage() {
  const mode = useAppStore((s) =>
    s.impersonationToken ? "tenant" : s.workspaceMode,
  );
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
      {data && !data.principal.isImpersonation && (
        <Editor
          key={data.principal.sessionId}
          identity={data}
          platform={mode === "platform"}
        />
      )}
      {data && (
        <Devices principal={data.principal} platform={mode === "platform"} />
      )}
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
                    .string({ error: "请再次输入新密码" })
                    .min(1, "请再次输入新密码")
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

function IconGrid({
  value,
  onChange,
  id,
}: {
  value?: string;
  onChange?: (name: string) => void;
  id?: string;
}) {
  return (
    <div className={styles.icons}>
      {AVATAR_ICON_NAMES.map((name, i) => (
        <Button
          key={name}
          id={i === 0 ? id : undefined}
          aria-label={name}
          aria-pressed={value === name}
          type={value === name ? "primary" : "default"}
          icon={renderAvatarIcon(name)}
          onClick={() => onChange?.(name)}
        />
      ))}
    </div>
  );
}
function ImageField({
  id,
  loading,
  select,
}: {
  id?: string;
  loading: boolean;
  select: (file: File) => void;
}) {
  return (
    <Upload
      id={id}
      accept="image/png,image/jpeg,image/webp"
      showUploadList={false}
      beforeUpload={(file) => {
        select(file);
        return Upload.LIST_IGNORE;
      }}
    >
      <Button loading={loading}>上传图片</Button>
    </Upload>
  );
}
function Editor({
  identity,
  platform,
}: {
  identity: Identity;
  platform: boolean;
}) {
  const { message } = App.useApp();
  const { token } = theme.useToken();
  const presets = useAvatarPresets();
  const qc = useQueryClient();
  const [form] = Form.useForm<{ avatar: Avatar; displayName: string }>();

  const initial = {
    icon: "UserOutlined",
    text: Array.from(identity.displayName || identity.principal.username)[0],
    ...identity.avatar,
    type:
      platform && identity.avatar.type === "image"
        ? "text"
        : identity.avatar.type || "text",
  };
  const avatar = Form.useWatch("avatar", { form, preserve: true }) ?? initial;
  const name = Form.useWatch("displayName", form) ?? identity.displayName;

  const [file, setFile] = useState<File>();
  const upload = useMutation({
    mutationFn: async (file: File) => {
      if (!["image/png", "image/jpeg", "image/webp"].includes(file.type))
        throw new Error("请上传 PNG、JPEG 或 WebP 图片");
      const result = await directUpload(file, "avatar", () => {});
      return { id: result.id, file };
    },
    onSuccess: ({ id, file }) => {
      setFile(file);
      form.setFieldValue(["avatar", "fileId"], id);
    },
    onError: (e) => void message.error(e.message),
  });
  const [preview, setPreview] = useState<string>();
  useEffect(() => {
    if (!file) return;
    const url = URL.createObjectURL(file);
    setPreview(url);
    return () => URL.revokeObjectURL(url);
  }, [file]);
  const props = {
    avatar,
    avatarUrl: preview || identity.avatarUrl,
    fallbackName: name || identity.principal.username,
  };
  const save = useMutation({
    mutationFn: ({
      displayName,
      avatar: a,
    }: {
      displayName: string;
      avatar: Avatar;
    }) => {
      const { type, fileId, icon, text, color, bgColor } = a;
      const body = {
        displayName,
        avatar:
          type === "image"
            ? { type, fileId }
            : {
                type,
                color,
                bgColor,
                ...(type === "icon" ? { icon } : { text }),
              },
      };
      return (platform ? platformUpdateProfile : authUpdateProfile)({
        body,
        throwOnError: true,
      });
    },
    onSuccess: async () => {
      await qc.invalidateQueries({
        queryKey: identityOptions(platform ? "platform" : "tenant").queryKey,
      });
      message.success("资料已保存");
    },
    onError: (e) => {
      if (!applyServerFieldErrors(form, e)) message.error(e.message);
    },
  });
  return (
    <Card title="个人资料与头像">
      <Form
        form={form}
        layout="vertical"
        initialValues={{ displayName: identity.displayName, avatar: initial }}
        onFinish={save.mutate}
        disabled={save.isPending || upload.isPending}
      >
        <Form.Item name="displayName" label="显示名称">
          <Input />
        </Form.Item>
        <Flex align="center" gap="large">
          <UserAvatar {...props} size={64} />
          <UserAvatar {...props} badgeCount={3} />
        </Flex>
        <Form.Item name={["avatar", "type"]} label="头像类型">
          <Segmented
            options={[
              { value: "image", label: "图片", disabled: platform },
              { value: "icon", label: "图标" },
              { value: "text", label: "字符" },
            ]}
          />
        </Form.Item>
        {avatar.type === "image" ? (
          <Form.Item
            name={["avatar", "fileId"]}
            label="头像图片"
            rules={[zodRule(z.string({ error: "请上传头像" }).min(1))]}
          >
            <ImageField
              loading={upload.isPending}
              select={(file) => upload.mutate(file)}
            />
          </Form.Item>
        ) : (
          <>
            {avatar.type === "icon" ? (
              <Form.Item
                name={["avatar", "icon"]}
                label="选择图标"
                rules={[requiredText]}
              >
                <IconGrid />
              </Form.Item>
            ) : (
              <Form.Item
                name={["avatar", "text"]}
                label="头像字符"
                rules={[requiredText]}
              >
                <Input maxLength={2} />
              </Form.Item>
            )}
            <Flex gap="large">
              {(["color", "bgColor"] as const).map((key) => (
                <Form.Item
                  key={key}
                  name={["avatar", key]}
                  label={
                    key === "bgColor"
                      ? "背景颜色"
                      : avatar.type === "icon"
                        ? "图标颜色"
                        : "文字颜色"
                  }
                  getValueProps={(value) => ({
                    value:
                      value ||
                      (key === "color"
                        ? token.colorTextLightSolid
                        : token.colorPrimary),
                  })}
                  getValueFromEvent={(color) => color.toHexString()}
                >
                  <ColorPicker disabledAlpha presets={presets} showText />
                </Form.Item>
              ))}
            </Flex>
          </>
        )}
        <Button type="primary" htmlType="submit" loading={save.isPending}>
          保存资料
        </Button>
      </Form>
    </Card>
  );
}
