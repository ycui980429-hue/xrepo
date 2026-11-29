import { useRef, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { toast } from "sonner";
import { api, type Page } from "@/lib/api";
import { formatBytes, formatTime } from "@/lib/format";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Checkbox } from "@/components/ui/checkbox";
import { Label } from "@/components/ui/label";
import { Table, Th, Td } from "@/components/ui/table";
import { Empty, TableSkeleton } from "@/components/ui/empty";
import { CodeBlock } from "@/components/ui/code-block";
import { Field } from "@/components/ui/field";
interface ArchiveItem {
  fileName: string;
  sizeBytes: number | string;
  modifiedAt: string;
}

export function ImportView() {
  const fileRef = useRef<HTMLInputElement>(null);
  const [overwrite, setOverwrite] = useState(false);
  const [namespace, setNamespace] = useState("");
  const [progress, setProgress] = useState(0);
  const [submitting, setSubmitting] = useState(false);
  const queryClient = useQueryClient();

  const archives = useQuery({
    queryKey: ["archives"],
    queryFn: () => api<Page<ArchiveItem>>("/images/archives"),
  });

  const registryHost = location.host;
  const commands = [
    "# 本机免登录模式下，CLI 可直接访问（无需 login）",
    `export XREPO_HOST=http://${registryHost}`,
    "",
    "# 导入 docker save 产物",
    "xrepo import -f nginx.tar --server $XREPO_HOST",
    "",
    "# 导出为 docker load 兼容格式",
    "xrepo export library/nginx:1.25 -f nginx.tar --format docker-archive --server $XREPO_HOST",
    "",
    "# 部署容器并限制资源",
    "xrepo container run library/nginx:1.25 --name web-01 \\",
    "  --port 8080:80 --cpu 2 --memory 1024 --server $XREPO_HOST",
    "",
    "# 查看仓库与容器",
    "xrepo ls --server $XREPO_HOST",
    "xrepo container ls --server $XREPO_HOST",
  ].join("\n");

  const submit = async () => {
    const file = fileRef.current?.files?.[0];
    if (!file) {
      toast.error("请选择归档文件");
      return;
    }
    setSubmitting(true);
    setProgress(35);
    try {
      const form = new FormData();
      form.append("file", file);
      form.append("overwrite", overwrite ? "true" : "false");
      if (namespace.trim()) form.append("targetNamespace", namespace.trim());

      // XHR 而非 fetch：upload.onprogress 提供真实上传进度
      //（fetch 的流式上传进度需要 duplex: "half" + 手动分块，兼容性差）。
      const token = sessionStorage.getItem("xrepo.token") ?? "";
      const body = await new Promise<Record<string, unknown>>((resolve, reject) => {
        const xhr = new XMLHttpRequest();
        xhr.open("POST", "/api/v1/images/import");
        xhr.setRequestHeader("Authorization", `Bearer ${token}`);
        xhr.upload.onprogress = (event) => {
          if (event.lengthComputable) {
            // 上传占 0-70%，服务端解析入库占 70-100%（无事件，到顶后置 100）。
            setProgress(Math.max(5, Math.round((event.loaded / event.total) * 70)));
          }
        };
        xhr.onload = () => {
          try {
            resolve(JSON.parse(xhr.responseText));
          } catch {
            reject(new Error(`服务端返回非 JSON 内容（HTTP ${xhr.status}）`));
          }
        };
        xhr.onerror = () => reject(new Error("网络错误，上传中断"));
        xhr.send(form);
      });
      if (body.code !== 0) throw new Error((body.message as string) || "导入失败");

      setProgress(100);
      const result = body.data as { importedCount: number; skippedCount: number };
      toast.success(`导入完成：成功 ${result.importedCount}，跳过 ${result.skippedCount}`);
      if (fileRef.current) fileRef.current.value = "";
      void queryClient.invalidateQueries({ queryKey: ["repos"] });
      void queryClient.invalidateQueries({ queryKey: ["summary"] });
      void archives.refetch();
    } catch (error) {
      toast.error(error instanceof Error ? error.message : String(error));
    } finally {
      setSubmitting(false);
      setTimeout(() => setProgress(0), 1200);
    }
  };

  const items = archives.data?.items ?? [];

  return (
    <div className="space-y-3.5">
      <div className="rounded-lg border border-line p-4">
        <Field label="归档文件" htmlFor="import-file">
          <Input id="import-file" type="file" accept=".tar,.gz,.tgz" ref={fileRef} className="h-9 py-1.5" />
        </Field>
        <Field label="命名空间" htmlFor="import-ns">
          <Input id="import-ns" placeholder="留空沿用归档内名称" value={namespace} onChange={(e) => setNamespace(e.target.value)} />
        </Field>
        <div className="mb-3.5 flex items-center gap-2">
          <Checkbox id="import-overwrite" checked={overwrite} onCheckedChange={(v) => setOverwrite(v === true)} />
          <Label htmlFor="import-overwrite" className="mb-0">
            覆盖同名标签
          </Label>
        </div>
        <Button onClick={submit} disabled={submitting || progress > 0}>
          {submitting ? "导入中…" : "导入"}
        </Button>
        {progress > 0 && (
          <div className="mt-3.5 h-1 overflow-hidden rounded-full bg-active">
            <div className="h-full bg-accent transition-[width] duration-300" style={{ width: `${progress}%` }} />
          </div>
        )}
      </div>

      <div className="rounded-lg border border-line">
        <div className="px-3.5 pb-0 pt-3 text-[13px] font-semibold">服务端归档</div>
        {archives.isLoading ? (
          <TableSkeleton rows={2} />
        ) : items.length === 0 ? (
          <Empty>归档目录为空</Empty>
        ) : (
          <Table>
            <thead>
              <tr>
                <Th>文件名</Th>
                <Th numeric>体积</Th>
                <Th>修改时间</Th>
              </tr>
            </thead>
            <tbody>
              {items.map((item) => (
                <tr key={item.fileName} className="hover:bg-subtle">
                  <Td mono>{item.fileName}</Td>
                  <Td numeric>{formatBytes(item.sizeBytes)}</Td>
                  <Td mono>{formatTime(item.modifiedAt)}</Td>
                </tr>
              ))}
            </tbody>
          </Table>
        )}
      </div>

      <div className="rounded-lg border border-line">
        <div className="px-3.5 pb-0 pt-3 text-[13px] font-semibold">命令行对照</div>
        <div className="p-3.5 pt-2">
          <CodeBlock>{commands}</CodeBlock>
        </div>
      </div>
    </div>
  );
}
