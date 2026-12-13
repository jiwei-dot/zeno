import { useEffect, useRef, useState } from "react";
import RFB from "@novnc/novnc/core/rfb";
import type { CursorVisual } from "../api/stream";

const SCREEN_W = 1280;
const SCREEN_H = 800;
const RETRY_MS = [1000, 2500, 5000];

const actionLabel: Record<string, string> = {
  move: "移动",
  open: "打开",
  snapshot: "快照",
  click: "点击",
  double_click: "双击",
  right_click: "右键",
  drag: "拖拽",
  scroll: "滚动",
  type: "输入",
  key: "按键",
  press: "按键",
  screenshot: "截图",
};

export function VncView({ takeover, cursor }: { takeover: boolean; cursor: CursorVisual | null }) {
  const stageRef = useRef<HTMLDivElement>(null);
  const targetRef = useRef<HTMLDivElement>(null);
  const rfbRef = useRef<RFB | null>(null);
  const takeoverRef = useRef(takeover);
  takeoverRef.current = takeover;
  const retryRef = useRef(0);
  const [connectSeq, setConnectSeq] = useState(0);
  const [status, setStatus] = useState<"connecting" | "connected" | "disconnected" | "error">("connecting");
  const [detail, setDetail] = useState("");
  const [point, setPoint] = useState<{ x: number; y: number } | null>(null);
  const [badge, setBadge] = useState("");
  const [cursorOn, setCursorOn] = useState(false);
  const [hud, setHud] = useState<string | null>(null);
  const [tap, setTap] = useState(false);
  const pointRef = useRef<{ x: number; y: number } | null>(null);
  const hideCursor = useRef<number | null>(null);
  const hideHud = useRef<number | null>(null);

  useEffect(() => {
    const target = targetRef.current;
    if (!target) return;
    let cancelled = false;
    const proto = window.location.protocol === "https:" ? "wss" : "ws";
    const url = `${proto}://${window.location.host}/ws/vnc`;
    let rfb: RFB;
    try {
      rfb = new RFB(target, url, { wsProtocols: ["binary"] });
    } catch (err) {
      setStatus("error");
      setDetail(err instanceof Error ? err.message : "无法连接桌面");
      return;
    }
    rfb.scaleViewport = true;
    rfb.resizeSession = false;
    rfb.background = "#090a0d";
    rfb.viewOnly = !takeoverRef.current;
    rfb.focusOnClick = takeoverRef.current;
    rfb.showDotCursor = takeoverRef.current;
    rfbRef.current = rfb;

    const onConnect = () => {
      if (cancelled) return;
      setStatus("connected");
      setDetail("");
      rfb.scaleViewport = true;
    };
    const onDisconnect = () => {
      if (cancelled) return;
      setStatus((prev) => (prev === "error" ? prev : "disconnected"));
    };
    rfb.addEventListener("connect", onConnect);
    rfb.addEventListener("disconnect", onDisconnect);
    return () => {
      cancelled = true;
      rfb.removeEventListener("connect", onConnect);
      rfb.removeEventListener("disconnect", onDisconnect);
      rfbRef.current = null;
      try {
        rfb.disconnect();
      } catch {
        /* socket already closed */
      }
      target.replaceChildren();
    };
  }, [connectSeq]);

  useEffect(() => {
    if (status === "connected") {
      retryRef.current = 0;
      return;
    }
    if (status !== "disconnected") return;
    if (retryRef.current >= RETRY_MS.length) return;
    const attempt = retryRef.current;
    const delay = RETRY_MS[attempt] ?? 5000;
    const timer = window.setTimeout(() => {
      retryRef.current = attempt + 1;
      setStatus("connecting");
      setConnectSeq((n) => n + 1);
    }, delay);
    return () => window.clearTimeout(timer);
  }, [status]);

  useEffect(() => {
    const rfb = rfbRef.current;
    if (!rfb) return;
    rfb.viewOnly = !takeover;
    rfb.focusOnClick = takeover;
    rfb.showDotCursor = takeover;
  }, [takeover]);

  useEffect(() => {
    return () => {
      if (hideCursor.current) window.clearTimeout(hideCursor.current);
      if (hideHud.current) window.clearTimeout(hideHud.current);
    };
  }, []);

  useEffect(() => {
    if (!cursor) return;
    if (cursor.action === "activity") {
      const text = cursor.label?.trim() || "处理中";
      setHud(text);
      if (hideHud.current) window.clearTimeout(hideHud.current);
      hideHud.current = window.setTimeout(() => setHud(null), 3500);
      return;
    }

    const destX = cursor.action === "drag" ? cursor.toX : cursor.x;
    const destY = cursor.action === "drag" ? cursor.toY : cursor.y;
    const namedMove =
      cursor.action === "move" ||
      cursor.action === "click" ||
      cursor.action === "double_click" ||
      cursor.action === "right_click" ||
      cursor.action === "drag";
    const hasDest = destX !== 0 || destY !== 0;
    if (namedMove || hasDest) {
      const next = place(stageRef.current, destX, destY);
      pointRef.current = next;
      setPoint(next);
      setHud(null);
      if (hideHud.current) window.clearTimeout(hideHud.current);
    } else if (!pointRef.current) {
      const text = cursorBadge(cursor);
      setHud(text);
      if (hideHud.current) window.clearTimeout(hideHud.current);
      hideHud.current = window.setTimeout(() => setHud(null), 3500);
    }

    setBadge(cursorBadge(cursor));
    setCursorOn(true);
    if (hideCursor.current) window.clearTimeout(hideCursor.current);
    hideCursor.current = window.setTimeout(() => setCursorOn(false), 4000);

    const clicking =
      cursor.action === "click" || cursor.action === "double_click" || cursor.action === "right_click";
    if (!clicking) return;
    setTap(true);
    const timer = window.setTimeout(() => setTap(false), 320);
    return () => window.clearTimeout(timer);
  }, [cursor]);

  function reconnect() {
    retryRef.current = 0;
    setDetail("");
    setStatus("connecting");
    setConnectSeq((n) => n + 1);
  }

  const veil =
    status === "connecting"
      ? "正在连接桌面…"
      : status === "error"
        ? detail || "桌面连接失败"
        : detail || "桌面已断开";

  return (
    <div className="vnc-stage" ref={stageRef}>
      <div className={takeover ? "vnc-target live" : "vnc-target"} ref={targetRef} />
      {point ? (
        <div
          className={["ai-cursor", tap ? "tap" : "", cursorOn ? "" : "faded"].filter(Boolean).join(" ")}
          style={{ transform: `translate(${point.x}px, ${point.y}px)` }}
        >
          <svg width="18" height="18" viewBox="0 0 18 18" aria-hidden="true">
            <path d="M2 1.5 L2 15 L6.2 11.2 L8.6 16.2 L11 15.2 L8.5 10.2 L14 10.2 Z" />
          </svg>
          <span>{badge}</span>
        </div>
      ) : null}
      {hud ? (
        <div className="vnc-hud" aria-live="polite">
          <i />
          <span>{hud}</span>
        </div>
      ) : null}
      {status !== "connected" ? (
        <div className="vnc-veil">
          <p>{veil}</p>
          {status === "disconnected" || status === "error" ? (
            <button type="button" className="btn" onClick={reconnect}>
              重新连接
            </button>
          ) : null}
        </div>
      ) : null}
    </div>
  );
}

function cursorBadge(cursor: CursorVisual): string {
  const verb = actionLabel[cursor.action] ?? cursor.action.replaceAll("_", " ");
  const extra = cursor.label?.trim();
  if (!extra || extra === verb) return verb;
  return `${verb} ${extra}`;
}

function place(stage: HTMLDivElement | null, x: number, y: number): { x: number; y: number } {
  if (!stage) return { x: 0, y: 0 };
  const canvas = stage.querySelector("canvas");
  const fbW = canvas && canvas.width > 0 ? canvas.width : SCREEN_W;
  const fbH = canvas && canvas.height > 0 ? canvas.height : SCREEN_H;
  if (!canvas) {
    return { x: (x / SCREEN_W) * stage.clientWidth, y: (y / SCREEN_H) * stage.clientHeight };
  }
  const stageRect = stage.getBoundingClientRect();
  const canvasRect = canvas.getBoundingClientRect();
  return {
    x: canvasRect.left - stageRect.left + (x / fbW) * canvasRect.width,
    y: canvasRect.top - stageRect.top + (y / fbH) * canvasRect.height,
  };
}
