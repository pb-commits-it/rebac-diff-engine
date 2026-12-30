#!/usr/bin/env node
/**
 * Portable zero-dependency headless Chrome verifier for rebac-diff-engine SVG plates.
 * Verifies:
 *  - Strict XML 1.0 parse via DOMParser (image/svg+xml), zero <parsererror>, <metadata> present
 *  - Embedded base64 WOFF2 fonts load (Inter Tight, Plate Mono, Instrument Serif)
 *  - Every <text> element has >= 8% horizontal headroom inside its declared data-box-width
 *  - Zero clipping past viewBox frame & zero overlapping <text> bounding boxes
 *  - 0px horizontal overflow at 390, 600, 1120, 1170, and 1440 px viewports
 *
 * Usage:
 *   node scripts/verify_plates.mjs [--chrome /usr/bin/google-chrome] [--out-dir /tmp/shots]
 */

import { spawn } from "node:child_process";
import fs from "node:fs";
import http from "node:http";
import os from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const ROOT = path.resolve(__dirname, "..");
const ASSETS = path.join(ROOT, "assets");

const PLATES = [
  "architecture-plate.svg",
  "architecture-plate-dark.svg",
  "benchmark-diff-plate.svg",
  "benchmark-diff-plate-dark.svg",
];

const VIEWPORTS = [
  { w: 390, h: 844 },
  { w: 600, h: 800 },
  { w: 1120, h: 700 },
  { w: 1170, h: 800 },
  { w: 1440, h: 900 },
];

const EXPECTED_FONTS = ["Inter Tight", "Plate Mono", "Instrument Serif"];
const MIN_HEADROOM = 0.08;

function parseArgs(argv) {
  let chrome = process.env.CHROME_BIN || "";
  let outDir = "";
  for (let i = 0; i < argv.length; i++) {
    if (argv[i] === "--chrome" && argv[i + 1]) {
      chrome = argv[++i];
    } else if (argv[i] === "--out-dir" && argv[i + 1]) {
      outDir = argv[++i];
    }
  }
  if (!chrome) {
    for (const cand of [
      "/usr/bin/google-chrome",
      "/usr/bin/chromium",
      "/usr/bin/chromium-browser",
      "/opt/google/chrome/chrome",
    ]) {
      if (fs.existsSync(cand)) {
        chrome = cand;
        break;
      }
    }
  }
  return { chrome, outDir };
}

function startStaticServer() {
  return new Promise((resolve) => {
    const server = http.createServer((req, res) => {
      const url = new URL(req.url, "http://127.0.0.1");
      if (url.pathname === "/view") {
        const file = url.searchParams.get("file") || "";
        if (!PLATES.includes(file)) {
          res.writeHead(404);
          res.end("not found");
          return;
        }
        const svgContent = fs.readFileSync(path.join(ASSETS, file), "utf8");
        const bg = file.includes("-dark") ? "#0A1834" : "#EDEBE6";
        const html = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<style>
  html, body { margin: 0; padding: 0; background: ${bg}; }
  svg { display: block; width: 100%; max-width: 1120px; height: auto; margin: 0 auto; }
</style>
</head>
<body>${svgContent}</body>
</html>`;
        res.writeHead(200, { "Content-Type": "text/html; charset=utf-8" });
        res.end(html);
        return;
      }
      res.writeHead(404);
      res.end("not found");
    });
    server.listen(0, "127.0.0.1", () => {
      const addr = server.address();
      resolve({ server, port: addr.port });
    });
  });
}

async function launchChrome(chromeBin, userDataDir) {
  const args = [
    "--headless=new",
    "--no-sandbox",
    "--disable-gpu",
    "--disable-dev-shm-usage",
    "--password-store=basic",
    "--remote-debugging-port=0",
    `--user-data-dir=${userDataDir}`,
    "about:blank",
  ];
  const proc = spawn(chromeBin, args, {
    stdio: ["ignore", "pipe", "pipe"],
    env: { ...process.env, TMPDIR: "/tmp" },
  });
  let stderrBuf = "";
  const wsUrl = await new Promise((resolve, reject) => {
    const timer = setTimeout(() => reject(new Error(`Chrome startup timeout: ${stderrBuf}`)), 20000);
    proc.stderr.on("data", (chunk) => {
      stderrBuf += chunk.toString("utf8");
      const m = stderrBuf.match(/DevTools listening on (ws:\/\/[^\s]+)/);
      if (m) {
        clearTimeout(timer);
        resolve(m[1]);
      }
    });
    proc.on("exit", (code) => {
      clearTimeout(timer);
      reject(new Error(`Chrome exited early (${code}): ${stderrBuf}`));
    });
  });
  return { proc, wsUrl };
}

class CDPClient {
  constructor(ws) {
    this.ws = ws;
    this.id = 0;
    this.pending = new Map();
    this.events = [];
    ws.addEventListener("message", (ev) => {
      const msg = JSON.parse(ev.data.toString());
      if (msg.id && this.pending.has(msg.id)) {
        const { resolve, reject } = this.pending.get(msg.id);
        this.pending.delete(msg.id);
        if (msg.error) reject(new Error(msg.error.message));
        else resolve(msg.result);
      } else if (msg.method) {
        this.events.push(msg);
      }
    });
  }
  send(method, params = {}, sessionId) {
    return new Promise((resolve, reject) => {
      const id = ++this.id;
      this.pending.set(id, { resolve, reject });
      const payload = { id, method, params };
      if (sessionId) payload.sessionId = sessionId;
      this.ws.send(JSON.stringify(payload));
    });
  }
}

async function connectWS(url) {
  return new Promise((resolve, reject) => {
    const ws = new WebSocket(url);
    ws.addEventListener("open", () => resolve(new CDPClient(ws)));
    ws.addEventListener("error", (err) => reject(err));
  });
}

async function main() {
  const { chrome, outDir } = parseArgs(process.argv.slice(2));
  if (!chrome || !fs.existsSync(chrome)) {
    console.error("ERROR: headless Chrome/Chromium binary not found; pass --chrome or CHROME_BIN");
    process.exit(2);
  }
  if (outDir) fs.mkdirSync(outDir, { recursive: true });

  const { server, port } = await startStaticServer();
  const baseTmp = fs.existsSync("/tmp") ? "/tmp" : os.tmpdir();
  const userDataDir = fs.mkdtempSync(path.join(baseTmp, "rc-"));
  let proc = null;
  let failures = 0;

  try {
    const launched = await launchChrome(chrome, userDataDir);
    proc = launched.proc;
    const cdp = await connectWS(launched.wsUrl);
    const { targetId } = await cdp.send("Target.createTarget", { url: "about:blank" });
    const { sessionId } = await cdp.send("Target.attachToTarget", { targetId, flatten: true });
    await cdp.send("Page.enable", {}, sessionId);
    await cdp.send("Runtime.enable", {}, sessionId);

    // Upfront strict XML 1.0 + <metadata> verification via headless Chrome DOMParser
    for (const plate of PLATES) {
      const svgRaw = fs.readFileSync(path.join(ASSETS, plate), "utf8");
      const xmlRes = await cdp.send(
        "Runtime.evaluate",
        {
          returnByValue: true,
          expression: `(() => {
            const raw = ${JSON.stringify(svgRaw)};
            const doc = new DOMParser().parseFromString(raw, "image/svg+xml");
            const parseErr = doc.querySelector("parsererror") || doc.getElementsByTagName("parsererror")[0];
            const rootTag = doc.documentElement ? doc.documentElement.tagName.toLowerCase() : "";
            const meta = doc.querySelector("metadata");
            const metaText = meta ? meta.textContent : "";
            return {
              hasParseError: Boolean(parseErr),
              parseErrorText: parseErr ? parseErr.textContent.trim().slice(0, 240) : "",
              rootTag,
              hasMetadata: Boolean(meta),
              hasOFLNotice: metaText.includes("SIL Open Font License 1.1"),
            };
          })()`,
        },
        sessionId
      );
      const xr = xmlRes.result.value;
      if (xr.hasParseError || xr.rootTag !== "svg" || !xr.hasMetadata || !xr.hasOFLNotice) {
        failures++;
        console.error(`FAIL XML ${plate}:`, JSON.stringify(xr));
      } else {
        console.log(`PASS XML ${plate} (strict image/svg+xml DOMParser, <metadata> OFL 1.1 verified)`);
      }
    }

    for (const plate of PLATES) {
      for (const vp of VIEWPORTS) {
        await cdp.send(
          "Emulation.setDeviceMetricsOverride",
          { width: vp.w, height: vp.h, deviceScaleFactor: 2, mobile: vp.w <= 480 },
          sessionId
        );
        const targetUrl = `http://127.0.0.1:${port}/view?file=${encodeURIComponent(plate)}`;
        await cdp.send("Page.navigate", { url: targetUrl }, sessionId);
        // Wait for fonts & layout readiness
        const evalRes = await cdp.send(
          "Runtime.evaluate",
          {
            awaitPromise: true,
            returnByValue: true,
            expression: `(async () => {
              await new Promise(r => {
                if (document.readyState === "complete") r();
                else window.addEventListener("load", r, { once: true });
              });
              await document.fonts.ready;
              const loadedFonts = [...document.fonts].filter(f => f.status === "loaded").map(f => f.family.replace(/^["']|["']$/g, ""));
              const svg = document.querySelector("svg");
              const vb = svg.viewBox.baseVal;
              const overflowX = document.documentElement.scrollWidth - window.innerWidth;
              const textIssues = [];
              const boxes = [];
              for (const el of svg.querySelectorAll("text")) {
                const bb = el.getBBox();
                const txt = el.textContent.trim();
                const boxW = parseFloat(el.getAttribute("data-box-width") || "0");
                if (bb.x < 16 || bb.x + bb.width > vb.width - 16 || bb.y < 16 || bb.y + bb.height > vb.height - 16) {
                  textIssues.push({ type: "frame_clip", txt, x: bb.x, y: bb.y, w: bb.width, h: bb.height });
                }
                if (boxW > 0) {
                  const headroom = (boxW - bb.width) / boxW;
                  if (headroom < ${MIN_HEADROOM}) {
                    textIssues.push({ type: "headroom", txt, width: +bb.width.toFixed(1), boxW, headroom: +(headroom * 100).toFixed(1) });
                  }
                }
                boxes.push({ txt, x: bb.x, y: bb.y, r: bb.x + bb.width, b: bb.y + bb.height });
              }
              const overlaps = [];
              for (let i = 0; i < boxes.length; i++) {
                for (let j = i + 1; j < boxes.length; j++) {
                  const a = boxes[i], b = boxes[j];
                  if (a.x < b.r - 1 && a.r > b.x + 1 && a.y < b.b - 1 && a.b > b.y + 1) {
                    overlaps.push([a.txt, b.txt]);
                  }
                }
              }
              return { loadedFonts: [...new Set(loadedFonts)], overflowX, textCount: boxes.length, textIssues, overlaps };
            })()`,
          },
          sessionId
        );

        const r = evalRes.result.value;
        const missingFonts = EXPECTED_FONTS.filter((f) => !r.loadedFonts.includes(f));
        const ok =
          missingFonts.length === 0 &&
          r.overflowX <= 0 &&
          r.textIssues.length === 0 &&
          r.overlaps.length === 0;

        if (!ok) {
          failures++;
          console.error(`FAIL ${plate} @ ${vp.w}x${vp.h}:`, JSON.stringify({ missingFonts, overflowX: r.overflowX, textIssues: r.textIssues, overlaps: r.overlaps }));
        } else if (vp.w === 1120) {
          console.log(`PASS ${plate} (all checks @ ${vp.w}x${vp.h}, texts=${r.textCount}, fonts=[${r.loadedFonts.join(", ")}])`);
        }

        if (outDir && (vp.w === 1120 || vp.w === 390)) {
          const shot = await cdp.send("Page.captureScreenshot", { format: "png" }, sessionId);
          const pngName = `${plate.replace(".svg", "")}-${vp.w}px.png`;
          fs.writeFileSync(path.join(outDir, pngName), Buffer.from(shot.data, "base64"));
        }
      }
    }
  } finally {
    if (proc && !proc.killed) proc.kill("SIGKILL");
    server.close();
    fs.rmSync(userDataDir, { recursive: true, force: true });
  }

  if (failures > 0) {
    console.error(`verify_plates: ${failures} viewport/plate checks FAILED`);
    process.exit(1);
  }
  console.log(`verify_plates: ALL ${PLATES.length * VIEWPORTS.length} PLATE/VIEWPORT CHECKS PASSED (>= 8% headroom, 0 overflow, embedded WOFF2 verified)`);
}

main().catch((err) => {
  console.error(err);
  process.exit(1);
});
