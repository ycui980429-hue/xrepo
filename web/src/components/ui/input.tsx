import * as React from "react";
import { cn } from "@/lib/utils";

export const Input = React.forwardRef<HTMLInputElement, React.InputHTMLAttributes<HTMLInputElement>>(
  ({ className, ...props }, ref) => (
    <input
      ref={ref}
      className={cn(
        "h-8 w-full rounded-[6px] border border-line-strong bg-bg px-2.5 text-[13px] text-ink outline-none placeholder:text-ink-3",
        "focus:border-accent focus:ring-[3px] focus:ring-accent/20",
        "disabled:cursor-not-allowed disabled:opacity-50",
        className,
      )}
      {...props}
    />
  ),
);
Input.displayName = "Input";

export const Textarea = React.forwardRef<HTMLTextAreaElement, React.TextareaHTMLAttributes<HTMLTextAreaElement>>(
  ({ className, ...props }, ref) => (
    <textarea
      ref={ref}
      className={cn(
        "min-h-[56px] w-full rounded-[6px] border border-line-strong bg-bg px-2.5 py-1.5 font-mono text-[12px] text-ink outline-none placeholder:text-ink-3",
        "focus:border-accent focus:ring-[3px] focus:ring-accent/20",
        className,
      )}
      {...props}
    />
  ),
);
Textarea.displayName = "Textarea";
