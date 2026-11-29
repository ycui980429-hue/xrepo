import { useEffect, useMemo, useState } from "react";
import { useQuery, useQueryClient, keepPreviousData } from "@tanstack/react-query";
import { toast } from "sonner";
import { api, type Page } from "@/lib/api";
import { formatBytes, formatTime, shortDigest } from "@/lib/format";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Badge } from "@/components/ui/badge";
import { Table, Th, Td } from "@/components/ui/table";
import { Empty, LoadError, TableSkeleton } from "@/components/ui/empty";
import { Stat, StatStrip } from "@/components/ui/stat";
import { Dialog, DialogBody, DialogContent, DialogFooter, DialogHeader } from "@/components/ui/dialog";
import { Field } from "@/components/ui/field";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { RefreshCw, Copy } from "lucide-react";

interface Repo {
  name: string;
  description?: string;
  visibility: string;
  pullCount: number;
  tagsCount: number;
  sizeBytes: number | string;
  updatedAt: string;
}

interface Tag {
  name: string;
  platform?: string;
  sizeBytes: number | string;
  digest?: string;
  pushedBy?: string;
}

export function RepositoriesView() {
  const [keyword, setKeyword] = useState("");
  // 搜索防抖：queryKey 直接绑 keystroke 会每键一发请求且乱序返回闪烁。
  const [search, setSearch] = useState("");
  useEffect(() => {
    const timer = setTimeout(() => setSearch(keyword.trim()), 280);
    return () => clearTimeout(timer);
  }, [keyword]);
  const [createOpen, setCreateOpen] = useState(false);
  const [detail, setDetail] = useState<string | null>(null);
  const queryClient = useQueryClient();

  const summary = useQuery({
    queryKey: ["summary"],
    queryFn: () => api<{ repositoryCount: number; totalBytes: number }>("/dashboard/summary"),
  });
  const repos = useQuery({
    queryKey: ["repos", search],
    queryFn: () => api<Page<Repo>>(`/repositories?page=1&pageSize=200${search ? `&keyword=${encodeURIComponent(search)}` : ""}`),
    // 上一次结果保留展示：输入新词时表格不清空闪烁。
    placeholderData: keepPreviousData,
  });

  const refresh = () => {
    void summary.refetch();
    void repos.refetch();
    void queryClient.invalidateQueries({ queryKey: ["runtime-info"] });
  };

  const items = repos.data?.items ?? [];
  const totalBytes = useMemo(() => summary.data?.totalBytes ?? 0, [summary.data]);

  return (
    <div>
      <StatStrip>
        <Stat label="仓库" value={summary.data?.repositoryCount ?? "—"} />
        <Stat label="占用" value={summary.data ? formatBytes(totalBytes) : "—"} />
      </StatStrip>

      <div className="mb-3 flex items-center gap-2">
        <Input
          type="search"
          placeholder="搜索仓库"
          value={keyword}
          onChange={(event) => setKeyword(event.target.value)}
          className="w-[220px]"
        />
        <div className="flex-1" />
        <Button onClick={() => setCreateOpen(true)}>新建仓库</Button>
        <Button variant="ghost" aria-label="刷新" onClick={refresh}>
          <RefreshCw />
        </Button>
      </div>

      <div className="rounded-lg border border-line">
        {repos.isLoading ? (
          <TableSkeleton />
        ) : repos.isError ? (
          <LoadError message={(repos.error as Error).message} onRetry={() => repos.refetch()} />
        ) : items.length === 0 ? (
          <Empty>暂无仓库</Empty>
        ) : (
          <Table>
            <thead>
              <tr>
                <Th className="w-[32%]">仓库名</Th>
                <Th>可见性</Th>
                <Th numeric>标签</Th>
                <Th numeric>占用</Th>
                <Th numeric>拉取</Th>
                <Th>更新时间</Th>
                <Th />
              </tr>
            </thead>
            <tbody>
              {items.map((repo) => (
                <tr key={repo.name} className="hover:bg-subtle">
                  <Td mono>
                    <button className="text-accent hover:underline" onClick={() => setDetail(repo.name)}>
                      {repo.name}
                    </button>
                  </Td>
                  <Td>
                    <Badge tone={repo.visibility === "public" ? "accent" : "neutral"}>
                      {repo.visibility === "public" ? "公开" : "私有"}
                    </Badge>
                  </Td>
                  <Td numeric>{repo.tagsCount}</Td>
                  <Td numeric>{formatBytes(repo.sizeBytes)}</Td>
                  <Td numeric>{repo.pullCount}</Td>
                  <Td mono>{formatTime(repo.updatedAt)}</Td>
                  <Td>
                    <div className="flex justify-end gap-1.5">
                      <Button variant="outline" size="sm" onClick={() => setDetail(repo.name)}>
                        标签
                      </Button>
                    </div>
                  </Td>
                </tr>
              ))}
            </tbody>
          </Table>
        )}
      </div>

      <CreateRepoDialog open={createOpen} onOpenChange={setCreateOpen} onCreated={refresh} />
      <RepoDetailDialog repo={detail} onClose={() => setDetail(null)} onChanged={refresh} />
    </div>
  );
}

function CreateRepoDialog({
  open,
  onOpenChange,
  onCreated,
}: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  onCreated: () => void;
}) {
  const [name, setName] = useState("");
  const [desc, setDesc] = useState("");
  const [visibility, setVisibility] = useState("private");
  const [submitting, setSubmitting] = useState(false);

  const submit = async () => {
    if (!name.trim()) {
      toast.error("请填写仓库名");
      return;
    }
    setSubmitting(true);
    try {
      await api("/repositories", { method: "POST", json: { name: name.trim(), description: desc.trim(), visibility } });
      toast.success(`仓库已创建：${name.trim()}`);
      onOpenChange(false);
      setName("");
      setDesc("");
      setVisibility("private");
      onCreated();
    } catch (error) {
      toast.error(error instanceof Error ? error.message : String(error));
    } finally {
      setSubmitting(false);
    }
  };

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent>
        <DialogHeader title="新建仓库" />
        <DialogBody>
          <Field label="仓库名" htmlFor="repo-name">
            <Input id="repo-name" placeholder="如 nginx 或 teamA/api" value={name} onChange={(e) => setName(e.target.value)} />
          </Field>
          <Field label="描述" htmlFor="repo-desc">
            <Input id="repo-desc" placeholder="选填" value={desc} onChange={(e) => setDesc(e.target.value)} />
          </Field>
          <Field label="可见性" htmlFor="repo-visibility">
            <Select value={visibility} onValueChange={setVisibility}>
              <SelectTrigger id="repo-visibility">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="private">私有（仅授权用户）</SelectItem>
                <SelectItem value="public">公开（允许匿名拉取）</SelectItem>
              </SelectContent>
            </Select>
          </Field>
        </DialogBody>
        <DialogFooter>
          <Button variant="secondary" onClick={() => onOpenChange(false)}>
            取消
          </Button>
          <Button onClick={submit} disabled={submitting}>
            创建
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

function RepoDetailDialog({ repo, onClose, onChanged }: { repo: string | null; onClose: () => void; onChanged: () => void }) {
  const queryClient = useQueryClient();
  const tags = useQuery({
    queryKey: ["tags", repo],
    queryFn: () => api<Page<Tag>>(`/repositories/${repo}/tags?page=1&pageSize=200`),
    enabled: !!repo,
  });

  const deleteTag = async (tag: string) => {
    if (!repo || !confirm(`确认删除镜像 ${repo}:${tag}？`)) return;
    try {
      await api(`/repositories/${repo}/tags/${tag}`, { method: "DELETE" });
      toast.success(`已删除 ${repo}:${tag}`);
      // 统一走失效：标签列表、仓库列表（标签数/占用随之变化）、概览。
      void queryClient.invalidateQueries({ queryKey: ["tags", repo] });
      void queryClient.invalidateQueries({ queryKey: ["repos"] });
      void queryClient.invalidateQueries({ queryKey: ["summary"] });
      onChanged();
    } catch (error) {
      toast.error(error instanceof Error ? error.message : String(error));
    }
  };

  const copyPull = async (tag?: string) => {
    if (!repo) return;
    const command = `xrepo pull ${repo}:${tag ?? "latest"} -f ${repo.split("/").pop()}.tar`;
    try {
      await navigator.clipboard.writeText(command);
      toast.success(`已复制：${command}`);
    } catch {
      // 剪贴板不可用（非聚焦/旧内核）时直接展示命令。
      toast.info(command, { duration: 6000 });
    }
  };

  const firstTag = tags.data?.items[0]?.name;

  return (
    <Dialog open={!!repo} onOpenChange={(open) => !open && onClose()}>
      <DialogContent wide>
        <DialogHeader title={repo ?? ""}>
          {firstTag && (
            <Button variant="outline" size="sm" onClick={() => copyPull(firstTag)} className="mr-8">
              <Copy /> 复制拉取命令
            </Button>
          )}
        </DialogHeader>
        <DialogBody>
          {tags.isLoading ? (
            <TableSkeleton rows={3} />
          ) : tags.isError ? (
            <LoadError message={(tags.error as Error).message} onRetry={() => tags.refetch()} />
          ) : !tags.data?.items.length ? (
            <Empty>该仓库暂无标签</Empty>
          ) : (
            <Table>
              <thead>
                <tr>
                  <Th>标签</Th>
                  <Th>平台</Th>
                  <Th numeric>体积</Th>
                  <Th>摘要</Th>
                  <Th>推送人</Th>
                  <Th />
                </tr>
              </thead>
              <tbody>
                {tags.data.items.map((tag) => (
                  <tr key={tag.name} className="hover:bg-subtle">
                    <Td mono>{tag.name}</Td>
                    <Td mono>{tag.platform || "—"}</Td>
                    <Td numeric>{formatBytes(tag.sizeBytes)}</Td>
                    <Td mono title={tag.digest}>
                      {shortDigest(tag.digest)}
                    </Td>
                    <Td>{tag.pushedBy || "—"}</Td>
                    <Td>
                      <div className="flex justify-end">
                        <Button variant="danger" size="sm" onClick={() => deleteTag(tag.name)}>
                          删除
                        </Button>
                      </div>
                    </Td>
                  </tr>
                ))}
              </tbody>
            </Table>
          )}
        </DialogBody>
      </DialogContent>
    </Dialog>
  );
}
