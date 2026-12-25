// Serves docs/ the way GitHub Pages does: under /xraykeeper/, with byte ranges for the video.
// Usage: node tests/site/serve.mjs   (PORT and HOST are optional)
import { createReadStream } from "node:fs";
import { stat } from "node:fs/promises";
import { createServer } from "node:http";
import { extname, join, normalize, sep } from "node:path";
import { fileURLToPath } from "node:url";

const root = fileURLToPath(new URL("../../docs", import.meta.url));
const port = Number(process.env.PORT || 4173);
const host = process.env.HOST || "127.0.0.1";
const types = {
  ".css": "text/css; charset=utf-8",
  ".html": "text/html; charset=utf-8",
  ".js": "text/javascript; charset=utf-8",
  ".md": "text/markdown; charset=utf-8",
  ".mp4": "video/mp4",
  ".png": "image/png",
  ".svg": "image/svg+xml",
  ".webm": "video/webm",
  ".webp": "image/webp",
  ".woff2": "font/woff2",
  ".xml": "application/xml",
};

createServer(async (request, response) => {
  const reply = (status, headers = {}, body = "") => response.writeHead(status, headers).end(body);
  try {
    const path = decodeURIComponent(new URL(request.url, "http://site").pathname);
    if (path === "/" || path === "/xraykeeper") return reply(302, { location: "/xraykeeper/" });
    if (!path.startsWith("/xraykeeper/")) return reply(404);
    let file = normalize(join(root, path.slice("/xraykeeper".length)));
    if (!file.startsWith(root + sep) && file !== root) return reply(404);
    if ((await stat(file)).isDirectory()) {
      if (!path.endsWith("/")) return reply(301, { location: `${path}/` });
      file = join(file, "index.html");
    }
    const { size } = await stat(file);
    const headers = {
      "accept-ranges": "bytes",
      "cache-control": "no-cache",
      "content-type": types[extname(file)] || "application/octet-stream",
    };
    const range = /^bytes=(\d+)-(\d*)$/.exec(request.headers.range || "");
    const start = range ? Number(range[1]) : 0;
    const end = range?.[2] ? Math.min(Number(range[2]), size - 1) : size - 1;
    if (range && start > end) return reply(416, { "content-range": `bytes */${size}` });
    headers["content-length"] = end - start + 1;
    if (range) headers["content-range"] = `bytes ${start}-${end}/${size}`;
    response.writeHead(range ? 206 : 200, headers);
    if (request.method === "HEAD") return response.end();
    createReadStream(file, { start, end }).on("error", () => response.destroy()).pipe(response);
  } catch {
    reply(404, { "content-type": "text/plain" }, "Not found");
  }
}).listen(port, host, () => console.log(`Site: http://${host}:${port}/xraykeeper/`));
