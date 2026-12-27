import { create } from "zustand";
import { persist } from "zustand/middleware";
/** 主题偏好与实际配色分开，支持系统动态切换。 */
export type ThemeMode = "light" | "dark" | "system";
const media = window.matchMedia("(prefers-color-scheme: dark)");
/** 将跟随系统的偏好解析为实际主题。 */
export function resolvedTheme(
  mode: ThemeMode = useThemeStore.getState().mode,
): "light" | "dark" {
  return mode === "system" ? (media.matches ? "dark" : "light") : mode;
}
/** 只持久化用户选择的主题模式。 */
export const useThemeStore = create<{
  mode: ThemeMode;
  setMode: (mode: ThemeMode) => void;
  resolvedTheme: () => "light" | "dark";
}>()(
  persist(
    (set) => ({
      mode: "system",
      setMode: (mode) => set({ mode }),
      resolvedTheme: () => resolvedTheme(),
    }),
    { name: "secondadmin-theme", partialize: ({ mode }) => ({ mode }) },
  ),
);
function sync() {
  const root = document.documentElement;
  root.dataset.theme = resolvedTheme();
  root.style.colorScheme = resolvedTheme();
}
sync();
useThemeStore.subscribe(sync);
media.addEventListener("change", sync);
/** 订阅系统配色变化，供 React 同步主题算法。 */
export function subscribeTheme(listener: () => void) {
  const unsubscribe = useThemeStore.subscribe(listener);
  media.addEventListener("change", listener);
  return () => {
    unsubscribe();
    media.removeEventListener("change", listener);
  };
}
