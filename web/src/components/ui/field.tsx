import * as React from "react";
import { Label } from "@/components/ui/label";
import { cn } from "@/lib/utils";

/** 表单字段：标签 + 控件 + 可选说明。 */
export function Field({
  label,
  htmlFor,
  note,
  children,
  className,
}: {
  label: string;
  htmlFor?: string;
  note?: React.ReactNode;
  children: React.ReactNode;
  className?: string;
}) {
  return (
    <div className={cn("mb-3.5 last:mb-0", className)}>
      <Label htmlFor={htmlFor}>{label}</Label>
      {children}
      {note && <p className="mt-1 text-[12px] leading-relaxed text-warn">{note}</p>}
    </div>
  );
}
