// otokuman Service Worker
// セキュリティ要件 (仕様書第9章):
// 静的アセットのみキャッシュし、API応答・券面画像・バーコード・個人情報を含むHTMLは絶対にキャッシュしない。

const CACHE_NAME = 'otokuman-static-v1';
const STATIC_ASSETS = [
  '/styles.css',
  '/app.js',
  '/manifest.webmanifest',
  '/icon.svg'
];

self.addEventListener('install', (event) => {
  event.waitUntil(
    caches.open(CACHE_NAME).then((cache) => cache.addAll(STATIC_ASSETS))
  );
  self.skipWaiting();
});

self.addEventListener('activate', (event) => {
  event.waitUntil(
    caches.keys().then((keys) =>
      Promise.all(
        keys.filter((k) => k !== CACHE_NAME).map((k) => caches.delete(k))
      )
    )
  );
  self.clients.claim();
});

self.addEventListener('fetch', (event) => {
  const req = event.request;
  if (req.method !== 'GET') {
    return;
  }
  const url = new URL(req.url);
  if (url.origin !== self.location.origin) {
    return;
  }

  // Strictly NEVER cache API, images, barcodes, uploads, health, or HTML pages
  if (
    url.pathname.startsWith('/api/') ||
    url.pathname.startsWith('/uploads/') ||
    url.pathname === '/healthz' ||
    url.pathname === '/readyz' ||
    !STATIC_ASSETS.includes(url.pathname)
  ) {
    return;
  }

  event.respondWith(
    caches.match(req).then((cached) => {
      const networkFetch = fetch(req).then((resp) => {
        const cc = (resp.headers.get('Cache-Control') || '').toLowerCase();
        if (resp.ok && !cc.includes('no-store') && !cc.includes('private')) {
          const clone = resp.clone();
          caches.open(CACHE_NAME).then((cache) => cache.put(req, clone));
        }
        return resp;
      });
      return cached || networkFetch;
    })
  );
});
