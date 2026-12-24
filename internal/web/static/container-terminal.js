// <container-terminal> is a container session's terminal (UI-26): xterm.js,
// with its fit addon, which vendor.sh copies into vendor/, in the element's
// [data-screen]. As the page loads, it opens the WebSocket at its socket
// attribute, one of the UI's routes, which relays the API's session, of the
// subprotocol mylab.session.v1, and sends open: its command attribute, a
// JSON array of strings, with a TTY of the terminal's size. Then it sends
// what's typed, as stdin, 32 KiB a message at most, and a resize whenever
// the terminal's size changes, as the window's does, and it writes what the
// process writes. Leaving the page closes the WebSocket, which ends the
// session.
//
// The session's end, which the UI gives its notice, rendered, and as text,
// shows the notice in [data-notice], writes the text in the terminal, and
// shows Reconnect, [data-reconnect], a link that opens a new session. Its
// status, [data-status], which screen readers announce, says where it is,
// with the texts of its data-connecting, data-open, data-ended and
// data-lost attributes: the last for a WebSocket that closes without an
// end.
//
// The terminal takes every key, as a terminal must, Tab too, but Tab right
// after Escape, which moves the focus on, as in the code editor. Its colors
// are the design system's tokens, from app.css, in both themes, and its font
// is IBM Plex Mono. docs/GUIDE.md describes it.
import { Terminal } from "./vendor/xterm.js";
import { FitAddon } from "./vendor/xterm-addon-fit.js";

const subprotocol = "mylab.session.v1";
// The first byte of a binary message: stdin's channel, the browser's.
const stdin = 0x00;
// maxInput is the most stdin data that one message carries.
const maxInput = 32 * 1024;
// maxSize is the most columns and rows that a terminal may have.
const maxSize = 1000;
const fontSize = 14;

// tokens are the terminal's colors, by xterm.js's names, each a design
// token's. The others are xterm.js's own, which minimumContrastRatio
// lightens or darkens, as each token is, to 4.5:1 on the background.
const tokens = {
  background: "--color-field",
  foreground: "--color-fg",
  cursor: "--color-fg",
  cursorAccent: "--color-field",
  selectionBackground: "--color-line",
  red: "--color-danger",
  brightRed: "--color-danger",
  green: "--color-success",
  brightGreen: "--color-success",
  yellow: "--color-warning",
  brightYellow: "--color-warning",
  blue: "--color-accent",
  brightBlue: "--color-accent",
  cyan: "--color-info",
  brightCyan: "--color-info",
};

const encoder = new TextEncoder();

class ContainerTerminal extends HTMLElement {
  async connectedCallback() {
    if (this.terminal) {
      return;
    }
    this.statusText = this.querySelector("[data-status]");
    this.notice = this.querySelector("[data-notice]");
    this.reconnect = this.querySelector("[data-reconnect]");
    const screen = this.querySelector("[data-screen]");
    this.say(this.dataset.connecting);

    const { theme, font } = this.look();
    // xterm.js measures its cells as it opens, so the font loads first.
    try {
      await document.fonts.load(`${fontSize}px ${font}`);
    } catch {
      // It measures the fallback's.
    }
    const term = new Terminal({
      fontFamily: font,
      fontSize,
      lineHeight: 1.1,
      cursorBlink: true,
      scrollback: 5000,
      minimumContrastRatio: 4.5,
      theme,
    });
    this.terminal = term;
    const fit = new FitAddon();
    term.loadAddon(fit);
    term.open(screen);
    fit.fit();

    let escaped = false;
    term.attachCustomKeyEventHandler((e) => {
      if (e.type !== "keydown") {
        return true;
      }
      if (e.key === "Tab" && escaped && !e.ctrlKey && !e.altKey && !e.metaKey) {
        // The browser moves the focus on.
        escaped = false;
        return false;
      }
      escaped = e.key === "Escape";
      return true;
    });

    const url = new URL(this.getAttribute("socket"), location.href);
    url.protocol = url.protocol === "https:" ? "wss:" : "ws:";
    const ws = new WebSocket(url, subprotocol);
    ws.binaryType = "arraybuffer";
    this.ws = ws;
    ws.addEventListener("open", () => {
      const open = { type: "open", tty: true, cols: clamp(term.cols), rows: clamp(term.rows) };
      const command = parseCommand(this.getAttribute("command"));
      if (command) {
        open.command = command;
      }
      ws.send(JSON.stringify(open));
    });
    ws.addEventListener("message", (e) => this.receive(e.data));
    ws.addEventListener("close", () => this.lost());

    term.onData((data) => this.send(encoder.encode(data)));
    term.onBinary((data) => {
      const bytes = new Uint8Array(data.length);
      for (let i = 0; i < data.length; i++) {
        bytes[i] = data.charCodeAt(i) & 0xff;
      }
      this.send(bytes);
    });
    term.onResize(({ cols, rows }) => {
      if (ws.readyState === WebSocket.OPEN && !this.ended) {
        ws.send(JSON.stringify({ type: "resize", cols: clamp(cols), rows: clamp(rows) }));
      }
    });
    // The terminal fills its screen, whose size follows the window's.
    let pending = false;
    new ResizeObserver(() => {
      if (pending) {
        return;
      }
      pending = true;
      requestAnimationFrame(() => {
        pending = false;
        fit.fit();
      });
    }).observe(screen);
    // The system's theme changes the tokens' colors when the page follows
    // it.
    matchMedia("(prefers-color-scheme: dark)").addEventListener("change", () => {
      term.options.theme = this.look().theme;
    });
    // Leaving the page ends the session. A page that the browser restores
    // from its back-forward cache has no session.
    addEventListener("pagehide", () => ws.close(1000));
    addEventListener("pageshow", (e) => {
      if (e.persisted) {
        this.lost();
      }
    });
  }

  // look returns the terminal's theme, from the design tokens, as the page's
  // theme has them, and its font.
  look() {
    const probe = document.createElement("span");
    probe.hidden = true;
    this.append(probe);
    const theme = {};
    for (const [name, token] of Object.entries(tokens)) {
      probe.style.color = `var(${token})`;
      theme[name] = getComputedStyle(probe).color;
    }
    probe.style.fontFamily = "var(--font-mono)";
    const font = getComputedStyle(probe).fontFamily || "monospace";
    probe.remove();
    return { theme, font };
  }

  // receive handles a message of the session: output, which the terminal
  // writes, then started, and, last, end.
  receive(data) {
    if (typeof data !== "string") {
      const bytes = new Uint8Array(data);
      if (bytes.length > 1 && bytes[0] !== stdin) {
        this.terminal.write(bytes.subarray(1));
      }
      return;
    }
    let msg;
    try {
      msg = JSON.parse(data);
    } catch {
      return;
    }
    if (msg.type === "started") {
      this.say(this.dataset.open);
      this.terminal.focus();
    } else if (msg.type === "end") {
      this.finish(this.dataset.ended, msg.text);
      // The UI rendered the notice, which templ escaped.
      if (typeof msg.notice === "string") {
        this.notice.innerHTML = msg.notice;
      }
      this.ws.close(1000);
    }
  }

  // send sends stdin data, a message of maxInput bytes at most each, once
  // the session is open, and until it ends.
  send(bytes) {
    if (this.ws.readyState !== WebSocket.OPEN || this.ended) {
      return;
    }
    for (let i = 0; i < bytes.length; i += maxInput) {
      const chunk = bytes.subarray(i, i + maxInput);
      const frame = new Uint8Array(chunk.length + 1);
      frame[0] = stdin;
      frame.set(chunk, 1);
      this.ws.send(frame);
    }
  }

  // lost ends a terminal whose WebSocket closed without the session's end.
  lost() {
    if (!this.ended) {
      this.finish(this.dataset.lost, this.dataset.lost);
    }
  }

  // finish ends the terminal: its status says status, it writes text, dim,
  // after the output, takes no more input, and Reconnect shows.
  finish(status, text) {
    this.ended = true;
    this.say(status);
    if (text) {
      this.terminal.write(`\r\n\x1b[2m${text}\x1b[0m\r\n`);
    }
    this.terminal.options.disableStdin = true;
    this.terminal.options.cursorBlink = false;
    this.reconnect.hidden = false;
  }

  say(text) {
    this.statusText.textContent = text || "";
  }
}

// parseCommand returns the command attribute's strings, or null for none,
// which opens the API's default, /bin/sh.
function parseCommand(attr) {
  try {
    const command = JSON.parse(attr || "null");
    if (Array.isArray(command) && command.length > 0 && command.every((s) => typeof s === "string")) {
      return command;
    }
  } catch {
    // The API's default.
  }
  return null;
}

function clamp(n) {
  return Math.min(Math.max(1, n), maxSize);
}

customElements.define("container-terminal", ContainerTerminal);
