/* BoLog 手机网页版 · 系统通知（Web Push）
 * 设置页「系统通知」卡片：显示状态 / 开启 / 关闭 / 发送测试通知。
 * 前提：iOS 16.4+ 且从主屏幕图标打开（standalone）；需要用户点按授权。
 * 订阅信息（endpoint + keys）上报服务端 /api/push/subscribe，由服务端按提醒时间推送；
 * 提示音与横幅由系统通知设置决定（静音 / 专注模式跟随系统）。 */
(function () {
  'use strict';
  var busy = false;
  var msg = '';

  function bridge() { return window.bolog || null; }
  function esc(s) {
    return String(s == null ? '' : s).replace(/[&<>"]/g, function (c) {
      return { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' }[c];
    });
  }
  function isIOS() {
    var ua = navigator.userAgent || '';
    return /iPad|iPhone|iPod/.test(ua) || (navigator.platform === 'MacIntel' && navigator.maxTouchPoints > 1);
  }
  function isStandalone() {
    if (window.navigator.standalone === true) return true;
    try { return !!(window.matchMedia && window.matchMedia('(display-mode: standalone)').matches); } catch (e) { return false; }
  }
  function pushSupported() {
    return !!(window.isSecureContext && 'serviceWorker' in navigator && 'PushManager' in window && 'Notification' in window);
  }
  function usableHere() {
    return pushSupported() && (!isIOS() || isStandalone());
  }

  function b64uToBytes(s) {
    s = String(s || '').replace(/-/g, '+').replace(/_/g, '/');
    while (s.length % 4) s += '=';
    var raw = atob(s);
    var out = new Uint8Array(raw.length);
    for (var i = 0; i < raw.length; i++) out[i] = raw.charCodeAt(i);
    return out;
  }
  function swReg() { return navigator.serviceWorker.ready; }
  function currentSub() {
    if (!pushSupported()) return Promise.resolve(null);
    return swReg().then(function (reg) { return reg.pushManager.getSubscription(); }).catch(function () { return null; });
  }
  function prefsRemind() {
    try {
      var p = bridge() && bridge().getPrefs ? bridge().getPrefs() : null;
      var rm = (p && p.prefs && p.prefs.remind) || {};
      return {
        billDays: (typeof rm.billDays === 'number' ? rm.billDays : 7),
        eventDays: (typeof rm.eventDays === 'number' ? rm.eventDays : 1),
        itemRemind: rm.itemRemind !== false,
        billRemind: rm.billRemind !== false
      };
    } catch (e) { return { billDays: 7, eventDays: 1, itemRemind: true, billRemind: true }; }
  }
  function payloadOf(sub) {
    var j = (sub && sub.toJSON) ? sub.toJSON() : {};
    var keys = j.keys || {};
    var rp = prefsRemind();
    return {
      endpoint: j.endpoint || (sub && sub.endpoint) || '',
      keys: { p256dh: keys.p256dh || '', auth: keys.auth || '' },
      tzOffset: -new Date().getTimezoneOffset(),
      billDays: rp.billDays,
      eventDays: rp.eventDays,
      itemRemind: rp.itemRemind,
      billRemind: rp.billRemind,
      ua: navigator.userAgent || ''
    };
  }

  function enable() {
    if (busy) return;
    if (!usableHere()) { msg = '当前环境无法开启系统通知'; refresh(); return; }
    busy = true; msg = ''; refresh();
    var permP;
    try { permP = (Notification.permission === 'granted') ? Promise.resolve('granted') : Notification.requestPermission(); }
    catch (e) { permP = Promise.reject(e); }
    Promise.resolve(permP).then(function (perm) {
      if (perm !== 'granted') {
        throw new Error(perm === 'denied' ? '通知权限已被拒绝，请在 iPhone「设置 → 通知 → BoLog」中允许后重试' : '未获得通知权限');
      }
      return Promise.all([bridge().pushKey(), swReg()]);
    }).then(function (arr) {
      var keyRes = arr[0], reg = arr[1];
      if (!keyRes || !keyRes.ok || !keyRes.key) throw new Error((keyRes && keyRes.error) || '获取推送配置失败');
      return reg.pushManager.getSubscription().then(function (existing) {
        if (existing) return existing;
        return reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: b64uToBytes(keyRes.key) });
      });
    }).then(function (sub) {
      if (!sub) throw new Error('订阅失败，请稍后再试');
      return bridge().pushSubscribe(payloadOf(sub)).then(function (res) {
        if (!res || !res.ok) {
          try { sub.unsubscribe(); } catch (e) {}
          throw new Error((res && res.error) || '保存订阅失败');
        }
        busy = false; msg = ''; refresh();
      });
    }).catch(function (err) {
      busy = false;
      msg = (err && err.message) ? err.message : '开启失败，请稍后再试';
      refresh();
    });
  }
  function disable() {
    if (busy) return;
    busy = true; msg = ''; refresh();
    currentSub().then(function (sub) {
      if (!sub) return null;
      var ep = sub.endpoint;
      return bridge().pushUnsubscribe({ endpoint: ep }).catch(function () {}).then(function () {
        return sub.unsubscribe().catch(function () {});
      });
    }).then(function () { busy = false; msg = '已关闭系统通知'; refresh(); },
      function () { busy = false; msg = '关闭失败，请稍后再试'; refresh(); });
  }
  function sendTest() {
    if (busy) return;
    busy = true; msg = ''; refresh();
    // iOS 在页面处于前台时不显示通知横幅：让服务端 5 秒后再发，用户点完立即回桌面/锁屏即可看到
    bridge().pushTest(5).then(function (res) {
      busy = false;
      msg = (res && res.ok)
        ? '测试通知将在 5 秒后发送：请立即返回桌面或锁定屏幕（应用在前台时不显示通知横幅），随后查看系统通知。'
        : ((res && res.error) || '发送失败');
      refresh();
    }, function () {
      busy = false; msg = '发送失败，请检查网络后重试'; refresh();
    });
  }
  /** 提醒提前天数改了之后，把新设置同步到已有订阅（服务端调度用） */
  function syncSettings() {
    if (!usableHere()) return;
    currentSub().then(function (sub) {
      if (!sub) return null;
      return bridge().pushSubscribe(payloadOf(sub)).catch(function () {});
    }).catch(function () {});
  }

  function refresh() {
    var titleEl = document.getElementById('push-state-title');
    if (!titleEl) return;
    var descEl = document.getElementById('push-state-desc');
    var actsEl = document.getElementById('push-actions');
    function setActions(html) { if (actsEl) actsEl.innerHTML = html; }
    function setDesc(text) {
      if (!descEl) return;
      descEl.innerHTML = esc(text) + (msg ? '<div style="margin-top:4px;color:var(--apricot-ink)">' + esc(msg) + '</div>' : '');
    }
    if (!pushSupported()) {
      titleEl.textContent = '不可用';
      setDesc('当前浏览器不支持系统通知（需通过 HTTPS 访问并添加至主屏幕）。');
      setActions('');
      return;
    }
    if (isIOS() && !isStandalone()) {
      titleEl.textContent = '未开启';
      setDesc('请先使用 Safari 打开本页并添加至主屏幕，再从主屏幕图标进入以开启系统通知。');
      setActions('');
      return;
    }
    if (busy) {
      titleEl.textContent = '处理中…';
      setDesc('正在与系统确认通知权限');
      setActions('');
      return;
    }
    currentSub().then(function (sub) {
      if (!document.getElementById('push-state-title')) return;
      var perm = Notification.permission;
      if (sub && perm === 'granted') {
        titleEl.textContent = '已开启';
        setDesc('应用处于后台或关闭时，到期提醒将通过系统通知送达；应用在前台时不显示通知横幅。提示音与横幅样式遵循系统通知设置。');
        setActions('<button class="btn btn-soft btn-sm" data-push-act="test">发送测试通知</button>' +
          '<button class="btn btn-soft btn-sm" data-push-act="disable">关闭通知</button>');
      } else if (perm === 'denied') {
        titleEl.textContent = '已被系统拒绝';
        setDesc('请在 iPhone「设置 → 通知 → BoLog」中允许通知，然后返回本页重试。');
        setActions('<button class="btn btn-soft btn-sm" data-push-act="enable">重试</button>');
      } else {
        titleEl.textContent = '未开启';
        setDesc('开启后，到期提醒将通过系统通知送达。');
        setActions('<button class="btn btn-primary btn-sm" data-push-act="enable">开启通知</button>');
      }
    });
  }

  document.addEventListener('click', function (e) {
    var el = e.target && e.target.closest ? e.target.closest('[data-push-act]') : null;
    if (!el) return;
    var act = el.getAttribute('data-push-act');
    if (act === 'enable') enable();
    else if (act === 'disable') disable();
    else if (act === 'test') sendTest();
  });

  window.__bologPushRefresh = refresh;
  window.__bologPushSyncSettings = syncSettings;
})();
