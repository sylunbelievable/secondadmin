# SecondAdmin Web

基于 Vite 8、React 19 和 Ant Design 6 的单页应用。使用 Bun 安装依赖并执行脚本。

```sh
bun install
bun run api:sync
bun run dev
```

开发地址为 http://localhost:5173，开发服务器将 /api 代理到 http://127.0.0.1:8080。
生产镜像通过 3000 端口提供 dist 静态文件，外层网关负责同源 API 转发。

## 目录与约定

- src/routes 使用 TanStack Router 文件路由。路由树由 Vite 插件生成。
- src/api/generated 由 Hey API 读取 ../server/docs/openapi.json 生成。生成配置会规范化含 Go 包路径的分页模型引用。请勿手改生成文件。
- src/components 提供布局、表格、表单、权限、虚拟列表和状态视图。
- src/store 仅保存界面状态。切换租户、代理或注销时调用 resetWorkspaceSession 清除旧缓存。
- src/lib 提供查询缓存和 Zod 表单规则。

## 提交前检查

```sh
bun run lint
bun run typecheck
bun run test
bun run build
```
