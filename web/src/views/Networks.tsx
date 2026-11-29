import { useQuery } from "@tanstack/react-query";
import { api, type Page } from "@/lib/api";
import { Table, Th, Td } from "@/components/ui/table";
import { Empty, LoadError, TableSkeleton } from "@/components/ui/empty";
import { Stat, StatStrip } from "@/components/ui/stat";

interface ContainerItem {
  name: string;
  networkMode?: string;
  state: string;
  ports: { hostPort: number; containerPort: number; protocol?: string }[];
}

export function NetworksView() {
  const query = useQuery({
    queryKey: ["networks"],
    queryFn: () => api<Page<ContainerItem>>("/containers?state=&page=1&pageSize=200"),
  });

  const running = (query.data?.items ?? []).filter((c) => c.state === "running");
  const portCount = running.reduce((sum, c) => sum + (c.ports?.length ?? 0), 0);

  return (
    <div className="space-y-3.5">
      <div className="rounded-lg border border-line px-3.5 py-3">
        <StatStrip className="pb-0 pt-0">
          <Stat label="默认网络" value="xrepo0" />
          <Stat label="网段" value="10.66.0.0/16" />
          <Stat label="网关" value="10.66.0.1" />
          <Stat label="运行中容器" value={running.length} />
          <Stat label="端口映射" value={portCount} />
        </StatStrip>
      </div>
      <div className="rounded-lg border border-line">
        {query.isLoading ? (
          <TableSkeleton />
        ) : query.isError ? (
          <LoadError message={(query.error as Error).message} onRetry={() => query.refetch()} />
        ) : running.length === 0 ? (
          <Empty>暂无容器</Empty>
        ) : (
          <Table>
            <thead>
              <tr>
                <Th>容器</Th>
                <Th>网络模式</Th>
                <Th>端口映射</Th>
              </tr>
            </thead>
            <tbody>
              {running.map((c) => (
                <tr key={c.name} className="hover:bg-subtle">
                  <Td mono>{c.name}</Td>
                  <Td mono>{c.networkMode || "bridge"}</Td>
                  <Td mono>
                    {(c.ports ?? []).map((p) => `${p.hostPort}→${p.containerPort}/${p.protocol ?? "tcp"}`).join(" ") || "—"}
                  </Td>
                </tr>
              ))}
            </tbody>
          </Table>
        )}
      </div>
    </div>
  );
}
