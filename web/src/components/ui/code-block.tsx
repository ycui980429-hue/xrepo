import * as React from "react";
import { cn } from "@/lib/utils";

export function CodeBlock({ className, children }: React.HTMLAttributes<HTMLPreElement>) {
  return (
    <pre
      className={cn(
        "cursor-text select-text whitespace-pre-wrap break-all rounded-[6px] bg-subtle p-3 font-mono text-[12px] leading-relaxed",
        className,
      )}
    >
      {children}
    </pre>
  );
}
