/* BoLog 手机网页版 Service Worker
 * 只缓存「应用外壳」（HTML / CSS / JS / 图标 / 字体），让添加到主屏幕后能快速打开；
 * 不缓存任何业务数据或接口响应（数据始终以云端为准）。 */
var CACHE = 'bolog-shell-v2.0.5';
var SHELL = [
  './', 'index.html', 'styles.css', 'mobile.css', 'fonts.css',
  'app.js', 'web-bridge.js', 'account.js', 'reminders.js', 'stats.js', 'lockzoom.js', 'sfx.js', 'push.js',
  'logo.png', 'apple-touch-icon.png', 'icon-192.png', 'icon-512.png', 'manifest.webmanifest'
];

self.addEventListener('install', function (e) {
  e.waitUntil(
    caches.open(CACHE).then(function (c) {
      return Promise.all(SHELL.map(function (u) {
        return c.add(new Request(u, { cache: 'reload' })).catch(function () {});
      }));
    }).then(function () { return self.skipWaiting(); })
  );
});

self.addEventListener('activate', function (e) {
  e.waitUntil(
    caches.keys().then(function (keys) {
      return Promise.all(keys.map(function (k) {
        if (k !== CACHE && k.indexOf('bolog-shell-') === 0) return caches.delete(k);
        return null;
      }));
    }).then(function () { return self.clients.claim(); })
  );
});

self.addEventListener('fetch', function (e) {
  var req = e.request;
  if (req.method !== 'GET') return;
  var url;
  try { url = new URL(req.url); } catch (err) { return; }
  if (url.origin !== self.location.origin) return; // 接口请求一律直连云端，不经过缓存

  var isNavigate = req.mode === 'navigate' || (req.headers.get('accept') || '').indexOf('text/html') >= 0;
  if (isNavigate) {
    // 页面导航：网络优先（拿到新版本），断网时退回缓存的外壳
    e.respondWith(
      fetch(req).then(function (res) {
        var copy = res.clone();
        caches.open(CACHE).then(function (c) { c.put('index.html', copy); }).catch(function () {});
        return res;
      }).catch(function () {
        return caches.match('index.html').then(function (r) { return r || caches.match('./'); });
      })
    );
    return;
  }

  // 静态资源：缓存优先，后台补新
  e.respondWith(
    caches.match(req).then(function (hit) {
      var net = fetch(req).then(function (res) {
        if (res && res.status === 200 && (res.type === 'basic' || res.type === 'default')) {
          var copy = res.clone();
          caches.open(CACHE).then(function (c) { c.put(req, copy); }).catch(function () {});
        }
        return res;
      }).catch(function () { return hit; });
      return hit || net;
    })
  );
});

/* 系统通知（Web Push）：服务端推送来的到点提醒，由系统通知中心展示 / 播放提示音 */
self.addEventListener('push', function (e) {
  var data = {};
  try { data = e.data ? e.data.json() : {}; } catch (err) { data = {}; }
  if (!data || typeof data !== 'object') data = {};
  var title = data.title || 'BoLog 提醒';
  var body = data.body || '';
  if (!body) body = '到点提醒';
  var opts = {
    body: body,
    icon: 'icon-192.png',
    badge: 'icon-192.png',
    tag: data.tag || 'bolog-remind',
    lang: 'zh-CN',
    data: { url: data.url || './' }
  };
  e.waitUntil(self.registration.showNotification(title, opts));
});

/* 点击通知：优先切回已打开的 BoLog 窗口，没有则重新打开 */
self.addEventListener('notificationclick', function (e) {
  try { e.notification.close(); } catch (err) {}
  var target = (e.notification && e.notification.data && e.notification.data.url) || './';
  e.waitUntil(
    self.clients.matchAll({ type: 'window', includeUncontrolled: true }).then(function (list) {
      for (var i = 0; i < list.length; i++) {
        var c = list[i];
        if (c && 'focus' in c) {
          try { return c.focus(); } catch (err) {}
        }
      }
      if (self.clients.openWindow) return self.clients.openWindow(target);
      return null;
    })
  );
});
