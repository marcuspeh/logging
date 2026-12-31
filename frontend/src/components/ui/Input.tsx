import React from "react";
import { X } from "lucide-react";
import { cn } from "../../lib/utils";

interface InputProps extends React.InputHTMLAttributes<HTMLInputElement> {
  icon?: React.ReactNode;
  showClear?: boolean;
  onClear?: () => void;
}

export const Input = React.forwardRef<HTMLInputElement, InputProps>(
  ({ className, icon, showClear, onClear, value, ...props }, ref) => {
    return (
      <div className="relative flex items-center w-full">
        {icon ? (
          <div className="absolute left-3.5 text-neutral pointer-events-none">
            {icon}
          </div>
        ) : null}
        <input
          ref={ref}
          value={value}
          className={cn(
            "flex w-full rounded-md border border-border bg-surface py-2.5 text-sm leading-5 text-ink transition-colors file:border-0 file:bg-transparent file:text-sm file:font-medium placeholder:text-neutral focus-visible:outline-none focus-visible:border-primary focus-visible:shadow-focus-ring aria-[invalid=true]:border-error disabled:cursor-not-allowed disabled:opacity-50",
            icon ? "pl-10" : "pl-3.5",
            showClear ? "pr-10" : "pr-3.5",
            className,
          )}
          {...props}
        />
        {showClear && value !== undefined && String(value).length > 0 ? (
          <button
            type="button"
            onClick={onClear}
            className="absolute right-3 flex h-5 w-5 items-center justify-center rounded-md text-neutral transition duration-200 hover:-translate-y-px hover:text-ink focus-visible:outline-none focus-visible:shadow-focus-ring"
            tabIndex={-1}
            aria-label="Clear"
          >
            <X className="h-3.5 w-3.5" />
          </button>
        ) : null}
      </div>
    );
  },
);
Input.displayName = "Input";
