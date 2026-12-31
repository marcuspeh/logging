import type { Config } from "tailwindcss";

export default {
  content: ["./index.html", "./src/**/*.{ts,tsx}"],
  theme: {
    extend: {
      colors: {
        primary: {
          DEFAULT: "#6366F1",
          hover: "#4F46E5",
        },
        secondary: "#20970B",
        neutral: "#9C9C9C",
        background: "#FAFAFA",
        surface: "#FFFFFF",
        ink: {
          DEFAULT: "#0A0A0A",
          secondary: "#6B6B6B",
        },
        border: "#E8E8EC",
        success: "#10B981",
        warning: "#F59E0B",
        error: "#EF4444",
        // Level colors (kept semantic so future dark mode is trivial)
        level: {
          debug: "#9C9C9C",
          info: "#10B981",
          warn: "#F59E0B",
          error: "#EF4444",
          fatal: "#EF4444",
        },
      },
      fontFamily: {
        display: [
          "General Sans",
          "ui-sans-serif",
          "system-ui",
          "-apple-system",
          "Segoe UI",
          "Roboto",
          "Helvetica Neue",
          "Arial",
          "sans-serif",
        ],
        sans: [
          "DM Sans",
          "ui-sans-serif",
          "system-ui",
          "-apple-system",
          "Segoe UI",
          "Roboto",
          "Helvetica Neue",
          "Arial",
          "sans-serif",
        ],
        mono: [
          "JetBrains Mono",
          "ui-monospace",
          "SFMono-Regular",
          "Menlo",
          "Monaco",
          "Consolas",
          "monospace",
        ],
      },
      fontSize: {
        display: ["72px", { lineHeight: "1.05", letterSpacing: "-0.04em" }],
        headline: ["60px", { lineHeight: "1.05", letterSpacing: "-0.04em" }],
        section: ["32px", { lineHeight: "1.2", letterSpacing: "-0.03em" }],
        subhead: ["24px", { lineHeight: "1.3", letterSpacing: "-0.03em" }],
        body: ["15px", { lineHeight: "1.6" }],
        small: ["13px", { lineHeight: "1.5" }],
        caption: ["12px", { lineHeight: "1.4" }],
        overline: [
          "11px",
          { lineHeight: "1.4", letterSpacing: "0.06em" },
        ],
      },
      boxShadow: {
        card: "0 8px 30px rgba(0, 0, 0, 0.08)",
        "primary-glow": "0 4px 12px rgba(99, 102, 241, 0.35)",
        "focus-ring": "0 0 0 3px rgba(99, 102, 241, 0.12)",
      },
    },
  },
  plugins: [],
} satisfies Config;
