import { afterEach, expect, it, vi } from "vitest";
import { client } from "@/api/generated/client.gen";
import { directUpload } from "./upload";

const file = new File(["abc"], "abc.txt", { type: "text/plain" });
const id = "912345678912345678";
const upload = {
  url: "https://storage.example/upload",
  method: "PUT",
  headers: { "Content-Type": file.type, "x-amz-checksum-sha256": "signed" },
};
const init = () => Response.json({ data: { fileId: id, upload } });
function setup() {
  const api = vi.fn();
  client.setConfig({ baseUrl: "https://app.example", fetch: api });
  const put = vi.fn();
  vi.stubGlobal("fetch", put);
  return { api, put };
}
afterEach(() => {
  vi.unstubAllGlobals();
});
it("初始化后只向存储发送签名头与原始文件，再用完整编号确认", async () => {
  const { api, put } = setup();
  api
    .mockResolvedValueOnce(init())
    .mockResolvedValueOnce(Response.json({ data: { id } }));
  put.mockResolvedValue(new Response());
  const step = vi.fn();
  await expect(directUpload(file, "avatar", step)).resolves.toEqual({ id });
  expect(step.mock.calls).toEqual([[0], [1], [2]]);
  const [first, last] = api.mock.calls.map(([request]) => request);
  expect(first.url).toMatch(/init-upload$/);
  expect(await first.json()).toEqual({
    originalName: file.name,
    expectedSize: 3,
    bizCode: "avatar",
    mimeType: file.type,
    checksumSha256:
      "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad",
  });
  expect(put).toHaveBeenCalledWith(upload.url, {
    method: "PUT",
    headers: upload.headers,
    credentials: "omit",
    body: file,
    redirect: "error",
    referrerPolicy: "no-referrer",
  });
  expect(api.mock.invocationCallOrder[0]).toBeLessThan(
    put.mock.invocationCallOrder[0],
  );
  expect(api.mock.invocationCallOrder[1]).toBeGreaterThan(
    put.mock.invocationCallOrder[0],
  );
  expect(last.url.endsWith(`/${id}/complete-upload`)).toBe(true);
});
it("超出配额不发起直传", async () => {
  const { api, put } = setup();
  api.mockRejectedValue(new Error("配额不足"));
  await expect(directUpload(file, undefined, vi.fn())).rejects.toThrow(
    "配额不足",
  );
  expect(put).not.toHaveBeenCalled();
});
it("存储拒绝时禁止确认", async () => {
  const { api, put } = setup();
  api.mockResolvedValueOnce(init());
  put.mockResolvedValue(new Response(null, { status: 403 }));
  await expect(directUpload(file, undefined, vi.fn())).rejects.toThrow("403");
  expect(api).toHaveBeenCalledTimes(1);
});
it("服务端校验失败时保留错误且不重复直传", async () => {
  const { api, put } = setup();
  api
    .mockResolvedValueOnce(init())
    .mockRejectedValueOnce(new Error("文件大小不匹配"));
  put.mockResolvedValue(new Response());
  await expect(directUpload(file, undefined, vi.fn())).rejects.toThrow(
    "文件大小不匹配",
  );
  expect(put).toHaveBeenCalledTimes(1);
});
