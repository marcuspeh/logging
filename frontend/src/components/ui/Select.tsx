import React from "react";
import { ChevronDown } from "lucide-react";
import { cn } from "../../lib/utils";

interface SelectProps extends React.SelectHTMLAttributes<HTMLSelectElement> {
  options: { label: string; value: string }[];
}

// Select primitive mirroring the prototype: chevron pinned to the right,
// subtle focus ring, border at rest.
export const Select = React.forwardRef<HTMLSelectElement, SelectProps>(
  ({ className, options, ...props }, ref) => {
    return (
      <div className="relative flex items-center w-full">
        <select
          ref={ref}
          className={cn(
            "flex w-full appearance-none rounded-md border border-border bg-surface py-2.5 pl-3.5 pr-10 text-sm leading-5 text-ink transition-colors focus-visible:outline-none focus-visible:border-primary focus-visible:ring-[3px] focus-visible:ring-[rgba(99,102,241,0.12)] disabled:cursor-not-allowed disabled:opacity-50 cursor-pointer",
            className,
          )}
          {...props}
        >
          {options.map((opt) => (
            <option key={opt.value} value={opt.value}>
              {opt.label}
            </option>
          ))}
        </select>
        <ChevronDown className="absolute right-3 h-4 w-4 text-neutral pointer-events-none" />
      </div>
    );
  },
);
Select.displayName = "Select";
