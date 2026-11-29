import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { toast } from "sonner";
import { api } from "@/lib/api";
import { formatBytes } from "@/lib/format";
import { Button } from "@/components/ui/button";
import { Empty, LoadError } from "@/components/ui/empty";

interface StorageStats {
  rootDir: string;
  blobCount: number;
  layerCount: number;
  totalBytes: number;
  diskTotal: number;
  diskFree: number;
}

export function OpsView() {
  const stats = useQuery({
    queryKey: ["storage-stats"],
    queryFn: () => api<StorageStats>("/storage/stats"),
  });
  const [running, setRunning] = useState(false);

  const gc = async (dryRun: boolean) => {
    if (!dryRun && !confirm("确认回收全部无引用数据块？此操作不可撤销。")) return;
    setRunning(true);
    try {
      const result = await api<{ deletedBlobs: number; freedBytes: number; scannedBlobs: number }>("/gc", {
        method: "POST",
        json: { dryRun, retainHours: -1 },
      });
      if (dryRun) {
        toast.info(`预演：可回收 ${result.deletedBlobs} 个数据块（${formatBytes(result.freedBytes)}）`);
      } else {
        toast.success(`已回收 ${result.deletedBlobs} 个数据块，释放 ${formatBytes(result.freedBytes)}`);
      }
      void stats.refetch();
    } catch (error) {
      toast.error(error instanceof Error ? error.message : String(error));
    } finally {
      setRunning(false);
    }
  };

  const data = stats.data;

  return (
    <div className="rounded-lg border border-line">
      {stats.isLoading ? (
        <Empty>加载中…</Empty>
      ) : stats.isError ? (
        <LoadError message={(stats.error as Error).message} onRetry={() => stats.refetch()} />
      ) : data ? (
        <div className="p-4">
          <dl className="grid grid-cols-[repeat(auto-fit,minmax(200px,1fr))] gap-x-6 gap-y-2.5">
            <Item label="数据目录" value={<code className="font-mono text-[12px]">{data.rootDir}</code>} />
            <Item label="数据块数量" value={`${data.blobCount}（其中镜像层 ${data.layerCount}）`} />
            <Item label="已用空间" value={formatBytes(data.totalBytes)} />
            <Item label="磁盘容量" value={`${formatBytes(data.diskTotal)}（可用 ${formatBytes(data.diskFree)}）`} />
          </dl>
          <div className="mt-4 flex gap-2 border-t border-line pt-3.5">
            <Button variant="secondary" size="sm" disabled={running} onClick={() => gc(true)}>
              预演回收
            </Button>
            <Button variant="danger" size="sm" disabled={running} onClick={() => gc(false)}>
              执行回收
            </Button>
            <p className="ml-2 self-center text-[12px] text-ink-3">回收无引用数据块，建议先预演确认</p>
          </div>
        </div>
      ) : null}
    </div>
  );
}

function Item({ label, value }: { label: string; value: React.ReactNode }) {
  return (
    <div>
      <dt className="text-[11px] text-ink-3">{label}</dt>
      <dd className="mt-0.5 text-[13px] font-medium">{value}</dd>
    </div>
  );
}
