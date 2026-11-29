import { cn } from "@/lib/utils";

/** 空状态：陈述事实，不做操作教学（动作在工具栏）。 */
export function Empty({ children, className }: { children: React.ReactNode; className?: string }) {
  return (
    <div className={cn("px-4 py-11 text-center text-[13px] text-ink-3", className)}>
      {children}
    </div>
  );
}

/** 加载骨架：表格形态。 */
export function TableSkeleton({ rows = 5 }: { rows?: number }) {
  return (
    <div className="space-y-px p-3.5">
      {Array.from({ length: rows }).map((_, i) => (
        <div key={i} className="h-8 animate-pulse rounded bg-subtle" style={{ animationDelay: `${i * 60}ms` }} />
      ))}
    </div>
  );
}

/** 错误态：保留重试入口。 */
export function LoadError({ message, onRetry }: { message: string; onRetry?: () => void }) {
  return (
    <div className="px-4 py-11 text-center">
      <p className="text-[13px] text-danger">{message}</p>
      {onRetry && (
        <button onClick={onRetry} className="mt-2 text-[12px] text-accent hover:underline">
          重试
        </button>
      )}
    </div>
  );
}
