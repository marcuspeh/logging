// Wire types mirroring the backend's HTTP responses (see backend/internal/api).
// Keep these in sync with query.go / server.go.

export type Level = "DEBUG" | "INFO" | "WARN" | "ERROR" | "FATAL";

export const LEVELS: Level[] = ["DEBUG", "INFO", "WARN", "ERROR", "FATAL"];

// One row in /query results.
export interface LogRow {
  timestamp: string; // RFC3339 UTC
  project: string;
  logid: string;
  level: Level;
  message: string;
  caller: string;
}

// /query response envelope.
export interface LogQueryResponse {
  count: number;
  results: LogRow[];
}

// /files response (kept here for future Projects page; not consumed yet).
export interface LogFile {
  file: string;
  started: string;
  ended: string;
  row_count: number;
  projects: string[];
  size_bytes: number;
}

// /projects response — sorted, deduplicated set of project names across
// all loaded index entries. Used to populate the project autocomplete.
export type ProjectsResponse = string[];

// Parameters accepted by /query (see parseQuery in server.go).
export interface QueryParams {
  project?: string;
  logid?: string;
  level?: Level;
  // Keyword is a free-text expression matched against the log message.
  // Adjacent terms are AND-ed; "OR" separates alternatives; quoted text
  // is a literal phrase. See backend/internal/api/keyword.go.
  q?: string;
  from?: string; // RFC3339
  to?: string;   // RFC3339
  limit?: number;
  offset?: number;
  order?: "asc" | "desc";
}
