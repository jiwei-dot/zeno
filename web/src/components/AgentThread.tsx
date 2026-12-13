import { useMemo, useRef } from "react";
import {
  AssistantRuntimeProvider,
  AuiConfig,
  Suggestions,
  useExternalStoreRuntime,
  type AppendMessage,
  type AttachmentAdapter,
  type ThreadMessageLike,
} from "@assistant-ui/react";
import { Thread } from "@/components/assistant-ui/elements/thread.aui";
import type { Attachment, ThreadItem } from "../api/types";
import { displayBlocks } from "../lib/agui";

const suggestions = Suggestions([
  "查看 /workspace 里有哪些文件",
  "打开 Chrome 访问示例网页并截图",
  "在 /workspace 创建一个小网页项目",
]);

const threadConfig = AuiConfig({ suggestions });

export function AgentThread({
  items,
  running,
  onSend,
  onAbort,
  onUpload,
}: {
  items: ThreadItem[];
  running: boolean;
  onSend: (message: string, attachments: Attachment[]) => Promise<void>;
  onAbort: () => Promise<void>;
  onUpload: (file: File) => Promise<Attachment>;
}) {
  const uploaded = useRef(new Map<string, Attachment>());
  const sendRef = useRef(onSend);
  const abortRef = useRef(onAbort);
  const uploadRef = useRef(onUpload);
  sendRef.current = onSend;
  abortRef.current = onAbort;
  uploadRef.current = onUpload;

  const attachmentAdapter = useMemo<AttachmentAdapter>(
    () => ({
      accept: "*/*",
      async add({ file }) {
        return {
          id: crypto.randomUUID(),
          type: file.type.startsWith("image/") ? "image" : "file",
          name: file.name,
          contentType: file.type || "application/octet-stream",
          file,
          status: { type: "requires-action", reason: "composer-send" },
        };
      },
      async send(attachment) {
        const saved = await uploadRef.current(attachment.file);
        uploaded.current.set(attachment.id, saved);
        return {
          id: attachment.id,
          type: attachment.type,
          name: attachment.name,
          contentType: attachment.contentType,
          status: { type: "complete" },
          content: [
            {
              type: "file" as const,
              filename: attachment.name,
              mimeType: attachment.contentType ?? "application/octet-stream",
              data: "",
            },
          ],
        };
      },
      async remove(attachment) {
        uploaded.current.delete(attachment.id);
      },
    }),
    [],
  );

  const runtime = useExternalStoreRuntime({
    isRunning: running,
    messages: items,
    convertMessage,
    adapters: { attachments: attachmentAdapter },
    onNew: async (message: AppendMessage) => {
      const text = textOf(message);
      const files = (message.attachments ?? [])
        .map((attachment) => uploaded.current.get(attachment.id))
        .filter((file): file is Attachment => file != null);
      await sendRef.current(text, files);
    },
    onCancel: async () => {
      await abortRef.current();
    },
  });

  return (
    <div className="agent-thread">
      <AssistantRuntimeProvider runtime={runtime} config={threadConfig}>
        <Thread autoFocus={false} />
      </AssistantRuntimeProvider>
    </div>
  );
}

function convertMessage(item: ThreadItem): ThreadMessageLike {
  if (item.role === "user") {
    return {
      id: item.id,
      role: "user",
      createdAt: new Date(item.created_at),
      content: [{ type: "text", text: item.text ?? "" }],
    };
  }
  const content: Extract<ThreadMessageLike["content"], readonly unknown[]>[number][] = [];
  for (const block of displayBlocks(item)) {
    if (block.kind === "thinking" && block.text) {
      content.push({ type: "reasoning", text: block.text });
    } else if (block.kind === "text" && block.text) {
      content.push({ type: "text", text: block.text });
    } else if (block.kind === "tool" && block.step_id) {
      const step = (item.steps ?? []).find((itemStep) => itemStep.id === block.step_id);
      if (!step) continue;
      content.push({
        type: "tool-call",
        toolCallId: step.id,
        toolName: step.name,
        argsText: typeof step.args === "string" ? step.args : JSON.stringify(step.args ?? {}),
        result: step.output,
        isError: step.is_error,
      });
    }
  }
  if (content.length === 0 && item.status === "running") {
    content.push({ type: "text", text: "" });
  }
  return {
    id: item.id,
    role: "assistant",
    createdAt: new Date(item.created_at),
    content,
    status: assistantStatus(item),
  };
}

function assistantStatus(item: ThreadItem): ThreadMessageLike["status"] {
  if (item.status === "running") return { type: "running" };
  if (item.status === "failed") return { type: "incomplete", reason: "error", error: item.error };
  if (item.status === "stopped") return { type: "incomplete", reason: "cancelled" };
  return { type: "complete", reason: "stop" };
}

function textOf(message: AppendMessage): string {
  if (typeof message.content === "string") return message.content;
  return message.content.flatMap((part) => (part.type === "text" ? [part.text] : [])).join("");
}

