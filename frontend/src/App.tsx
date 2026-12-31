import { BrowserRouter, Navigate, Route, Routes } from "react-router-dom";
import { QueryPage } from "./pages/QueryPage";

// The Logging component is the entire app — no header/nav chrome.
// The outer wrapper provides page height (the log panel is h-full) and
// padding so the card isn't flush against the viewport edges; the inner
// wrapper caps the content at max-w-7xl (1280px) like the config_store
// Layout.
export function App() {
  return (
    <BrowserRouter>
      <div className="min-h-screen bg-background text-ink font-sans">
        <div className="h-screen p-6">
          <div className="h-full max-w-7xl mx-auto">
            <Routes>
              <Route path="/" element={<QueryPage />} />
              <Route path="logs" element={<QueryPage />} />
              <Route path="query" element={<QueryPage />} />
              <Route path="*" element={<Navigate to="/" replace />} />
            </Routes>
          </div>
        </div>
      </div>
    </BrowserRouter>
  );
}