import { useQuery } from "@tanstack/react-query";
import { api, type Page } from "@/lib/api";

export interface ContainerItem {
  id: string;
  name: string;
  image: string;
  state: string;
  stateLabel: string;
  networkMode?: string;
  ports: { hostPort: number; containerPort: number; protocol?: string }[];
  mounts: { source: string; target: string; readOnly: boolean }[];
}

/**
 * 全量容器列表（不带关键词过滤）。
 *
 * 卷视图与网络视图消费同一份 /containers 数据——共用一个 queryKey
 * 让 TanStack 合并并发请求并共享缓存，而不是各发各的。
 */
export function useContainersAll() {
  return useQuery({
    queryKey: ["containers", "all"],
    queryFn: () => api<Page<ContainerItem>>("/containers?state=&page=1&pageSize=200"),
  });
}
