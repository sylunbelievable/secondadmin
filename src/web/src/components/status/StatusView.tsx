import { Link } from "@tanstack/react-router";
import { Button, Flex, Typography } from "antd";
import type { ReactNode } from "react";
import styles from "./StatusView.module.css";

const titles = {
  empty: "暂无数据",
  forbidden: "暂无访问权限",
  "network-error": "网络连接失败",
  "not-found": "页面不存在",
  "server-error": "加载失败",
};
/** 统一展示空数据、权限及网络异常，并提供恢复操作。 */
export function StatusView({
  kind,
  title,
  description,
  onRetry,
  home = false,
}: {
  kind: keyof typeof titles;
  title?: string;
  description?: ReactNode;
  onRetry?: () => void;
  home?: boolean;
}) {
  return (
    <Flex
      vertical
      align="center"
      gap="small"
      role="status"
      className={styles.view}
    >
      <img alt="" width={160} height={120} src={`/illustrations/${kind}.svg`} />
      <Typography.Title level={4}>{title ?? titles[kind]}</Typography.Title>
      {description && (
        <Typography.Text type="secondary">{description}</Typography.Text>
      )}
      <Flex gap="small">
        {onRetry && (
          <Button type="primary" onClick={onRetry}>
            重试
          </Button>
        )}
        {home && <Link to="/">返回首页</Link>}
      </Flex>
    </Flex>
  );
}
