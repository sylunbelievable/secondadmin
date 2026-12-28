import { Card, Flex, Spin, Table, type TableProps } from "antd";
import { type ReactNode, useRef } from "react";
import { StatusView } from "../status/StatusView";
import styles from "./DataTableCard.module.css";
import { useTableScrollY } from "./useTableScrollY";

/** 分页和排序受控，由调用方从路由读取并通过导航更新。 */
export type TableSearch = {
  page: number;
  pageSize: number;
  sort?: string;
  order?: "ascend" | "descend";
};
/** 查询工具栏与表格共享状态，后台刷新保留现有行；表格内容区自适应视口内部滚动并始终露出分页。 */
export function DataTableCard<T extends object>({
  title,
  toolbar,
  loading,
  isRefetching,
  error,
  onRetry,
  search,
  total,
  onSearchChange,
  ...table
}: Omit<TableProps<T>, "title" | "pagination" | "onChange" | "loading"> & {
  title: ReactNode;
  toolbar?: ReactNode;
  loading?: boolean;
  isRefetching?: boolean;
  error?: unknown;
  onRetry: () => void;
  search: TableSearch;
  total: number;
  onSearchChange: (next: TableSearch) => void;
}) {
  const tableWrapRef = useRef<HTMLDivElement>(null);
  const scrollY = useTableScrollY(tableWrapRef, { hasPagination: true });
  return (
    <Card
      title={title}
      extra={isRefetching && <Spin size="small" aria-label="刷新中" />}
    >
      {toolbar && (
        <Flex wrap gap="small" align="center" className={styles.toolbar}>
          {toolbar}
        </Flex>
      )}
      {error ? (
        <StatusView kind="server-error" onRetry={onRetry} />
      ) : (
        <div ref={tableWrapRef} className={styles.tableWrap}>
          <Table<T>
            {...table}
            scroll={{ x: "max-content", y: scrollY, ...table.scroll }}
            loading={loading}
            locale={{
              ...table.locale,
              emptyText: loading ? null : (
                <StatusView kind="empty" description="请尝试调整筛选条件" />
              ),
            }}
            pagination={{
              current: search.page,
              pageSize: search.pageSize,
              total,
              showSizeChanger: true,
              showTotal: (count) => `共 ${count} 条`,
            }}
            onChange={(pagination, _, sorter, extra) => {
              const item = Array.isArray(sorter) ? sorter[0] : sorter;
              const key = item?.columnKey ?? item?.field;
              onSearchChange({
                ...search,
                page:
                  extra.action === "sort" ||
                  pagination.pageSize !== search.pageSize
                    ? 1
                    : (pagination.current ?? 1),
                pageSize: pagination.pageSize ?? search.pageSize,
                ...(extra.action === "sort"
                  ? {
                      sort:
                        item?.order && key != null ? String(key) : undefined,
                      order: item?.order ?? undefined,
                    }
                  : {}),
              });
            }}
          />
        </div>
      )}
    </Card>
  );
}
