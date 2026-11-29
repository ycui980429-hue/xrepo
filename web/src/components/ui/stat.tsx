import { cn } from "@/lib/utils";

/** 行内统计项：label + value 基线对齐（对标旧版 stat-strip）。 */
export function Stat({ label, value, className }: { label: string; value: React.ReactNode; className?: string }) {
  return (
    <div className={cn("flex items-baseline gap-1.5", className)}>
      <span className="text-[12px] text-ink-3">{label}</span>
      <span className="tabular font-mono text-[13px] font-semibold">{value}</span>
    </div>
  );
}

export function StatStrip({ children, className }: { children: React.ReactNode; className?: string }) {
  return <div className={cn("flex items-center gap-6 px-0.5 pb-3 pt-1", className)}>{children}</div>;
}
