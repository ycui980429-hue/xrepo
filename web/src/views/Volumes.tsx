import { useContainersAll } from "@/hooks/useContainersAll";
import { Table, Th, Td } from "@/components/ui/table";
import { Badge } from "@/components/ui/badge";
import { Empty, LoadError, TableSkeleton } from "@/components/ui/empty";

export function VolumesView() {
  const query = useContainersAll();

  const rows = (query.data?.items ?? []).flatMap((c) =>
    (c.mounts ?? []).map((m) => ({ ...m, container: c.name, stateLabel: c.stateLabel })),
  );

  return (
    <div className="rounded-lg border border-line">
      {query.isLoading ? (
        <TableSkeleton />
      ) : query.isError ? (
        <LoadError message={(query.error as Error).message} onRetry={() => query.refetch()} />
      ) : rows.length === 0 ? (
        <Empty>暂无绑定挂载</Empty>
      ) : (
        <Table>
          <thead>
            <tr>
              <Th>容器</Th>
              <Th className="w-[34%]">宿主目录</Th>
              <Th className="w-[26%]">容器路径</Th>
              <Th>模式</Th>
            </tr>
          </thead>
          <tbody>
            {rows.map((row, index) => (
              <tr key={`${row.container}-${row.target}-${index}`} className="hover:bg-subtle">
                <Td mono>{row.container}</Td>
                <Td mono>{row.source}</Td>
                <Td mono>{row.target}</Td>
                <Td>
                  <Badge tone={row.readOnly ? "neutral" : "accent"}>{row.readOnly ? "只读" : "读写"}</Badge>
                </Td>
              </tr>
            ))}
          </tbody>
        </Table>
      )}
    </div>
  );
}
