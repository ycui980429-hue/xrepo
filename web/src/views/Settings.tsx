import { useQuery } from "@tanstack/react-query";
import { api } from "@/lib/api";
import { Empty, TableSkeleton } from "@/components/ui/empty";

interface RuntimeInfoResponse {
  enabled: boolean;
  info?: {
    driver?: string;
    os?: string;
    architecture?: string;
    containerCount?: number;
    storageDriver?: string;
    cgroupVersion?: string;
  } | null;
}

export function SettingsView() {
  const runtime = useQuery({
    queryKey: ["runtime-info"],
    queryFn: () => api<RuntimeInfoResponse>("/runtime/info"),
    staleTime: 30_000,
  });

  const info = runtime.data?.info;
  const registryHost = location.host;

  return (
    <div className="space-y-3.5">
      <div className="grid grid-cols-[repeat(auto-fit,minmax(220px,1fr))] gap-2">
        {runtime.isLoading ? (
          <div className="col-span-full p-3">
            <TableSkeleton rows={2} />
          </div>
        ) : runtime.isError ? (
          <div className="col-span-full">
            <Empty>无法获取运行时信息（服务未启用容器运行时）</Empty>
          </div>
        ) : (
          <>
            <SettingItem k="运行时状态" v={runtime.data?.enabled ? "已启用" : "未启用"} />
            <SettingItem k="驱动" v={info?.driver || "—"} />
            <SettingItem k="操作系统" v={`${info?.os || "—"} / ${info?.architecture || "—"}`} />
            <SettingItem k="容器数" v={info?.containerCount === undefined ? "—" : String(info.containerCount)} />
            <SettingItem k="存储驱动" v={info?.storageDriver || "—"} />
            <SettingItem k="cgroup 版本" v={info?.cgroupVersion || "—"} />
          </>
        )}
      </div>

      <div className="rounded-lg border border-line">
        <div className="px-3.5 pb-0 pt-3 text-[13px] font-semibold">镜像源与构建</div>
        <div className="grid grid-cols-[repeat(auto-fit,minmax(220px,1fr))] gap-2 p-3.5">
          <SettingItem k="本机仓库地址" v={<code className="font-mono text-[12px]">{registryHost}</code>} />
          <SettingItem k="Docker Hub 镜像源" v={<code className="font-mono text-[12px]">XREPO_REGISTRY_MIRROR</code>} />
          <SettingItem k="构建上下文" v="服务端本地目录" />
          <SettingItem k="VM 资产目录" v={<code className="font-mono text-[12px]">~/Library/Application Support/xrepo-desktop/vm/</code>} />
        </div>
      </div>
    </div>
  );
}

function SettingItem({ k, v }: { k: string; v: React.ReactNode }) {
  return (
    <div className="rounded-[6px] border border-line p-2.5">
      <div className="mb-0.5 text-[11px] text-ink-3">{k}</div>
      <div className="break-all text-[13px] font-medium">{v}</div>
    </div>
  );
}
