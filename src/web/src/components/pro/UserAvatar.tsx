import {
  BulbOutlined,
  CoffeeOutlined,
  CompassOutlined,
  CrownOutlined,
  CustomerServiceOutlined,
  ExperimentOutlined,
  FireOutlined,
  GiftOutlined,
  GlobalOutlined,
  HeartOutlined,
  HomeOutlined,
  LaptopOutlined,
  LikeOutlined,
  PhoneOutlined,
  RobotOutlined,
  RocketOutlined,
  SafetyOutlined,
  SettingOutlined,
  SmileOutlined,
  StarOutlined,
  TeamOutlined,
  ThunderboltOutlined,
  TrophyOutlined,
  UserOutlined,
} from "@ant-design/icons";
import { Avatar, Badge, theme } from "antd";
import { useState } from "react";
import type { Avatar as AvatarData } from "@/api/generated";

const icons = {
  UserOutlined,
  SmileOutlined,
  RocketOutlined,
  CrownOutlined,
  StarOutlined,
  FireOutlined,
  ThunderboltOutlined,
  RobotOutlined,
  CoffeeOutlined,
  HeartOutlined,
  SafetyOutlined,
  TeamOutlined,
  CustomerServiceOutlined,
  PhoneOutlined,
  BulbOutlined,
  CompassOutlined,
  ExperimentOutlined,
  GiftOutlined,
  GlobalOutlined,
  HomeOutlined,
  LaptopOutlined,
  LikeOutlined,
  TrophyOutlined,
  SettingOutlined,
};
/** 与服务端头像白名单保持一致。 */
export const AVATAR_ICON_NAMES = Object.keys(icons);
/** 仅渲染白名单内的图标。 */
export function renderAvatarIcon(name?: string) {
  if (!name || !Object.hasOwn(icons, name)) return null;
  const Icon = icons[name as keyof typeof icons];
  return <Icon />;
}
/** 从当前主题提取头像色板。 */
export function useAvatarPresets() {
  const { token: t } = theme.useToken();
  return [
    {
      label: "主题色",
      colors: Array.from(
        new Set([
          t.colorPrimary,
          t.blue6,
          t.purple6,
          t.cyan6,
          t.green6,
          t.orange6,
          t.magenta6,
          t.red6,
          t.gold6,
          t.colorTextLightSolid,
          t.colorBgContainer,
          t.colorText,
        ]),
      ),
    },
  ];
}
type Props = {
  avatar?: AvatarData;
  avatarUrl?: string;
  fallbackName?: string;
  size?: number | "small" | "default" | "large";
  badgeCount?: number;
  badgeDot?: boolean;
  badgeStatus?: "default" | "warning" | "error";
  badgeTitle?: string;
};
/** 图片加载失败时回退到姓名首字，签名地址变化后可重新加载。 */
export function UserAvatar({
  avatar,
  avatarUrl,
  fallbackName,
  size,
  badgeCount = 0,
  badgeDot,
  badgeStatus,
  badgeTitle,
}: Props) {
  const { token } = theme.useToken();
  const [failed, setFailed] = useState<string>();
  const style = {
    color: avatar?.color || token.colorTextLightSolid,
    backgroundColor: avatar?.bgColor || token.colorPrimary,
  };
  const icon = avatar?.type === "icon" && renderAvatarIcon(avatar.icon);
  const label =
    avatar?.text || Array.from(fallbackName?.trim() || "U")[0]?.toUpperCase();
  const node =
    avatar?.type === "image" && avatarUrl && failed !== avatarUrl ? (
      <Avatar
        key={avatarUrl}
        size={size}
        src={avatarUrl}
        alt={fallbackName}
        onError={() => {
          setFailed(avatarUrl);
          return false;
        }}
      />
    ) : (
      <Avatar size={size} style={style} icon={icon || undefined}>
        {icon ? null : label}
      </Avatar>
    );
  return badgeCount > 0 || badgeDot ? (
    <Badge
      count={badgeDot ? undefined : badgeCount}
      dot={badgeDot}
      status={badgeStatus}
      overflowCount={99}
      size="small"
      title={badgeTitle}
    >
      {node}
    </Badge>
  ) : (
    node
  );
}
