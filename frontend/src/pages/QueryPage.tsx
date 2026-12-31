import { useEffect, useMemo, useRef, useState } from "react";
import { useSearchParams } from "react-router-dom";
import { motion, AnimatePresence } from "framer-motion";
import {
  Search,
  Terminal,
  ChevronDown,
  ChevronRight,
  FileCode2,
  Fingerprint,
  AlertTriangle,
  Calendar,
} from "lucide-react";
import { Input } from "../components/ui/Input";
import { Select } from "../components/ui/Select";
import { JsonHighlighter } from "../components/ui/JsonHighlighter";
import { useSearch } from "../hooks/useSearch";
import { useProjects } from "../hooks/useProjects";
import type { Level, LogRow } from "../api/types";
import { extractErrorMessage } from "../api/client";
import { cn } from "../lib/utils";

// Time-range presets the user can pick from, in minutes. "custom" is the
// mode where the user types their own from/to; "all" means no time
// filter at all.
const TIME_PRESETS: Record<string, number | "custom"> = {
  "15m": 15,
  "1h": 60,
  "6h": 60 * 6,
  "24h": 60 * 24,
  "72h": 60 * 24 * 3,
  custom: "custom",
};
const ALL_TIME = "all";
const DEFAULT_VIEW = 200;

// The preset a restored window maps to. A window that came from the URL
// is a fixed range — "Last 1 hour" only means "the hour before you
// picked it" — so it reads back as a custom range.
function presetForWindow(fromIso: string, toIso: string): string {
  return fromIso || toIso ? "custom" : ALL_TIME;
}

function windowFromPreset(preset: string): { from?: string; to?: string } {
  const minutes = TIME_PRESETS[preset];
  if (!minutes || minutes === "custom") return {};
  const to = new Date();
  const from = new Date(to.getTime() - minutes * 60_000);
  return { from: from.toISOString(), to: to.toISOString() };
}

// RFC3339 (UTC) → the local-time value an <input type="datetime-local">
// expects. An unparseable value becomes "" so the picker shows blank
// rather than a nonsense date.
function isoToLocalInput(iso: string): string {
  const d = new Date(iso);
  if (isNaN(d.getTime())) return "";
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

// The local-time value of an <input type="datetime-local"> → RFC3339
// (UTC). The datetime-local form has no timezone, so it is read as
// local time and converted. Returns "" for an empty or partial value —
// browsers report those while the user is still typing.
function localInputToIso(value: string): string {
  if (!value) return "";
  const d = new Date(value);
  if (isNaN(d.getTime())) return "";
  return d.toISOString();
}

// Composite row identity: logid is not unique across rows (one logid can
// span many timestamps/messages). Includes index as a final tiebreaker
// so keys stay stable within a single rendered slice. Used both as the
// React key and as the expandedId value, so expanding one row never
// toggles its siblings that share a logid.
function rowKey(r: LogRow, index: number): string {
  return `${r.timestamp}|${r.project}|${r.logid}|${index}`;
}

// Level badge using the semantic design tokens.
function LevelBadge({ level }: { level: string }) {
  const colors: Record<string, string> = {
    ERROR: "bg-error/10 text-error border-error/30",
    WARN: "bg-warning/10 text-warning border-warning/30",
    INFO: "bg-success/10 text-success border-success/30",
    DEBUG: "bg-background text-ink-secondary border-border",
    FATAL: "bg-error/15 text-error border-error/40",
  };
  return (
    <span
      className={cn(
        "px-3 py-1 rounded text-caption border font-mono uppercase tracking-wider",
        colors[level] ?? colors.DEBUG,
      )}
    >
      {level}
    </span>
  );
}

// Format an ISO timestamp as separate date (YYYY-MM-DD) and time
// (HH:MM:SS.mmm) strings in the local zone. Returns the raw ISO on
// parse failure.
function shortTime(iso: string): { date: string; time: string } {
  const d = new Date(iso);
  if (isNaN(d.getTime())) return { date: iso, time: "" };
  const date = d.toLocaleDateString(undefined, {
    year: "numeric",
    month: "2-digit",
    day: "2-digit",
  });
  const time = d.toLocaleTimeString(undefined, {
    hour12: false,
    hour: "2-digit",
    minute: "2-digit",
    second: "2-digit",
    fractionalSecondDigits: 3,
  });
  return { date, time };
}

// Build a synthetic JSON payload from a LogRow so the expanded panel
// has something meaningful to show even though the backend doesn't
// return a `details` field.
function syntheticPayload(row: LogRow): string {
  return JSON.stringify(
    {
      timestamp: row.timestamp,
      project: row.project,
      logid: row.logid,
      level: row.level,
      caller: row.caller || null,
      message: row.message,
    },
    null,
    2,
  );
}

// QueryPage is the single page of the app. It mirrors the prototype's
// "Logging" module: top filter bar with sirvice / Log ID / Level /
// Time-range, then a virtualized-free list of expandable log rows
// showing metadata + a JSON payload panel when expanded.
//
// This component is the *sole* writer to the URL. The useSearch hook
// reads filters from props/state and never touches the URL.
//
// The data flow:
//   * The useSearch hook owns the committed server query (project + logid
//     + time range). We pass those to the backend.
//   * The level filter is applied client-side on top of the result so
//     it doesn't force a refetch when toggled.
//   * The project dropdown's "free text" matches the backend's `project`
//     field; suggestions come from the /projects endpoint.
export function QueryPage() {
  const [searchParams, setSearchParams] = useSearchParams();

  const projectFilter = searchParams.get("project") ?? "";
  const levelFilter = searchParams.get("level") ?? "";
  const logIdFilter = searchParams.get("logId") ?? "";
  const keywordFilter = searchParams.get("q") ?? "";
  const fromFilter = searchParams.get("from") ?? "";
  const toFilter = searchParams.get("to") ?? "";
  const expandedId = searchParams.get("expandedId") ?? "";
  // `view` is the *client* display cap (rows.slice(0, view)). Distinct
  // from the server page size, which the hook owns internally. Using a
  // separate key prevents the hook's URL writes from clobbering this
  // value (and vice versa).
  const rawView = Number(searchParams.get("view") ?? DEFAULT_VIEW);
  const view =
    Number.isFinite(rawView) && rawView > 0 ? rawView : DEFAULT_VIEW;

  // The selected time preset is session state, not URL state. The URL
  // carries the window (from/to); a window restored from the URL is a
  // fixed range, so it comes back as "Custom Range..." rather than as
  // the preset it was picked from.
  const [timePreset, setTimePreset] = useState(() =>
    presetForWindow(fromFilter, toFilter),
  );

  // The window we last wrote ourselves. A window that no longer matches
  // it came from the URL (back/forward navigation), so the preset is
  // re-derived from the restored range.
  const writtenWindow = useRef(`${fromFilter}|${toFilter}`);

  useEffect(() => {
    const current = `${fromFilter}|${toFilter}`;
    if (current === writtenWindow.current) return;
    writtenWindow.current = current;
    setTimePreset(presetForWindow(fromFilter, toFilter));
  }, [fromFilter, toFilter]);

  const updateParams = (key: string, value: string) => {
    const next = new URLSearchParams(searchParams);
    if (value) next.set(key, value);
    else next.delete(key);
    setSearchParams(next, { replace: true });
  };

  const {
    apply,
    loadMore,
    reset,
    query,
    enabled,
    rows,
    totalCount,
    hasMore,
  } = useSearch();

  // Sync URL-driven filters into useSearch's params. URL is the source
  // of truth — the `project` key maps directly to the backend's
  // `project` field, and the preset URL key (`time`) is translated to
  // ISO `from`/`to` before being passed to the hook.
  useEffect(() => {
    apply({
      project: projectFilter || undefined,
      logid: logIdFilter || undefined,
      level: (levelFilter as Level) || undefined,
      q: keywordFilter || undefined,
      from: fromFilter || undefined,
      to: toFilter || undefined,
    });
    // apply is a stable callback from the hook.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [projectFilter, levelFilter, logIdFilter, keywordFilter, fromFilter, toFilter]);

  // Project suggestions come from the backend's /projects endpoint.
  const projectsQuery = useProjects();
  const projectOptions = projectsQuery.data ?? [];

  // Client-side level filter applied on top of backend results, so
  // toggling a level chip doesn't trigger a refetch.
  const filteredRows = useMemo(() => {
    if (!levelFilter) return rows;
    return rows.filter((r) => r.level === levelFilter);
  }, [rows, levelFilter]);

  // Client display cap. Tracked in local state so rapid clicks don't
  // thrash the URL; the URL is updated on settle via the effect below.
  const [displayLimit, setDisplayLimit] = useState(view);
  useEffect(() => {
    setDisplayLimit(view);
  }, [view]);
  const viewCommitTimer = useRef<number | null>(null);
  useEffect(() => {
    if (displayLimit === view) return;
    if (viewCommitTimer.current !== null) {
      window.clearTimeout(viewCommitTimer.current);
    }
    viewCommitTimer.current = window.setTimeout(() => {
      updateParams("view", String(displayLimit));
      viewCommitTimer.current = null;
    }, 250);
    return () => {
      if (viewCommitTimer.current !== null) {
        window.clearTimeout(viewCommitTimer.current);
        viewCommitTimer.current = null;
      }
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [displayLimit]);

  const displayedRows = filteredRows.slice(0, displayLimit);
  const hasMoreDisplay = displayLimit < filteredRows.length;

  // Scroll the expanded row into view when its id is set via URL.
  const lastExpandedRef = useRef<string | null>(null);
  useEffect(() => {
    if (!expandedId || expandedId === lastExpandedRef.current) return;
    lastExpandedRef.current = expandedId;
    setTimeout(() => {
      const el = document.getElementById(`log-${expandedId}`);
      if (el) el.scrollIntoView({ behavior: "smooth", block: "center" });
    }, 100);
  }, [expandedId]);

  const [projectOpen, setProjectOpen] = useState(false);
  // Track the project blur timer so we can cancel it on unmount / re-focus
  // and avoid setState on an unmounted component.
  const projectBlurTimer = useRef<number | null>(null);
  useEffect(() => {
    return () => {
      if (projectBlurTimer.current !== null) {
        window.clearTimeout(projectBlurTimer.current);
      }
    };
  }, []);
  const scheduleProjectClose = () => {
    if (projectBlurTimer.current !== null) {
      window.clearTimeout(projectBlurTimer.current);
    }
    projectBlurTimer.current = window.setTimeout(() => {
      setProjectOpen(false);
      projectBlurTimer.current = null;
    }, 200);
  };
  const cancelProjectClose = () => {
    if (projectBlurTimer.current !== null) {
      window.clearTimeout(projectBlurTimer.current);
      projectBlurTimer.current = null;
    }
  };

  // Pending state for the client-side "View More" button so we can
  // disable rapid double-clicks. (React's setState batching already
  // prevents double-increment within a single click, but the user can
  // click again before the slice render lands.)
  const [viewLoading, setViewLoading] = useState(false);
  useEffect(() => {
    if (!viewLoading) return;
    if (displayedRows.length >= displayLimit) setViewLoading(false);
  }, [displayedRows.length, displayLimit, viewLoading]);

  // Write the window to the URL and keep the "last window we wrote"
  // marker in sync, so a change we caused isn't mistaken for
  // back/forward navigation.
  const writeWindow = (from: string, to: string) => {
    const sp = new URLSearchParams(searchParams);
    if (from) sp.set("from", from);
    else sp.delete("from");
    if (to) sp.set("to", to);
    else sp.delete("to");
    writtenWindow.current = `${from}|${to}`;
    setSearchParams(sp, { replace: true });
  };

  const onChangeTimePreset = (next: string) => {
    if (next === ALL_TIME) {
      writeWindow("", "");
    } else if (next !== "custom") {
      const { from, to } = windowFromPreset(next);
      writeWindow(from ?? "", to ?? "");
    }
    // For "custom" the current window is kept, so the pickers open on
    // the range already in effect and the user adjusts from there.
    setTimePreset(next);
  };

  return (
    <div className="flex flex-col h-full bg-surface border border-border rounded-xl overflow-hidden relative">
      {/* Header & Filters */}
      <div className="p-4 border-b border-border bg-background flex flex-col gap-4">
        <div className="flex items-center justify-between">
          <div className="flex items-center gap-2 text-ink">
            <Terminal className="w-5 h-5 text-ink" />
            <h2 className="font-display font-bold text-subhead tracking-[-0.03em]">LOGGING</h2>
          </div>
          <div className="flex items-center gap-3">
            <div className="text-caption font-medium text-ink-secondary bg-surface px-3 py-1 rounded border border-border">
              {enabled
                ? query.isFetching
                  ? "LOADING…"
                  : levelFilter
                    ? `${filteredRows.length} OF ${rows.length} MATCH${
                        filteredRows.length === 1 ? "" : "ES"
                      }`
                    : `${filteredRows.length} MATCH${
                        filteredRows.length === 1 ? "" : "ES"
                      }`
                : "IDLE"}
            </div>
          </div>
        </div>

        <div className="grid grid-cols-1 md:grid-cols-3 xl:grid-cols-5 gap-3">
          {/* Project filter with suggestions */}
          <div className="relative">
            <Input
              icon={<Terminal className="w-4 h-4" />}
              placeholder="Search or type project..."
              value={projectFilter === "all" ? "" : projectFilter}
              onChange={(e) => updateParams("project", e.target.value)}
              onFocus={() => {
                cancelProjectClose();
                setProjectOpen(true);
              }}
              onBlur={scheduleProjectClose}
              onKeyDown={(e) => {
                if (e.key === "Enter") {
                  cancelProjectClose();
                  setProjectOpen(false);
                }
              }}
              showClear
              onClear={() => {
                cancelProjectClose();
                setProjectOpen(false);
                updateParams("project", "");
              }}
              className="text-sm"
            />
            {projectOpen ? (
              <div className="absolute top-full left-0 w-full mt-1 bg-surface border border-border rounded-lg shadow-lg max-h-60 overflow-y-auto z-20 text-caption">
                {!projectFilter && projectOptions.length > 0 ? (
                  <div className="px-3 py-2 text-overline uppercase tracking-wider text-ink-secondary bg-background border-b border-border font-medium sticky top-0">
                    Suggested projects
                  </div>
                ) : null}
                {projectOptions
                  .filter((p) => !projectFilter || p.toLowerCase().includes(projectFilter.toLowerCase()))
                  .map((p) => (
                    <div
                      key={p}
                      className="px-3 py-2 cursor-pointer hover:bg-background hover:text-primary text-ink transition-colors"
                      onMouseDown={(e) => {
                        e.preventDefault();
                        updateParams("project", p);
                        cancelProjectClose();
                        setProjectOpen(false);
                      }}
                    >
                      {p}
                    </div>
                  ))}
                {projectFilter &&
                !projectOptions.some((p) => p.toLowerCase() === projectFilter.toLowerCase()) ? (
                  <div className="px-3 py-2 text-ink-secondary text-caption italic bg-background border-t border-border">
                    Press Enter to use "{projectFilter}"
                  </div>
                ) : null}
              </div>
            ) : null}
          </div>

          {/* Keyword search over the log message */}
          <Input
            icon={<Search className="w-4 h-4" />}
            placeholder="Search messages..."
            value={keywordFilter}
            onChange={(e) => updateParams("q", e.target.value)}
            showClear
            onClear={() => updateParams("q", "")}
            className="text-sm"
          />

          {/* Log ID */}
          <Input
            icon={<Fingerprint className="w-4 h-4" />}
            placeholder="Search Log ID..."
            value={logIdFilter}
            onChange={(e) => updateParams("logId", e.target.value)}
            showClear
            onClear={() => updateParams("logId", "")}
            className="font-mono text-sm"
          />

          {/* Level */}
          <Select
            value={levelFilter}
            onChange={(e) => updateParams("level", e.target.value)}
            options={[
              { label: "All Levels", value: "" },
              { label: "DEBUG", value: "DEBUG" },
              { label: "INFO", value: "INFO" },
              { label: "WARN", value: "WARN" },
              { label: "ERROR", value: "ERROR" },
              { label: "FATAL", value: "FATAL" },
            ]}
          />

          {/* Time range */}
          <Select
            value={timePreset}
            onChange={(e) => onChangeTimePreset(e.target.value)}
            options={[
              { label: "All time", value: ALL_TIME },
              { label: "Last 15 minutes", value: "15m" },
              { label: "Last 1 hour", value: "1h" },
              { label: "Last 6 hours", value: "6h" },
              { label: "Last 24 hours", value: "24h" },
              { label: "Last 72 hours", value: "72h" },
              { label: "Custom Range...", value: "custom" },
            ]}
          />
        </div>

        {/* Custom range pickers — only while "Custom Range..." is selected */}
        {timePreset === "custom" ? (
          <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
            <label className="flex flex-col gap-1">
              <span className="text-overline uppercase tracking-wider font-medium text-ink-secondary">
                From
              </span>
              <Input
                type="datetime-local"
                icon={<Calendar className="w-4 h-4" />}
                value={isoToLocalInput(fromFilter)}
                onChange={(e) => {
                  const iso = localInputToIso(e.target.value);
                  // Ignore an incomplete value — the browser reports one
                  // while the user is still typing, and writing it to
                  // the URL would clear the bound out from under them.
                  if (iso) writeWindow(iso, toFilter);
                }}
                showClear
                onClear={() => writeWindow("", toFilter)}
                className="font-mono text-sm"
                aria-label="From"
              />
            </label>
            <label className="flex flex-col gap-1">
              <span className="text-overline uppercase tracking-wider font-medium text-ink-secondary">
                To
              </span>
              <Input
                type="datetime-local"
                icon={<Calendar className="w-4 h-4" />}
                value={isoToLocalInput(toFilter)}
                onChange={(e) => {
                  const iso = localInputToIso(e.target.value);
                  if (iso) writeWindow(fromFilter, iso);
                }}
                showClear
                onClear={() => writeWindow(fromFilter, "")}
                className="font-mono text-sm"
                aria-label="To"
              />
            </label>
          </div>
        ) : null}
      </div>

      {/* Body */}
      {query.isError ? (
        <div className="flex items-start gap-3 border-b border-border bg-error/10 px-4 py-3 text-small text-ink">
          <AlertTriangle className="mt-1 h-4 w-4 shrink-0 text-error" />
          <div className="flex-1">
            <p className="font-medium">Something went wrong</p>
            <p className="mt-1 break-words text-error">
              {extractErrorMessage(query.error)}
            </p>
          </div>
          <button
            type="button"
            onClick={() => query.refetch()}
            className="inline-flex h-8 items-center rounded-md border border-error px-3 text-small font-medium text-error transition duration-200 hover:-translate-y-px hover:bg-error/10 focus-visible:outline-none focus-visible:ring-[3px] focus-visible:ring-[rgba(99,102,241,0.12)]"
          >
            Retry
          </button>
        </div>
      ) : null}

      {/* Log Stream */}
      <div className="flex-1 overflow-auto bg-surface relative">
        {!enabled ? (
          <div className="py-24 text-center text-ink-secondary font-sans flex flex-col items-center justify-center">
            <Terminal className="w-12 h-12 mb-4 text-neutral" />
            <p className="font-display font-bold text-subhead tracking-[-0.03em] text-ink">No filters set</p>
            <p className="text-body mt-1">Type a project or Log ID to start.</p>
          </div>
        ) : filteredRows.length > 0 ? (
          <div className="min-w-[800px] flex flex-col font-mono text-small divide-y divide-border pb-8">
            {displayedRows.map((row, index) => {
              // Expand by composite key, not bare logid: one logid can
              // span many rows, so a logid-keyed toggle expands all of them.
              const rowId = rowKey(row, index);
              const isExpanded = expandedId === rowId;
              const timeStr = shortTime(row.timestamp);
              const detailsJson = syntheticPayload(row);
              return (
                <div
                  key={rowId}
                  id={`log-${rowId}`}
                  className={cn(
                    "group flex flex-col hover:bg-background transition-colors duration-200 cursor-pointer py-3 px-4",
                    isExpanded ? "bg-background" : "",
                  )}
                  onClick={() =>
                    updateParams("expandedId", isExpanded ? "" : rowId)
                  }
                >
                  {/* Header row */}
                  <div className="flex items-start gap-4">
                    <div className="flex items-center gap-3 w-44 flex-shrink-0 pt-1">
                      <span className="text-neutral text-caption leading-tight">
                        <span className="block">{timeStr.date}</span>
                        <span className="block">{timeStr.time}</span>
                      </span>
                      <LevelBadge level={row.level} />
                    </div>
                    <div className="flex-1 min-w-0 flex flex-col gap-2">
                      <div className="flex items-center gap-3 text-caption text-ink-secondary overflow-hidden">
                        <span
                          onClick={(e) => {
                            e.stopPropagation();
                            updateParams("project", row.project);
                          }}
                          className="font-medium text-primary flex items-center gap-2 bg-primary/10 hover:bg-primary hover:text-surface hover:border-primary cursor-pointer transition-colors duration-200 px-3 py-1 rounded border border-primary/20"
                          title="Filter by this project"
                        >
                          <Terminal className="w-3 h-3" /> {row.project}
                        </span>
                        {row.caller ? (
                          <span className="flex items-center gap-2 text-gray-600 truncate bg-gray-100 px-3 py-1 rounded border border-border">
                            <FileCode2 className="w-3 h-3" /> {row.caller}
                          </span>
                        ) : null}
                        <span
                          onClick={(e) => {
                            e.stopPropagation();
                            updateParams("logId", row.logid);
                          }}
                          className="flex items-center gap-2 text-gray-600 bg-gray-100 hover:bg-primary/10 hover:text-primary hover:border-primary cursor-pointer transition-colors duration-200 px-3 py-1 rounded border border-border"
                          title="Search for this Log ID"
                        >
                          <Fingerprint className="w-3 h-3" /> {row.logid}
                        </span>
                      </div>
                      <div
                        className={cn(
                          "font-sans text-body text-ink pr-8 mt-1",
                          !isExpanded
                            ? "truncate"
                            : "whitespace-normal break-words leading-relaxed",
                        )}
                      >
                        {row.message}
                      </div>
                    </div>
                    <div className="flex-shrink-0 pt-1 text-neutral group-hover:text-primary transition-colors duration-200">
                      {isExpanded ? (
                        <ChevronDown className="w-5 h-5" />
                      ) : (
                        <ChevronRight className="w-5 h-5" />
                      )}
                    </div>
                  </div>

                  <AnimatePresence>
                    {isExpanded ? (
                      <motion.div
                        initial={{ height: 0, opacity: 0 }}
                        animate={{ height: "auto", opacity: 1 }}
                        exit={{ height: 0, opacity: 0 }}
                        className="overflow-hidden"
                      >
                        <div
                          className="pl-48 pr-12 pt-4 pb-4"
                          onClick={(e) => e.stopPropagation()}
                        >
                          <div className="flex flex-col xl:flex-row gap-4">
                            <div className="xl:w-1/3 min-w-[200px] flex flex-col gap-4 bg-background border border-border rounded-lg p-4">
                              <div>
                                <div className="text-overline text-ink-secondary font-medium uppercase tracking-wider mb-1">
                                  Log ID
                                </div>
                                <div
                                  onClick={() => updateParams("logId", row.logid)}
                                  className="text-caption font-mono text-ink bg-surface hover:bg-primary/10 hover:text-primary hover:border-primary cursor-pointer transition-colors duration-200 border border-border px-3 py-2 rounded truncate"
                                  title="Search for this Log ID"
                                >
                                  {row.logid}
                                </div>
                              </div>
                              <div>
                                <div className="text-overline text-ink-secondary font-medium uppercase tracking-wider mb-1">
                                  Source File
                                </div>
                                <div className="text-caption font-mono text-ink bg-surface border border-border px-3 py-2 rounded truncate">
                                  {row.caller || "—"}
                                </div>
                              </div>
                              <div>
                                <div className="text-overline text-ink-secondary font-medium uppercase tracking-wider mb-1">
                                  Timestamp
                                </div>
                                <div className="text-caption font-mono text-ink bg-surface border border-border px-3 py-2 rounded truncate">
                                  {row.timestamp}
                                </div>
                              </div>
                            </div>
                            <div className="flex-1 bg-ink rounded-lg border border-border/20 relative flex flex-col max-h-64">
                              <div className="text-neutral text-overline uppercase tracking-wider px-4 py-3 border-b border-border/20 flex items-center gap-2 flex-shrink-0">
                                <FileCode2 className="w-3 h-3" /> Full Payload
                              </div>
                              <div className="p-4 overflow-y-auto flex-1 [&::-webkit-scrollbar-track]:bg-ink [&::-webkit-scrollbar-thumb]:bg-neutral [&::-webkit-scrollbar-thumb:hover]:bg-border">
                                <JsonHighlighter
                                  code={detailsJson}
                                  className="text-border text-caption"
                                />
                              </div>
                            </div>
                          </div>
                        </div>
                      </motion.div>
                    ) : null}
                  </AnimatePresence>
                </div>
              );
            })}
            {hasMoreDisplay ? (
              <div className="py-6 flex justify-center">
                <button
                  onClick={() => {
                    if (viewLoading) return;
                    setViewLoading(true);
                    setDisplayLimit((prev) => prev + DEFAULT_VIEW);
                  }}
                  disabled={viewLoading}
                  className="inline-flex h-[38px] items-center justify-center gap-2 rounded-md border border-border bg-transparent px-6 text-small font-medium text-ink font-sans transition duration-200 hover:-translate-y-px hover:bg-background focus-visible:outline-none focus-visible:ring-[3px] focus-visible:ring-[rgba(99,102,241,0.12)] disabled:opacity-50 disabled:hover:translate-y-0"
                >
                  <ChevronDown className="w-4 h-4" />
                  View More Logs
                </button>
              </div>
            ) : null}
            {hasMore && !hasMoreDisplay ? (
              <div className="py-4 flex justify-center">
                <button
                  onClick={loadMore}
                  disabled={query.isFetching}
                  className="inline-flex h-[38px] items-center justify-center gap-2 rounded-md border border-border bg-transparent px-6 text-small font-medium text-ink font-sans transition duration-200 hover:-translate-y-px hover:bg-background focus-visible:outline-none focus-visible:ring-[3px] focus-visible:ring-[rgba(99,102,241,0.12)] disabled:opacity-50 disabled:hover:translate-y-0"
                >
                  <ChevronDown className="w-4 h-4" />
                  {query.isFetching ? "Loading…" : `Load more from server (${rows.length} of ${totalCount})`}
                </button>
              </div>
            ) : null}
          </div>
        ) : (
          <div className="py-24 text-center text-ink-secondary font-sans flex flex-col items-center justify-center">
            <Terminal className="w-12 h-12 mb-4 text-neutral" />
            <p className="font-display font-bold text-subhead tracking-[-0.03em] text-ink">No logs found</p>
            <p className="text-body mt-1">Try adjusting your filters or search query.</p>
          </div>
        )}
      </div>

      {/* Footer status / reset */}
      {enabled ? (
        <div className="border-t border-border bg-background px-4 py-2 flex items-center justify-between text-caption text-ink-secondary">
          <span>
            {query.isFetching
              ? "Loading…"
              : query.isError
                ? "Query failed"
                : levelFilter
                  ? (
                    <>
                      Showing <strong className="text-ink font-medium">{filteredRows.length}</strong>{" "}
                      of <strong className="text-ink font-medium">{rows.length}</strong> loaded
                      (filtered; <strong className="text-ink font-medium">{totalCount}</strong> server total)
                    </>
                  )
                  : (
                    <>
                      Showing <strong className="text-ink font-medium">{filteredRows.length}</strong> of{" "}
                      <strong className="text-ink font-medium">{totalCount}</strong> result
                      {totalCount === 1 ? "" : "s"}
                    </>
                  )}
          </span>
          <button
            onClick={() => {
              reset();
              setSearchParams(new URLSearchParams(), { replace: true });
            }}
            className="inline-flex rounded-md text-caption text-ink-secondary hover:text-ink transition duration-200 hover:-translate-y-px focus-visible:outline-none focus-visible:ring-[3px] focus-visible:ring-[rgba(99,102,241,0.12)]"
          >
            Reset filters
          </button>
        </div>
      ) : null}
    </div>
  );
}