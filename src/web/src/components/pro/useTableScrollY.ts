import { type RefObject, useLayoutEffect, useState } from "react";

/** 按视口剩余高度动态计算表格内容区滚动高度，确保表头固定、下方分页完整露出。 */
export function useTableScrollY(
  ref: RefObject<HTMLElement | null>,
  options?: {
    hasPagination?: boolean;
    bottomReserve?: number;
    minHeight?: number;
  },
) {
  const hasPagination = options?.hasPagination ?? true;
  const bottomReserve = options?.bottomReserve ?? 48;
  const minHeight = options?.minHeight ?? 220;
  const [scrollY, setScrollY] = useState(minHeight);

  useLayoutEffect(() => {
    const el = ref.current;
    if (!el || typeof window === "undefined") return;

    const measure = () => {
      const top = el.getBoundingClientRect().top;
      const theadHeight =
        el.querySelector(".ant-table-thead")?.getBoundingClientRect().height ||
        55;
      let paginationReserve = 0;
      if (hasPagination) {
        const pager = el.querySelector(".ant-table-pagination");
        paginationReserve = pager
          ? pager.getBoundingClientRect().height + 32
          : 64;
      }
      const available = Math.floor(
        window.innerHeight -
          top -
          theadHeight -
          paginationReserve -
          bottomReserve,
      );
      const next = Math.max(minHeight, available);
      setScrollY((prev) => (prev === next ? prev : next));
    };

    measure();
    const raf = window.requestAnimationFrame(measure);
    window.addEventListener("resize", measure);

    let observer: ResizeObserver | undefined;
    if (typeof ResizeObserver !== "undefined") {
      observer = new ResizeObserver(measure);
      observer.observe(el);
      if (el.parentElement) observer.observe(el.parentElement);
      const content = el.closest(".ant-layout-content");
      if (content) observer.observe(content);
    }

    return () => {
      window.cancelAnimationFrame(raf);
      window.removeEventListener("resize", measure);
      observer?.disconnect();
    };
  }, [ref, hasPagination, bottomReserve, minHeight]);

  return scrollY;
}
