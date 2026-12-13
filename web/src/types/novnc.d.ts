declare module "@novnc/novnc/core/rfb" {
  export interface RFBOptions {
    shared?: boolean;
    credentials?: { username?: string; password?: string; target?: string };
    repeaterID?: string;
    wsProtocols?: string[];
  }

  export default class RFB extends EventTarget {
    constructor(target: HTMLElement, urlOrChannel: string | WebSocket, options?: RFBOptions);
    viewOnly: boolean;
    focusOnClick: boolean;
    scaleViewport: boolean;
    resizeSession: boolean;
    clipViewport: boolean;
    dragViewport: boolean;
    background: string;
    showDotCursor: boolean;
    disconnect(): void;
    focus(): void;
    blur(): void;
  }
}

declare module "@novnc/novnc/lib/rfb.js" {
  import RFB from "@novnc/novnc/core/rfb";
  export default RFB;
}
