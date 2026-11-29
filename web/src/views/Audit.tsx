import { useQuery } from "@tanstack/react-query";
import { api, type Page } from "@/lib/api";
import { formatTime } from "@/lib/format";
import { Badge } from "@/components/ui/badge";
import { Table, Th, Td } from "@/components/ui/table";
import { Empty, LoadError, TableSkeleton } from "@/components/ui/empty";

interface AuditItem {
  createdAt: string;
  username: string;
  action: string;
  resource: string;
  result: string;
  clientIp?: string;
}

export function AuditView() {
  const query = useQuery({
    queryKey: ["audit"],
    queryFn: () => api<Page<AuditItem>>("/audit/logs?page=1&pageSize=100"),
  });

  const items = query.data?.items ?? [];

  return (
    <div className="rounded-lg border border-line">
      {query.isLoading ? (
        <TableSkeleton />
      ) : query.isError ? (
        <LoadError message={(query.error as Error).message} onRetry={() => query.refetch()} />
      ) : items.length === 0 ? (
        <Empty>暂无审计记录</Empty>
      ) : (
        <Table>
          <thead>
            <tr>
              <Th>时间</Th>
              <Th>操作人</Th>
              <Th>动作</Th>
              <Th>对象</Th>
              <Th>结果</Th>
              <Th>来源 IP</Th>
            </tr>
          </thead>
          <tbody>
            {items.map((item) => (
              <tr
                key={`${item.createdAt}-${item.action}-${item.resource}-${item.username}`}
                className="hover:bg-subtle"
              >
                <Td mono>{formatTime(item.createdAt)}</Td>
                <Td>{item.username}</Td>
                <Td mono>{item.action}</Td>
                <Td mono>{item.resource}</Td>
                <Td>
                  <Badge tone={item.result === "成功" || item.result === "success" ? "ok" : "danger"}>
                    {item.result}
                  </Badge>
                </Td>
                <Td mono>{item.clientIp || "—"}</Td>
              </tr>
            ))}
          </tbody>
        </Table>
      )}
    </div>
  );
}
