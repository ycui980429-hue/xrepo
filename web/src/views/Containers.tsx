import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { toast } from "sonner";
import { api, type Page } from "@/lib/api";
import { useRuntime } from "@/hooks/useRuntime";
import { formatMb } from "@/lib/containerFormat";
import { Button } from "@/components/ui/button";
import { Input, Textarea } from "@/components/ui/input";
import { Badge } from "@/components/ui/badge";
import { Table, Th, Td } from "@/components/ui/table";
import { Empty, LoadError, TableSkeleton } from "@/components/ui/empty";
import { Dialog, DialogBody, DialogContent, DialogFooter, DialogHeader } from "@/components/ui/dialog";
import { Field } from "@/components/ui/field";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { CodeBlock } from "@/components/ui/code-block";
import { RefreshCw, Plus, Square, Play, RotateCw } from "lucide-react";

interface ContainerItem {
  id: string;
  name: string;
  image: string;
  state: string;
  stateLabel: string;
  ports: { hostPort: number; containerPort: number; protocol?: string }[];
  limits: { cpuLimit: number; memoryLimitMb: number; diskLimitMb: number; pidsLimit: number };
  exitCode?: number;
  missing?: boolean;
}

export function ContainersView() {
  const runtime = useRuntime();
  const [keyword, setKeyword] = useState("");
  const [deployOpen, setDeployOpen] = useState(false);

  const containers = useQuery({
    queryKey: ["containers", keyword],
    queryFn: () =>
      api<Page<ContainerItem>>(
        `/containers?page=1&pageSize=100${keyword ? `&keyword=${encodeURIComponent(keyword)}` : ""}`,
      ),
    enabled: runtime.enabled,
  });

  const refresh = () => {
    void runtime.refetch();
    void containers.refetch();
  };

  const act = async (name: string, action: string, successMessage: string) => {
    try {
      await api(`/containers/${name}/${action}`, { method: "POST", json: {} });
      toast.success(successMessage);
      void containers.refetch();
    } catch (error) {
      toast.error(error instanceof Error ? error.message : String(error));
    }
  };

  const remove = async (name: string) => {
    if (!confirm(`确认删除容器 ${name}？`)) return;
    try {
      await api(`/containers/${name}`, { method: "DELETE" });
      toast.success(`容器 ${name} 已删除`);
      void containers.refetch();
    } catch (error) {
      toast.error(error instanceof Error ? error.message : String(error));
    }
  };

  const items = containers.data?.items ?? [];
  const running = items.filter((c) => c.state === "running");

  if (runtime.isError) {
    return (
      <div className="rounded-lg border border-line">
        <LoadError message={(runtime.error as Error).message} onRetry={() => runtime.refetch()} />
      </div>
    );
  }
  if (runtime.isLoading) {
    return (
      <div className="rounded-lg border border-line">
        <TableSkeleton />
      </div>
    );
  }
  if (!runtime.enabled && runtime.isSuccess) {
    return (
      <div className="rounded-lg border border-line">
        {runtime.configured ? (
          <div className="p-6">
            <p className="mb-3 text-[13px]">已配置容器运行时，但当前连接不上。</p>
            <CodeBlock>{`# Linux（自研引擎，无需 Docker）
xrepo serve --config /etc/xrepo/config.yaml`}</CodeBlock>
          </div>
        ) : (
          <Empty>容器功能未启用（配置 runtime.driver 后可用）</Empty>
        )}
      </div>
    );
  }

  return (
    <div>
      {items.length > 0 && (
        <p className="mb-3 text-[12px] text-ink-3">
          {running.length} 个运行中 / 共 {items.length} 个
        </p>
      )}

      <div className="mb-3 flex items-center gap-2">
        <Input
          type="search"
          placeholder="搜索容器"
          value={keyword}
          onChange={(event) => setKeyword(event.target.value)}
          className="w-[220px]"
        />
        <div className="flex-1" />
        <Button onClick={() => setDeployOpen(true)}>
          <Plus /> 部署容器
        </Button>
        <Button variant="ghost" aria-label="刷新" onClick={refresh}>
          <RefreshCw />
        </Button>
      </div>

      <div className="rounded-lg border border-line">
        {containers.isLoading ? (
          <TableSkeleton />
        ) : containers.isError ? (
          <LoadError message={(containers.error as Error).message} onRetry={() => containers.refetch()} />
        ) : items.length === 0 ? (
          <Empty>暂无容器</Empty>
        ) : (
          <Table>
            <thead>
              <tr>
                <Th>名称</Th>
                <Th className="w-[22%]">镜像</Th>
                <Th>状态</Th>
                <Th>端口</Th>
                <Th>资源限制</Th>
                <Th />
              </tr>
            </thead>
            <tbody>
              {items.map((item) => (
                <ContainerRow key={item.name} item={item} onAct={act} onRemove={remove} />
              ))}
            </tbody>
          </Table>
        )}
      </div>

      <DeployDialog open={deployOpen} onOpenChange={setDeployOpen} onDeployed={refresh} />
    </div>
  );
}

function ContainerRow({
  item,
  onAct,
  onRemove,
}: {
  item: ContainerItem;
  onAct: (name: string, action: string, message: string) => Promise<void>;
  onRemove: (name: string) => Promise<void>;
}) {
  const running = item.state === "running";
  const limits = item.limits;
  const limitParts = [
    limits.cpuLimit > 0 && `${limits.cpuLimit} 核`,
    limits.memoryLimitMb > 0 && formatMb(limits.memoryLimitMb),
    limits.pidsLimit > 0 && `${limits.pidsLimit} 进程`,
  ].filter(Boolean);

  return (
    <tr className="hover:bg-subtle">
      <Td mono>{item.name}</Td>
      <Td mono>{item.image}</Td>
      <Td>
        <Badge tone={running ? "ok" : item.missing ? "danger" : "neutral"}>{item.stateLabel}</Badge>
      </Td>
      <Td mono>
        {(item.ports ?? [])
          .map((p) => `${p.hostPort}→${p.containerPort}/${p.protocol ?? "tcp"}`)
          .join(" ") || "—"}
      </Td>
      <Td mono>{limitParts.join(" / ") || "—"}</Td>
      <Td>
        <div className="flex justify-end gap-1.5">
          {running ? (
            <>
              <Button variant="outline" size="sm" onClick={() => onAct(item.name, "stop", `容器 ${item.name} 已停止`)}>
                <Square /> 停止
              </Button>
              <Button variant="outline" size="sm" onClick={() => onAct(item.name, "restart", `容器 ${item.name} 已重启`)}>
                <RotateCw /> 重启
              </Button>
            </>
          ) : (
            <Button variant="outline" size="sm" onClick={() => onAct(item.name, "start", `容器 ${item.name} 已启动`)}>
              <Play /> 启动
            </Button>
          )}
          <Button variant="danger" size="sm" onClick={() => onRemove(item.name)}>
            删除
          </Button>
        </div>
      </Td>
    </tr>
  );
}

function DeployDialog({
  open,
  onOpenChange,
  onDeployed,
}: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  onDeployed: () => void;
}) {
  const queryClient = useQueryClient();
  const [image, setImage] = useState("");
  const [name, setName] = useState("");
  const [cpu, setCpu] = useState("");
  const [memory, setMemory] = useState("");
  const [disk, setDisk] = useState("");
  const [pids, setPids] = useState("");
  const [ports, setPorts] = useState("");
  const [env, setEnv] = useState("");
  const [restart, setRestart] = useState("unless-stopped");
  const [submitting, setSubmitting] = useState(false);
  const runtime = useRuntime();

  const submit = async () => {
    const imageTrimmed = image.trim();
    if (!imageTrimmed) {
      toast.error("请填写镜像");
      return;
    }

    // 逐行校验端口：非法输入在客户端报出行号，不等服务端 400。
    const portBindings: { containerPort: number; hostPort?: number }[] = [];
    for (const [lineNo, line] of ports
      .split("\n")
      .map((l, i) => [i + 1, l.trim()] as const)
      .filter(([, l]) => l !== "")) {
      const parts = line.split(":");
      const host = parts.length === 2 ? Number(parts[0]) : undefined;
      const container = Number(parts[parts.length - 1]);
      const valid =
        (parts.length === 1 || parts.length === 2) &&
        parts.every((p) => /^\d+$/.test(p)) &&
        container > 0 &&
        (host === undefined || host > 0);
      if (!valid) {
        toast.error(`端口第 ${lineNo} 行不合法（格式：容器端口 或 宿主机:容器端口）`);
        return;
      }
      portBindings.push(host !== undefined ? { hostPort: host, containerPort: container } : { containerPort: container });
    }

    const envList = env
      .split("\n")
      .map((line) => line.trim())
      .filter(Boolean);

    const memoryLimitMb = Number(memory) || 0;
    const diskLimitMb = Number(disk) || 0;
    if (memoryLimitMb > 0 && memoryLimitMb < 6) {
      toast.error("内存上限不能低于 6 MB");
      return;
    }
    if (diskLimitMb > 0 && diskLimitMb < 10) {
      toast.error("磁盘上限不能低于 10 MB");
      return;
    }

    const payload: Record<string, unknown> = {
      image: imageTrimmed,
      ports: portBindings,
      env: envList,
      cpuLimit: Number(cpu) || 0,
      memoryLimitMb,
      diskLimitMb,
      pidsLimit: Number(pids) || 0,
      restartPolicy: restart,
      pull: true,
      start: true,
    };
    const nameTrimmed = name.trim();
    if (nameTrimmed) payload.name = nameTrimmed;

    setSubmitting(true);
    try {
      const result = await api<{ name: string }>("/containers", { method: "POST", json: payload });
      toast.success(`容器 ${result.name} 已部署`);
      onOpenChange(false);
      setImage("");
      setName("");
      setCpu("");
      setMemory("");
      setDisk("");
      setPids("");
      setPorts("");
      setEnv("");
      setRestart("unless-stopped");
      void queryClient.invalidateQueries({ queryKey: ["containers"] });
      onDeployed();
    } catch (error) {
      toast.error(error instanceof Error ? error.message : String(error));
    } finally {
      setSubmitting(false);
    }
  };

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="max-w-[560px]">
        <DialogHeader title="部署容器" />
        <DialogBody>
          <Field label="镜像" htmlFor="deploy-image">
            <Input id="deploy-image" placeholder="如 library/nginx:1.25" value={image} onChange={(e) => setImage(e.target.value)} />
          </Field>
          <Field label="容器名" htmlFor="deploy-name">
            <Input id="deploy-name" placeholder="留空自动生成" value={name} onChange={(e) => setName(e.target.value)} />
          </Field>
          <div className="grid grid-cols-2 gap-2.5">
            <Field label="CPU（核）" htmlFor="deploy-cpu">
              <Input id="deploy-cpu" type="number" step="0.5" min="0" placeholder="不限" value={cpu} onChange={(e) => setCpu(e.target.value)} />
            </Field>
            <Field label="内存（MB）" htmlFor="deploy-memory">
              <Input id="deploy-memory" type="number" step="64" min="0" placeholder="不限" value={memory} onChange={(e) => setMemory(e.target.value)} />
            </Field>
            <Field label="磁盘（MB）" htmlFor="deploy-disk">
              <Input id="deploy-disk" type="number" step="256" min="0" placeholder="不限" value={disk} onChange={(e) => setDisk(e.target.value)} />
            </Field>
            <Field label="进程数" htmlFor="deploy-pids">
              <Input id="deploy-pids" type="number" step="10" min="0" placeholder="不限" value={pids} onChange={(e) => setPids(e.target.value)} />
            </Field>
          </div>
          <Field label="端口" htmlFor="deploy-ports">
            <Textarea id="deploy-ports" rows={2} placeholder="宿主机:容器，每行一条，如 8080:80" value={ports} onChange={(e) => setPorts(e.target.value)} />
          </Field>
          <Field label="环境变量" htmlFor="deploy-env">
            <Textarea id="deploy-env" rows={2} placeholder="KEY=VALUE，每行一条" value={env} onChange={(e) => setEnv(e.target.value)} />
          </Field>
          <Field label="重启策略" htmlFor="deploy-restart">
            <Select value={restart} onValueChange={setRestart}>
              <SelectTrigger id="deploy-restart">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="no">不自动重启</SelectItem>
                <SelectItem value="unless-stopped">除非手动停止（推荐）</SelectItem>
                <SelectItem value="always">总是重启</SelectItem>
                <SelectItem value="on-failure">失败时重启</SelectItem>
              </SelectContent>
            </Select>
          </Field>
          {!runtime.enabled && <p className="text-[12px] text-warn">运行时不可用，部署将失败。</p>}
        </DialogBody>
        <DialogFooter>
          <Button variant="secondary" onClick={() => onOpenChange(false)}>
            取消
          </Button>
          <Button onClick={submit} disabled={submitting}>
            部署并启动
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
