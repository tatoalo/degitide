// Keep the fallback self-contained. No cached pages, account data or credentials.
self.addEventListener("fetch", (event) => {
  const { request } = event;
  if (request.method !== "GET" || request.mode !== "navigate") return;
  const url = new URL(request.url);
  if (url.origin !== self.location.origin || !["/", "/login", "/setup"].includes(url.pathname)) return;
  event.respondWith(fetch(request).catch(() => new Response(`<!doctype html>
<html lang="en">
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width,initial-scale=1">
  <meta name="theme-color" content="#1a1c16">
  <title>Server unavailable · Degitide</title>
  <style>
    body { background:#1a1c16; color:#f7f7f2; font:16px/1.6 monospace; margin:15vh auto; max-width:32em; padding:24px }
    strong { color:#b7e45b }
    h1 { font-size:1.6em; line-height:1.25 }
    a { display:inline-block; padding:12px 20px; color:#1a1c16; background:#b7e45b; text-decoration:none }
  </style>
  <strong>degitide</strong>
  <h1>Can’t reach your server</h1>
  <p>Check your connection and make sure Degitide is running. Your portfolio is only available online.</p>
  <a href="/">Try again</a>
</html>`, {
    status: 503,
    headers: { "Content-Type": "text/html; charset=utf-8", "Cache-Control": "no-store" },
  })));
});
