import { isEngine, type EngineKind } from "../api/types";

const labels: Record<EngineKind, string> = {
  claude: "claude",
  codex: "codex",
  antigravity: "antigravity",
  grok: "grok",
};

export function EngineBadge({ engine }: { engine?: string }) {
  if (!isEngine(engine)) return null;
  return <span className={`badge engine-${engine}`}>{labels[engine]}</span>;
}
