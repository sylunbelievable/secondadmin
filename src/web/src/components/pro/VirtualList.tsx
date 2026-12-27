import { useVirtualizer } from "@tanstack/react-virtual";
import { type ReactNode, useRef } from "react";
import { StatusView } from "../status/StatusView";
import styles from "./VirtualList.module.css";

/** 仅渲染可见行及缓冲区，使用业务键保持行身份。 */
export function VirtualList<T>({
  items,
  itemKey,
  renderItem,
  height = 360,
  itemHeight = 44,
  overscan = 5,
  label = "数据列表",
  empty,
}: {
  items: readonly T[];
  itemKey: (item: T) => string | number;
  renderItem: (item: T, index: number) => ReactNode;
  height?: number;
  itemHeight?: number;
  overscan?: number;
  label?: string;
  empty?: ReactNode;
}) {
  const ref = useRef<HTMLElement>(null);
  const list = useVirtualizer({
    count: items.length,
    getScrollElement: () => ref.current,
    getItemKey: (i) => itemKey(items[i]),
    estimateSize: () => itemHeight,
    overscan,
  });
  if (!items.length) return empty ?? <StatusView kind="empty" />;
  return (
    <section
      ref={ref}
      className={styles.viewport}
      style={{ height }}
      aria-label={label}
      // biome-ignore lint/a11y/noNoninteractiveTabindex: 键盘用户需要聚焦滚动区域
      tabIndex={0}
    >
      <ul className={styles.list} style={{ height: list.getTotalSize() }}>
        {list.getVirtualItems().map((row) => (
          <li
            key={row.key}
            aria-posinset={row.index + 1}
            aria-setsize={items.length}
            data-index={row.index}
            ref={list.measureElement}
            className={styles.row}
            style={{
              minHeight: itemHeight,
              transform: `translateY(${row.start}px)`,
            }}
          >
            {renderItem(items[row.index], row.index)}
          </li>
        ))}
      </ul>
    </section>
  );
}
