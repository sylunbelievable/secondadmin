import { readFileSync } from "node:fs";
import { defineConfig } from "@hey-api/openapi-ts";

// 后端泛型名称包含路径分隔符，会被误读为多级引用。仅在生成时同步规范化键与引用。
const source = readFileSync("../server/docs/openapi.json", "utf8");
const input = JSON.parse(
  source.replace(
    /Page\[github\.com\/sylunbelievable\/secondadmin\/server\/internal\/modules\/(\w+)\.(\w+)\]/g,
    "Page_$1_$2",
  ),
);
export default defineConfig({
  input,
  output: {
    path: "src/api/generated",
    header: ({ defaultValue }) => [...defaultValue, "// DO NOT EDIT"],
  },
});
