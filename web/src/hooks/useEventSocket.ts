import { useEffect, useRef } from "react";
import type { WsEvent } from "../api/types";

export function useEventSocket(onEvent: (ev: WsEvent) => void): void {
  const handler = useRef(onEvent);
  handler.current = onEvent;

  useEffect(() => {
    let ws: WebSocket | null = null;
    let stopped = false;
    let timer = 0;
    let attempt = 0;

    const connect = () => {
      const proto = window.location.protocol === "https:" ? "wss" : "ws";
      ws = new WebSocket(`${proto}://${window.location.host}/ws/events`);
      ws.onopen = () => {
        attempt = 0;
      };
      ws.onmessage = (msg) => {
        if (typeof msg.data !== "string") return;
        try {
          handler.current(JSON.parse(msg.data) as WsEvent);
        } catch {
          /* ignore malformed frames */
        }
      };
      ws.onclose = () => {
        if (stopped) return;
        const delay = Math.min(8000, 400 * 2 ** attempt);
        attempt += 1;
        timer = window.setTimeout(connect, delay);
      };
    };

    connect();
    return () => {
      stopped = true;
      window.clearTimeout(timer);
      ws?.close();
    };
  }, []);
}
