// @vitest-environment jsdom
import { fireEvent, screen, waitFor } from "@testing-library/react";
import { expect, it, vi } from "vitest";
import * as sdk from "@/api/generated";
import { renderPage } from "../renderPage.testUtils";
import { Devices, SessionsPage } from "./SessionsPage";

vi.mock("@tanstack/react-router", () => ({
  useNavigate: () => vi.fn(),
  getRouteApi: () => ({
    useSearch: () => ({
      page: 1,
      pageSize: 20,
      userId: "1234567890123456789",
      keyword: "test",
    }),
    useNavigate: () => vi.fn(),
  }),
}));
vi.mock("@/api/generated", async (original) => {
  const result = (data: unknown) => vi.fn(async () => ({ data: { data } }));
  const items = [
    {
      userId: "1234567890123456789",
      username: "tester",
      sessionId: "sid",
      deviceId: "device",
      isImpersonation: true,
    },
  ];
  return {
    ...(await original<typeof sdk>()),
    sessionList: result({ total: 1, items }),
    sessionKick: result({}),
    authListSessions: result(items),
    platformListSessions: result(items),
    platformRevokeOtherSessions: result({}),
  };
});
it("只读用户可查看会话但不能踢出", async () => {
  renderPage(<SessionsPage />, ["sessions:read"]);
  expect(await screen.findByText("代理会话")).toBeTruthy();
  expect(screen.queryByRole("button", { name: /踢\s*出/ })).toBeNull();
});
it("按用户查询并确认踢出，保留长编号精度", async () => {
  renderPage(<SessionsPage />, ["sessions:kick"]);
  fireEvent.click(await screen.findByRole("button", { name: /踢\s*出/ }));
  expect(sdk.sessionList).toHaveBeenCalledWith(
    expect.objectContaining({
      query: {
        page: 1,
        pageSize: 20,
        userId: "1234567890123456789",
        keyword: "test",
      },
    }),
  );
  expect(sdk.sessionKick).not.toHaveBeenCalled();
  fireEvent.click(await screen.findByText("确认踢出"));
  await waitFor(() =>
    expect(sdk.sessionKick).toHaveBeenCalledWith({
      path: { userId: "1234567890123456789", sessionId: "sid" },
      throwOnError: true,
    }),
  );
});
const principal = {
  userId: "1",
  username: "test",
  sessionId: "current",
  tenantId: "1",
  isPlatformAdmin: false,
  isImpersonation: true,
};
it("代理期间只能查看设备", async () => {
  renderPage(<Devices platform={false} principal={principal} />);
  expect(await screen.findByText("device")).toBeTruthy();
  expect(screen.queryByText("注销其他设备")).toBeNull();
  expect(screen.queryByRole("button", { name: /注\s*销/ })).toBeNull();
});
it("平台身份注销其他设备", async () => {
  renderPage(
    <Devices
      platform
      principal={{
        ...principal,
        isPlatformAdmin: true,
        isImpersonation: false,
      }}
    />,
  );
  await screen.findByText("device");
  fireEvent.click(screen.getByText("注销其他设备"));
  fireEvent.click(await screen.findByText("OK"));
  await waitFor(() =>
    expect(sdk.platformRevokeOtherSessions).toHaveBeenCalledOnce(),
  );
});
