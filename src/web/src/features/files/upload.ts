import { fileCompleteUpload, fileInitUpload } from "@/api/generated";
import { sdkId } from "../logs/ops";

/** 按服务端约定将摘要编码为小写十六进制。 */
async function checksum(file: File) {
  if (!globalThis.crypto?.subtle || !file.arrayBuffer) return;
  const digest = await crypto.subtle.digest(
    "SHA-256",
    await file.arrayBuffer(),
  );
  return Array.from(new Uint8Array(digest), (b) =>
    b.toString(16).padStart(2, "0"),
  ).join("");
}

/** 直传只使用签名头，禁止本站凭据、来源和重定向。 */
export async function directUpload(
  file: File,
  bizCode: string | undefined,
  step: (index: number) => void,
) {
  step(0);
  const { fileId, upload } = (
    await fileInitUpload({
      throwOnError: true,
      body: {
        originalName: file.name,
        expectedSize: file.size,
        mimeType: file.type || "application/octet-stream",
        checksumSha256: await checksum(file),
        bizCode,
      },
    })
  ).data.data;
  step(1);
  if (upload.method !== "PUT") throw new Error("上传签名方法无效");
  const response = await fetch(upload.url, {
    method: upload.method,
    headers: upload.headers,
    body: file,
    credentials: "omit",
    referrerPolicy: "no-referrer",
    redirect: "error",
  });
  if (!response.ok)
    throw new Error(`对象存储上传失败（HTTP ${response.status}），请重新上传`);
  step(2);
  return (
    await fileCompleteUpload({
      path: { id: sdkId(fileId) },
      throwOnError: true,
    })
  ).data.data;
}
