import { useQuery } from "@tanstack/react-query";
import { api } from "@/lib/api";

interface RuntimeInfoResponse {
  enabled: boolean;
  info?: { version?: string; diskLimitSupported?: boolean; diskLimitHint?: string } | null;
}

/**
 * 运行时可用性：enabled=true 不代表可用（服务端连不上引擎时仍返回
 * enabled），以 info.version 是否非空判定真正连通。
 */
export function useRuntime() {
  const query = useQuery({
    queryKey: ["runtime-info"],
    queryFn: () => api<RuntimeInfoResponse>("/runtime/info"),
    staleTime: 30_000,
  });
  const info = query.data?.info ?? null;
  const enabled = !!query.data?.enabled && !!info?.version;
  const configured = !!query.data?.enabled;
  return { ...query, info, enabled, configured };
}

export function useRuntimeEnabled(): boolean {
  return useRuntime().enabled;
}
