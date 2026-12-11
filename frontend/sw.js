// Service worker for the Personal Dashboard PWA.
//
// Caching policy:
//   - Static shell (index, css, js, manifest, icons): cache-first.
//   - /api/dashboard: network-first with cache fallback when offline.
//   - /sw.js: always network (never cache the worker itself).
//   - Everything else (/api/auth/*, /api/feedback, /api/admin/*,
//     /api/healthz, /api/metrics, and all non-GET requests): straight to
//     the network, never cached.
//
// Self-heal: when a new worker activates and removes older caches, it
// reloads every open client once so the page picks up the fresh shell
// instead of lingering on a stale cached copy.

const CACHE_NAME = 'dashboard-v3';

const PRECACHE_URLS = [
  '/',
  '/index.html',
  '/styles.css',
  '/scripts.js',
  '/admin.js',
  '/auth.js',
  '/manifest.json',
  '/icon.svg',
  '/icon-192.png',
  '/icon-512.png',
];

self.addEventListener('install', (event) => {
  event.waitUntil(
    caches
      .open(CACHE_NAME)
      .then((cache) => cache.addAll(PRECACHE_URLS))
      .then(() => self.skipWaiting())
  );
});

self.addEventListener('activate', (event) => {
  let removed = 0;
  event.waitUntil(
    caches
      .keys()
      .then((keys) => {
        const stale = keys.filter((key) => key !== CACHE_NAME);
        removed = stale.length;
        return Promise.all(stale.map((key) => caches.delete(key)));
      })
      .then(() => self.clients.claim())
      .then(() => {
        // If we just purged older caches, reload open pages once so they
        // stop serving the stale shell. Guarded by `removed` so this never
        // loops: the next activate finds nothing stale and does nothing.
        if (removed > 0) {
          return self.clients.matchAll({ type: 'window' }).then((clients) =>
            Promise.all(clients.map((client) => client.navigate(client.url)))
          );
        }
      })
  );
});

self.addEventListener('fetch', (event) => {
  const request = event.request;

  // Never cache non-GET requests.
  if (request.method !== 'GET') {
    return;
  }

  const url = new URL(request.url);
  if (url.origin !== self.location.origin) {
    return;
  }

  // Never cache the worker itself so updates always propagate.
  if (url.pathname === '/sw.js') {
    return;
  }

  if (url.pathname === '/api/dashboard') {
    event.respondWith(networkFirst(request));
    return;
  }

  if (PRECACHE_URLS.includes(url.pathname)) {
    event.respondWith(cacheFirst(request));
    return;
  }

  // All other paths pass through to the network untouched.
});

function cacheFirst(request) {
  return caches.match(request).then((cached) => cached || fetch(request));
}

function networkFirst(request) {
  return fetch(request)
    .then((response) => {
      const copy = response.clone();
      caches.open(CACHE_NAME).then((cache) => cache.put(request, copy));
      return response;
    })
    .catch(() =>
      caches.match(request).then((cached) => cached || Response.error())
    );
}