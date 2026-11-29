import { useSyncExternalStore } from "react";

/**
 * 极轻 hash 路由：location.hash 同步到订阅者。
 * 8 个视图的规模下不引入 react-router——deep link（#/containers）
 * 与浏览器前进后退都能工作，实现约 20 行。
 */
const listeners = new Set<() => void>();
const current = () => location.hash.replace(/^#\/?/, "") || "repositories";

window.addEventListener("hashchange", () => listeners.forEach((l) => l()));

export function navigate(view: string) {
  if (current() !== view) location.hash = `/${view}`;
}

export function useRoute(): string {
  return useSyncExternalStore(
    (notify) => {
      listeners.add(notify);
      return () => listeners.delete(notify);
    },
    current,
    current,
  );
}
