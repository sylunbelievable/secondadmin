// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { AVATAR_ICON_NAMES, renderAvatarIcon, UserAvatar } from "./UserAvatar";

beforeEach(() => {
  vi.stubGlobal(
    "ResizeObserver",
    class {
      observe() {}
      unobserve() {}
      disconnect() {}
    },
  );
});
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});
it("白名单严格限制为二十四个图标", () => {
  expect(new Set(AVATAR_ICON_NAMES).size).toBe(24);
  for (const name of AVATAR_ICON_NAMES)
    expect(renderAvatarIcon(name)).toBeTruthy();
  expect(renderAvatarIcon("constructor")).toBeNull();
  const { rerender } = render(
    <UserAvatar avatar={{ type: "icon", icon: "RocketOutlined" }} />,
  );
  expect(screen.getByLabelText("rocket")).toBeTruthy();
  rerender(<UserAvatar avatar={{ type: "icon", icon: "unknown" }} />);
  expect(screen.getByText("U")).toBeTruthy();
});
it("图片失效回退到姓名，换地址后重新加载", () => {
  const props = {
    avatar: { type: "image" },
    fallbackName: "alice",
    badgeCount: 3,
  };
  const { rerender } = render(<UserAvatar {...props} avatarUrl="/first" />);
  fireEvent.error(screen.getByAltText("alice"));
  expect(screen.getByText("A")).toBeTruthy();
  expect(screen.getByText("3")).toBeTruthy();
  rerender(<UserAvatar {...props} avatarUrl="/second" />);
  expect(screen.getByAltText("alice").getAttribute("src")).toBe("/second");
});
it("字符头像与圆点徽标共存", () => {
  const { container } = render(
    <UserAvatar
      avatar={{ type: "text", text: "小明" }}
      badgeDot
      badgeCount={4}
    />,
  );
  expect(screen.getByText("小明")).toBeTruthy();
  expect(container.querySelector(".ant-badge-dot")).toBeTruthy();
});
