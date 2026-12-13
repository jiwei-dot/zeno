import { useEffect, useRef, useState, type CSSProperties, type ReactNode } from "react";
import { Check, Copy } from "lucide-react";
import { splitFences } from "../lib/format";

export function RichText({ text, streaming }: { text: string; streaming?: boolean }) {
  const blocks = splitFences(text);
  return (
    <div className="rich">
      {blocks.map((block, index) => {
        const last = index === blocks.length - 1;
        if (block.kind === "code") {
          return <CodeBlock key={index} lang={block.lang} text={block.text} />;
        }
        return (
          <MarkdownChunk key={index} text={block.text} caret={Boolean(streaming && last)} />
        );
      })}
      {streaming && blocks.length === 0 ? <span className="caret" aria-hidden="true" /> : null}
      {streaming && blocks.length > 0 && blocks[blocks.length - 1]?.kind === "code" ? (
        <span className="caret" aria-hidden="true" />
      ) : null}
    </div>
  );
}

function CodeBlock({ lang, text }: { lang: string; text: string }) {
  const body = text.replace(/\n$/, "");
  const { copied, copy } = useCopyFlash();
  return (
    <div className="codeblock">
      <div className="codehead">
        <span className="codelang">{lang || "text"}</span>
        <button
          type="button"
          className={copied ? "copy-btn on" : "copy-btn"}
          aria-label={copied ? "已复制" : "复制代码"}
          onClick={() => void copy(body)}
        >
          {copied ? <Check size={12} /> : <Copy size={12} />}
          {copied ? "已复制" : "复制"}
        </button>
      </div>
      <pre>
        <code>{body}</code>
      </pre>
    </div>
  );
}

function MarkdownChunk({ text, caret }: { text: string; caret: boolean }) {
  return <>{renderMarkdown(text, caret)}</>;
}

function renderMarkdown(text: string, caret: boolean): ReactNode[] {
  const lines = text.replace(/\r\n/g, "\n").split("\n");
  const nodes: ReactNode[] = [];
  let i = 0;
  let key = 0;
  let placed = false;

  const trail = (from: number) => {
    for (let j = from; j < lines.length; j += 1) {
      if (lines[j].trim() !== "") return false;
    }
    return true;
  };

  while (i < lines.length) {
    const line = lines[i];
    if (line.trim() === "") {
      i += 1;
      continue;
    }

    if (isRule(line)) {
      nodes.push(<hr key={key++} className="rule" />);
      i += 1;
      continue;
    }

    const heading = /^(#{1,3})\s+(\S.*)$/.exec(line);
    if (heading) {
      const level = heading[1].length;
      const content = renderInline(heading[2].trim());
      const className = `md-h md-h${level}`;
      if (level === 1) nodes.push(<h1 key={key++} className={className}>{content}</h1>);
      else if (level === 2) nodes.push(<h2 key={key++} className={className}>{content}</h2>);
      else nodes.push(<h3 key={key++} className={className}>{content}</h3>);
      i += 1;
      continue;
    }

    if (/^>\s?/.test(line)) {
      const buf: string[] = [];
      while (i < lines.length && /^>\s?/.test(lines[i])) {
        buf.push(lines[i].replace(/^>\s?/, ""));
        i += 1;
      }
      nodes.push(
        <blockquote key={key++} className="quote">
          {renderInline(buf.join("\n"))}
        </blockquote>,
      );
      continue;
    }

    if (/^[-*]\s+\S/.test(line)) {
      const items: string[] = [];
      while (i < lines.length && /^[-*]\s+\S/.test(lines[i])) {
        items.push(lines[i].replace(/^[-*]\s+/, ""));
        i += 1;
      }
      nodes.push(
        <ul key={key++} className="md-list">
          {items.map((item, index) => (
            <li key={index}>{renderInline(item)}</li>
          ))}
        </ul>,
      );
      continue;
    }

    if (/^\d+[.)]\s+\S/.test(line)) {
      const items: string[] = [];
      while (i < lines.length && /^\d+[.)]\s+\S/.test(lines[i])) {
        items.push(lines[i].replace(/^\d+[.)]\s+/, ""));
        i += 1;
      }
      nodes.push(
        <ol key={key++} className="md-list">
          {items.map((item, index) => (
            <li key={index}>{renderInline(item)}</li>
          ))}
        </ol>,
      );
      continue;
    }

    if (isTableStart(lines, i)) {
      const header = splitTableRow(lines[i]) ?? [];
      const aligns = separatorCells(lines[i + 1]) ?? [];
      i += 2;
      const body: string[][] = [];
      while (i < lines.length && lines[i].trim() !== "" && !separatorCells(lines[i])) {
        const row = splitTableRow(lines[i]);
        if (!row) break;
        body.push(row);
        i += 1;
      }
      nodes.push(
        <div key={key++} className="md-table-wrap">
          <table className="md-table">
            <thead>
              <tr>
                {header.map((cell, index) => (
                  <th key={index} style={alignStyle(aligns[index])}>
                    {renderInline(cell)}
                  </th>
                ))}
              </tr>
            </thead>
            <tbody>
              {body.map((row, rowIndex) => (
                <tr key={rowIndex}>
                  {header.map((_, index) => (
                    <td key={index} style={alignStyle(aligns[index])}>
                      {renderInline(row[index] ?? "")}
                    </td>
                  ))}
                </tr>
              ))}
            </tbody>
          </table>
        </div>,
      );
      continue;
    }

    const buf: string[] = [];
    while (i < lines.length && lines[i].trim() !== "" && !isBlockStart(lines[i]) && !isTableStart(lines, i)) {
      buf.push(lines[i]);
      i += 1;
    }
    const showCaret = caret && trail(i);
    if (showCaret) placed = true;
    nodes.push(
      <p key={key++} className="prose">
        {renderInline(buf.join("\n"))}
        {showCaret ? <span className="caret" aria-hidden="true" /> : null}
      </p>,
    );
  }

  if (caret && !placed) {
    nodes.push(<span key="caret" className="caret" aria-hidden="true" />);
  }
  return nodes;
}

function isRule(line: string): boolean {
  return /^(-{3,}|\*{3,}|_{3,})\s*$/.test(line.trim());
}

function splitTableRow(line: string): string[] | null {
  const trimmed = line.trim();
  if (!trimmed.includes("|")) return null;
  let body = trimmed;
  if (body.startsWith("|")) body = body.slice(1);
  if (body.endsWith("|")) body = body.slice(0, -1);
  return body.split("|").map((cell) => cell.trim());
}

function separatorCells(line: string): Array<"left" | "center" | "right" | undefined> | null {
  const cells = splitTableRow(line);
  if (!cells || cells.length === 0) return null;
  const aligns: Array<"left" | "center" | "right" | undefined> = [];
  for (const cell of cells) {
    if (!/^:?-{3,}:?$/.test(cell)) return null;
    const left = cell.startsWith(":");
    const right = cell.endsWith(":");
    if (left && right) aligns.push("center");
    else if (right) aligns.push("right");
    else if (left) aligns.push("left");
    else aligns.push(undefined);
  }
  return aligns;
}

function isTableStart(lines: string[], index: number): boolean {
  if (index + 1 >= lines.length) return false;
  const header = splitTableRow(lines[index]);
  const aligns = separatorCells(lines[index + 1]);
  return Boolean(header && header.length > 0 && aligns && aligns.length > 0);
}

function alignStyle(align: "left" | "center" | "right" | undefined): CSSProperties | undefined {
  if (!align) return undefined;
  return { textAlign: align };
}

function isBlockStart(line: string): boolean {
  if (isRule(line)) return true;
  if (/^#{1,3}\s+\S/.test(line)) return true;
  if (/^>\s?/.test(line)) return true;
  if (/^[-*]\s+\S/.test(line)) return true;
  if (/^\d+[.)]\s+\S/.test(line)) return true;
  return false;
}

function renderInline(text: string): ReactNode[] {
  const nodes: ReactNode[] = [];
  let key = 0;
  let i = 0;
  let plainStart = 0;

  const pushPlain = (end: number) => {
    if (end > plainStart) {
      nodes.push(<span key={key++}>{text.slice(plainStart, end)}</span>);
    }
  };

  while (i < text.length) {
    if (text[i] === "`") {
      const end = text.indexOf("`", i + 1);
      if (end > i + 1 && !text.slice(i + 1, end).includes("\n")) {
        pushPlain(i);
        nodes.push(
          <code key={key++} className="inline-code">
            {text.slice(i + 1, end)}
          </code>,
        );
        i = end + 1;
        plainStart = i;
        continue;
      }
    }

    if (text.startsWith("**", i)) {
      const end = text.indexOf("**", i + 2);
      if (end > i + 2) {
        const inner = text.slice(i + 2, end);
        if (isWrapped(inner)) {
          pushPlain(i);
          nodes.push(<strong key={key++}>{renderInline(inner)}</strong>);
          i = end + 2;
          plainStart = i;
          continue;
        }
      }
    }

    if (text[i] === "*" && text[i + 1] !== "*") {
      const end = text.indexOf("*", i + 1);
      if (end > i + 1) {
        const inner = text.slice(i + 1, end);
        if (isWrapped(inner) && !inner.includes("*")) {
          pushPlain(i);
          nodes.push(<em key={key++}>{renderInline(inner)}</em>);
          i = end + 1;
          plainStart = i;
          continue;
        }
      }
    }

    if (text[i] === "[") {
      const match = /^\[([^\]\n]+)\]\((https?:\/\/[^\s)]+)\)/.exec(text.slice(i));
      if (match) {
        const href = safeHref(match[2]);
        if (href) {
          pushPlain(i);
          nodes.push(
            <a key={key++} href={href} target="_blank" rel="noreferrer">
              {match[1]}
            </a>,
          );
          i += match[0].length;
          plainStart = i;
          continue;
        }
      }
    }

    i += 1;
  }

  pushPlain(text.length);
  return nodes;
}

function isWrapped(inner: string): boolean {
  return inner.length > 0 && !inner.includes("\n") && !/^\s|\s$/.test(inner);
}

function safeHref(raw: string): string | null {
  try {
    const url = new URL(raw);
    if (url.protocol !== "http:" && url.protocol !== "https:") return null;
    return url.href;
  } catch {
    return null;
  }
}

function useCopyFlash() {
  const [copied, setCopied] = useState(false);
  const timer = useRef<number | null>(null);

  useEffect(
    () => () => {
      if (timer.current != null) window.clearTimeout(timer.current);
    },
    [],
  );

  async function copy(value: string) {
    try {
      await navigator.clipboard.writeText(value);
      setCopied(true);
      if (timer.current != null) window.clearTimeout(timer.current);
      timer.current = window.setTimeout(() => setCopied(false), 1400);
    } catch {
      setCopied(false);
    }
  }

  return { copied, copy };
}
