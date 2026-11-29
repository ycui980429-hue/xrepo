import { Suspense, lazy, useEffect } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { cn } from "@/lib/utils";
import { Archive, Boxes, Clock, HardDrive, Network, Settings, Container, DownloadCloud } from "lucide-react";
import { useRoute, navigate } from "@/lib/router";
import { useAuth } from "@/stores/auth";
import { roleLabel } from "@/lib/format";
import { SidebarItem } from "@/components/layout/SidebarItem";
import { LoadError } from "@/components/ui/empty";
import { Spinner } from "@/components/ui/spinner";
import { useRuntimeEnabled } from "@/hooks/useRuntime";
// 按视图代码分割：首屏只加载当前路由的 chunk，其余懒加载。
const VIEWS: Record<string, React.LazyExoticComponent<React.ComponentType>> = {
  repositories: lazy(() => import("@/views/Repositories").then((m) => ({ default: m.RepositoriesView }))),
  containers: lazy(() => import("@/views/Containers").then((m) => ({ default: m.ContainersView }))),
  volumes: lazy(() => import("@/views/Volumes").then((m) => ({ default: m.VolumesView }))),
  networks: lazy(() => import("@/views/Networks").then((m) => ({ default: m.NetworksView }))),
  import: lazy(() => import("@/views/Import").then((m) => ({ default: m.ImportView }))),
  ops: lazy(() => import("@/views/Ops").then((m) => ({ default: m.OpsView }))),
  audit: lazy(() => import("@/views/Audit").then((m) => ({ default: m.AuditView }))),
  settings: lazy(() => import("@/views/Settings").then((m) => ({ default: m.SettingsView }))),
};

const NAV = [
  { view: "repositories", label: "镜像仓库", icon: Archive },
  { view: "containers", label: "容器", icon: Container },
  { view: "volumes", label: "卷", icon: Boxes },
  { view: "networks", label: "网络", icon: Network },
  { view: "import", label: "导入导出", icon: DownloadCloud },
  { view: "ops", label: "存储运维", icon: HardDrive },
  { view: "audit", label: "审计日志", icon: Clock },
  { view: "settings", label: "设置", icon: Settings },
] as const;

const TITLES: Record<string, string> = Object.fromEntries(NAV.map((n) => [n.view, n.label]));
/** Ctrl+1..8 快速切换（与侧栏顺序一致）。 */
const ORDER = NAV.map((n) => n.view);

export default function App() {
  const view = useRoute();
  const { user, loaded, error, ensureSession } = useAuth();
  const queryClient = useQueryClient();

  useEffect(() => {
    void ensureSession();
  }, [ensureSession]);

  // Ctrl+1..8 切换视图（macOS 上 Cmd 组合多被系统接管，固定用 Ctrl）。
  useEffect(() => {
    const onKey = (event: KeyboardEvent) => {
      if (event.ctrlKey && !event.metaKey && event.key >= "1" && event.key <= "8") {
        const target = ORDER[Number(event.key) - 1];
        if (target) {
          event.preventDefault();
          navigate(target);
        }
      }
      // Ctrl/Cmd+R 刷新数据（拦截浏览器整页刷新；失效当前查询组，
      // 各视图的 Query 自动重新拉取）。
      if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === "r") {
        event.preventDefault();
        void queryClient.invalidateQueries();
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [queryClient]);

  // 未知 hash（手工输入/旧书签）归一回首页，保持 URL 与视图一致。
  // 规则：Hook 必须无条件调用，不能放在提前 return 之后——否则
  // 加载态与就绪态的 Hook 数量不一致，React 直接卸载整棵树。
  useEffect(() => {
    if (loaded && !error && !VIEWS[view]) {
      navigate("repositories");
    }
  }, [view, loaded, error]);

  if (!loaded) {
    return (
      <div className="grid h-screen place-items-center">
        <Spinner className="size-6 text-accent" />
      </div>
    );
  }
  if (error || !user) {
    return (
      <div className="grid h-screen place-items-center">
        <div className="max-w-sm text-center">
          <p className="mb-1.5 text-sm font-semibold">无法访问镜像仓库服务</p>
          <LoadError message={error ?? "未获得访问授权"} onRetry={() => void ensureSession()} />
          <code className="mt-3 inline-block rounded bg-subtle px-2.5 py-1 font-mono text-[12px]">
            xrepo login
          </code>
        </div>
      </div>
    );
  }

  const Current = VIEWS[view];
  const roleSuffix = user.role === "admin" ? "本机管理员" : roleLabel(user.role);

  return (
    <div className="flex h-screen overflow-hidden">
      <aside className="flex w-[208px] shrink-0 flex-col border-r border-line bg-sidebar">
        <div className="flex h-12 shrink-0 items-center gap-2 px-3.5">
          <span className="grid size-5 place-items-center rounded-[5px] bg-accent text-[10px] font-bold tracking-wide text-white">
            x
          </span>
          <span className="text-[13px] font-semibold tracking-tight">xrepo</span>
        </div>
        <nav className="flex-1 space-y-0.5 overflow-y-auto px-2 py-1">
          {NAV.map(({ view: v, label, icon }) => (
            <SidebarItem
              key={v}
              active={view === v}
              label={label}
              icon={icon}
              onClick={() => navigate(v)}
            />
          ))}
        </nav>
        <div className="flex items-center gap-1.5 border-t border-line px-4 py-3 text-[11px] text-ink-3">
          <RuntimeDot />
          <span id="runtime-foot">容器运行时</span>
        </div>
      </aside>

      <div className="flex min-w-0 flex-1 flex-col">
        <header className="flex h-[46px] shrink-0 items-center justify-between px-4.5">
          <h1 className="text-[13px] font-semibold tracking-tight">{TITLES[view] ?? "镜像仓库"}</h1>
          <div className="flex items-center gap-3.5 text-[12px] text-ink-3">
            <span className="font-mono text-[11px]">{location.host}</span>
            <span>
              {user.username}（{roleSuffix}）
            </span>
          </div>
        </header>
        <main className="flex-1 overflow-y-auto px-4.5 pb-4">
          <Suspense
            fallback={
              <div className="space-y-px pt-1">
                {Array.from({ length: 5 }).map((_, i) => (
                  <div key={i} className="h-8 animate-pulse rounded bg-subtle" style={{ animationDelay: `${i * 60}ms` }} />
                ))}
              </div>
            }
          >
            {Current && <Current />}
          </Suspense>
        </main>
        <footer className="flex h-7 shrink-0 items-center justify-end border-t border-line px-4.5 text-[11px] text-ink-3">
          <StatusBar />
        </footer>
      </div>
    </div>
  );
}

/** 运行时健康点：绿=可用，灰=不可用（数据来自 containers 视图的探测）。 */
function RuntimeDot() {
  const enabled = useRuntimeEnabled();
  return <span className={cn("size-[7px] shrink-0 rounded-full", enabled ? "bg-[#22c55e]" : "bg-ink-3")} />;
}

function StatusBar() {
  const enabled = useRuntimeEnabled();
  return <span>{enabled ? "运行时就绪" : "运行时不可用"}</span>;
}
