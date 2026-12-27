import { defineConfig } from "@hey-api/openapi-ts";

// 直接消费后端自动导出的标准 OpenAPI 3.1 契约并生成只读 TypeScript SDK。
export default defineConfig({
  input: "../server/docs/openapi.json",
  output: {
    path: "src/api/generated",
    header: ({ defaultValue }) => [...defaultValue, "// DO NOT EDIT"],
  },
});
