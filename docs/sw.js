const CACHE = "stckcraw-v23";
const CACHE_PREFIX = "stckcraw-";
const SHELL = [
  "./",
  "./index.html",
  "./style.css",
  "./app.js",
  "./i18n.js",
  "./site.webmanifest",
  "./favicon.svg",
  "./favicon.ico",
  "./apple-touch-icon.png",
  "./icon-192.png",
  "./icon-512.png",
];
const INDEX_URL = new URL("index.html", self.registration.scope).href;
const DATA_URL = new URL("data/latest.json", self.registration.scope).href;
const DATA_PATH = new URL(DATA_URL).pathname;

async function notifyClients(type) {
  const clients = await self.clients.matchAll({ type: "window" });
  for (const client of clients) {
    client.postMessage({ type });
  }
}

self.addEventListener("install", (event) => {
  event.waitUntil((async () => {
    const cache = await caches.open(CACHE);
    await cache.addAll(SHELL);
    try {
      await cache.add(DATA_URL);
    } catch {
      // The data cache is filled by the first successful network request.
    }
    await self.skipWaiting();
  })());
});

self.addEventListener("activate", (event) => {
  event.waitUntil((async () => {
    const keys = await caches.keys();
    const stale = keys.filter((key) => key.startsWith(CACHE_PREFIX) && key !== CACHE);
    await Promise.all(stale.map((key) => caches.delete(key)));
    await self.clients.claim();
  })());
});

async function networkFirstData(request) {
  const cache = await caches.open(CACHE);

  try {
    const response = await fetch(request);
    if (!response || !response.ok) {
      throw new Error(`HTTP ${response?.status || "error"}`);
    }
    await cache.put(DATA_URL, response.clone());
    await notifyClients("stckcraw:online");
    return response;
  } catch {
    const cached = await cache.match(DATA_URL);
    if (!cached) {
      throw new Error("snapshot unavailable offline");
    }
    await notifyClients("stckcraw:offline");
    return cached;
  }
}

async function networkFirstNavigation(request) {
  const cache = await caches.open(CACHE);

  try {
    const response = await fetch(request);
    if (!response || !response.ok) {
      throw new Error(`HTTP ${response?.status || "error"}`);
    }
    await cache.put(INDEX_URL, response.clone());
    await notifyClients("stckcraw:online");
    return response;
  } catch {
    const cached = await cache.match(INDEX_URL, { ignoreSearch: true });
    if (!cached) {
      throw new Error("page unavailable offline");
    }
    await notifyClients("stckcraw:offline");
    return cached;
  }
}

async function staleWhileRevalidate(request) {
  const cache = await caches.open(CACHE);
  const cached = await cache.match(request, { ignoreSearch: true });
  const network = fetch(request).then((response) => {
    if (response && response.ok) {
      cache.put(request, response.clone());
    }
    return response;
  }).catch(() => null);

  if (cached) {
    return cached;
  }

  const response = await network;
  if (response) {
    return response;
  }
  throw new Error("asset unavailable offline");
}

self.addEventListener("fetch", (event) => {
  const request = event.request;
  if (request.method !== "GET") {
    return;
  }

  const url = new URL(request.url);
  if (url.origin !== self.location.origin) {
    return;
  }
  if (url.pathname.endsWith("/sw.js")) {
    return;
  }
  if (url.pathname === DATA_PATH) {
    event.respondWith(networkFirstData(request));
    return;
  }
  if (request.mode === "navigate") {
    event.respondWith(networkFirstNavigation(request));
    return;
  }

  event.respondWith(staleWhileRevalidate(request));
});
