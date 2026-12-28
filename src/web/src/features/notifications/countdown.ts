import { useSyncExternalStore } from "react";

const listeners = new Set<() => void>();
let timer: ReturnType<typeof setInterval>;
function subscribe(listener: () => void) {
  listeners.add(listener);
  if (listeners.size === 1)
    timer = setInterval(() => {
      for (const update of listeners) update();
    }, 1000);
  return () => {
    listeners.delete(listener);
    if (!listeners.size) clearInterval(timer);
  };
}
const second = () => Math.floor(Date.now() / 1000) * 1000;
/** 所有倒计时共用一个时钟，最后一个订阅者离开时停止。 */
export function useNowSecond() {
  return useSyncExternalStore(subscribe, second);
}
/** 以截止时间计算差值，后台标签恢复后不会累计误差。 */
export function countdown(dueAt: string, now: number) {
  const delta = Date.parse(dueAt) - now;
  if (!Number.isFinite(delta)) return null;
  const seconds = Math.floor(Math.abs(delta) / 1000);
  const days = Math.floor(seconds / 86400);
  const clock = [
    Math.floor(seconds / 3600) % 24,
    Math.floor(seconds / 60) % 60,
    seconds % 60,
  ]
    .map((n) => String(n).padStart(2, "0"))
    .join(":");
  return {
    overdue: delta < 0,
    soon: delta >= 0 && delta <= 1800000,
    label: `${delta < 0 ? "已逾期" : "剩余"} ${days ? `${days} 天 ` : ""}${clock}`,
  };
}
