import { QueryClient } from "@tanstack/react-query";
import { ApiError } from "@/api/client";
/** 为独立工作区或测试创建缓存，客户端错误不重试。 */
export function createQueryClient() {
  return new QueryClient({
    defaultOptions: {
      queries: {
        staleTime: 30000,
        retry: (count, error) =>
          count < 2 &&
          !(
            error instanceof ApiError &&
            error.status >= 400 &&
            error.status < 500
          ),
      },
    },
  });
}
/** 路由和页面共享同一个查询缓存。 */
export const queryClient = createQueryClient();
