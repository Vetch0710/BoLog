/* BoLog 移动网页版（临时版）· 桥接层
 * ---------------------------------------------------------------------------
 * 设计前提：纯联网的薄客户端，不做本地业务数据存储。
 * - 登录后所有数据只存在云端（api.bobobo.cyou），每次保存直接 PUT /api/sync；
 * - 本机只保留「登录会话（令牌）」与「界面偏好（提醒提前天数等）」，不保存任何日志/账单内容；
 * - 断网 / 服务器不可用：不能保存，会明确提示；恢复网络后下一次操作继续保存；
 * - 多设备（例如 Windows 2.0 版）同时修改：服务端做三方合并，本端遇到版本冲突时先拉取云端再并集合并后重试。
 *
 * 对外暴露 window.bolog（与桌面版 Go 桥接同名同契约，app.js 不需要感知实现差异）。
 */
(function () {
  'use strict';

  var APP_VERSION = '2.0.0';
  var API_BASE = (function () {
    try {
      var v = window.BOLOG_API_BASE || localStorage.getItem('bolog_api_base');
      if (v) return String(v).replace(/\/+$/, '');
    } catch (e) { /* ignore */ }
    return 'https://api.bobobo.cyou';
  })();
  var LS_SESSION = 'bol_session';
  var LS_PREFS = 'bol_prefs';
  var LS_META_PREFIX = 'bol_sync_';
  var POLL_MS = 20000;

  var toStr = function (v) { return v == null ? '' : String(v); };
  var clone = function (v) { return v == null ? v : JSON.parse(JSON.stringify(v)); };
  var isObj = function (v) { return v && typeof v === 'object' && !Array.isArray(v); };

  /* ============================ 小工具 ============================ */
  function uuid() {
    try {
      if (window.crypto && crypto.randomUUID) return crypto.randomUUID();
    } catch (e) { /* ignore */ }
    var b = new Uint8Array(16);
    if (window.crypto && crypto.getRandomValues) crypto.getRandomValues(b);
    else for (var i = 0; i < 16; i++) b[i] = Math.floor(Math.random() * 256);
    b[6] = (b[6] & 0x0f) | 0x40;
    b[8] = (b[8] & 0x3f) | 0x80;
    var h = '';
    for (var j = 0; j < 16; j++) h += ('0' + b[j].toString(16)).slice(-2);
    return h.slice(0, 8) + '-' + h.slice(8, 12) + '-' + h.slice(12, 16) + '-' + h.slice(16, 20) + '-' + h.slice(20);
  }

  /** 键名递归排序后的稳定 JSON，用于内容哈希 */
  function canonical(v) {
    if (v === null || typeof v !== 'object') return JSON.stringify(v === undefined ? null : v);
    if (Array.isArray(v)) return '[' + v.map(canonical).join(',') + ']';
    var keys = Object.keys(v).sort();
    var parts = [];
    for (var i = 0; i < keys.length; i++) {
      var val = v[keys[i]];
      if (val === undefined) continue;
      parts.push(JSON.stringify(keys[i]) + ':' + canonical(val));
    }
    return '{' + parts.join(',') + '}';
  }

  /** 32 位 FNV-1a，两路组合降低碰撞 */
  function hashStr(s) {
    var h1 = 0x811c9dc5, h2 = 0x9e3779b9;
    for (var i = 0; i < s.length; i++) {
      var c = s.charCodeAt(i);
      h1 ^= c; h1 = (h1 + ((h1 << 1) + (h1 << 4) + (h1 << 7) + (h1 << 8) + (h1 << 24))) >>> 0;
      h2 = Math.imul(h2 ^ c, 0x85ebca6b) >>> 0;
    }
    return ('0000000' + h1.toString(16)).slice(-8) + ('0000000' + h2.toString(16)).slice(-8) + '-' + s.length;
  }

  /* ============================ 文档形状 ============================ */
  var SCHEMA_VERSION = 5;
  var LEDGER_NAME = '账单';
  var DEFAULT_EXPENSE = ['餐饮', '交通', '购物', '日用', '娱乐', '医疗', '居住', '学习', '人情', '其他'];
  var DEFAULT_INCOME = ['工资', '奖金', '兼职', '理财', '红包', '其他'];
  var DOC_KEYS = ['items', 'categories', 'logs', 'anniversaries', 'recurring', 'reminders'];

  /** 统一成服务端 stateBody 形状（只保留约定的 7 个字段） */
  function toBody(v) {
    var out = { schemaVersion: SCHEMA_VERSION };
    var o = isObj(v) ? v : {};
    for (var i = 0; i < DOC_KEYS.length; i++) {
      var arr = o[DOC_KEYS[i]];
      out[DOC_KEYS[i]] = Array.isArray(arr) ? clone(arr) : [];
    }
    return out;
  }

  function hashDoc(doc) { return hashStr(canonical(toBody(doc))); }

  function hasContent(body) {
    return body.items.length > 0 || body.logs.length > 0 || body.anniversaries.length > 0 ||
      body.recurring.length > 0 || body.reminders.length > 0;
  }

  function defaultCategories(now) {
    var out = [];
    var i;
    for (i = 0; i < DEFAULT_EXPENSE.length; i++) {
      out.push({ id: uuid(), name: DEFAULT_EXPENSE[i], kind: 'expense', hidden: false, builtin: true, createdAt: now + i });
    }
    for (i = 0; i < DEFAULT_INCOME.length; i++) {
      out.push({ id: uuid(), name: DEFAULT_INCOME[i], kind: 'income', hidden: false, builtin: true, createdAt: now + 100 + i });
    }
    return out;
  }

  /** 全新账号的初始文档：默认分类 + 默认「账单」事项（与桌面版 createFreshState 一致） */
  function initialDoc() {
    var now = Date.now();
    return {
      schemaVersion: SCHEMA_VERSION,
      items: [{ id: uuid(), name: LEDGER_NAME, type: 'money', unit: '', active: true, order: 1, createdAt: now, updatedAt: now }],
      categories: defaultCategories(now),
      logs: [], anniversaries: [], recurring: [], reminders: []
    };
  }

  /* ============================ 本地键值（会话 / 偏好 / 同步进度） ============================ */
  function lsGet(key, fallback) {
    try {
      var raw = localStorage.getItem(key);
      if (!raw) return fallback;
      var v = JSON.parse(raw);
      return v == null ? fallback : v;
    } catch (e) { return fallback; }
  }
  function lsSet(key, val) {
    try { localStorage.setItem(key, JSON.stringify(val)); return true; } catch (e) { return false; }
  }
  function lsDel(key) { try { localStorage.removeItem(key); } catch (e) { /* ignore */ } }

  var session = lsGet(LS_SESSION, null);
  if (!isObj(session) || !session.userId) session = null;

  var prefs = lsGet(LS_PREFS, null);
  function normPrefs(p) {
    p = isObj(p) ? p : {};
    var r = isObj(p.remind) ? p.remind : {};
    var bi = function (v, def) {
      var n = Number(v);
      if (!isFinite(n) || Math.floor(n) !== n || n < 0 || n > 365) return def;
      return n;
    };
    return {
      remindBillDays: bi(r.billDays, 7),
      remindEventDays: bi(r.eventDays, 1),
      remindPopupDisabled: !!r.popupDisabled,
      remindItemRemind: r.itemRemind !== false,
      remindBillRemind: r.billRemind !== false
    };
  }
  prefs = normPrefs(prefs);

  function metaKey(uid) { return LS_META_PREFIX + uid; }
  function getMeta(uid) {
    var m = lsGet(metaKey(uid), null);
    if (!isObj(m)) m = {};
    return { rev: Number(m.rev) || 0, lastHash: toStr(m.lastHash), lastSyncAt: Number(m.lastSyncAt) || 0 };
  }
  function setMeta(uid, rev, lastHash, lastSyncAt) {
    if (!uid) return;
    lsSet(metaKey(uid), { rev: Number(rev) || 0, lastHash: toStr(lastHash), lastSyncAt: Number(lastSyncAt) || 0 });
  }

  /* ============================ 运行时状态 ============================ */
  var sync = { seq: 0, dirty: false, syncing: false, lastErr: '', conflict: false, lastSyncAt: 0 };
  var remoteDoc = null;    // 最近一次从云端拿到 / 写回的文档（仅内存，不落盘）
  var pendingDoc = null;   // 最近一次保存失败、等待补传的文档（仅内存）
  var authBusy = false;

  function saveSession() {
    if (session && session.userId) lsSet(LS_SESSION, session);
    else lsDel(LS_SESSION);
  }

  function fullAvatar(u) {
    if (!u) return '';
    if (/^https?:\/\//i.test(u)) return u;
    return API_BASE + u;
  }

  function deviceName() {
    var ua = navigator.userAgent || '';
    var dev = '网页版';
    if (/iPad/i.test(ua) || (/Macintosh/i.test(ua) && navigator.maxTouchPoints > 1)) dev = 'iPad';
    else if (/iPhone/i.test(ua)) dev = 'iPhone';
    else if (/Android/i.test(ua)) dev = 'Android';
    else if (/Macintosh/i.test(ua)) dev = 'Mac';
    else if (/Windows/i.test(ua)) dev = 'Windows 浏览器';
    return ('BoLog 网页版 · ' + dev).slice(0, 40);
  }

  /* ============================ HTTP ============================ */
  function rawJSON(method, path, token, body, timeoutMs) {
    var ctrl = null, timer = null;
    try { ctrl = new AbortController(); timer = setTimeout(function () { try { ctrl.abort(); } catch (e) {} }, timeoutMs || 25000); } catch (e) { /* ignore */ }
    var headers = { 'Accept': 'application/json' };
    if (body !== undefined && body !== null) headers['Content-Type'] = 'application/json';
    if (token) headers['Authorization'] = 'Bearer ' + token;
    var opts = { method: method, headers: headers, cache: 'no-store', signal: ctrl ? ctrl.signal : undefined };
    if (body !== undefined && body !== null) opts.body = JSON.stringify(body);
    return fetch(API_BASE + path, opts).then(function (res) {
      return res.text().then(function (txt) {
        var m = null;
        if (txt) { try { m = JSON.parse(txt); } catch (e) { m = null; } }
        return { status: res.status, resp: m, err: null };
      });
    }, function (err) {
      return { status: 0, resp: null, err: err || new Error('network') };
    }).then(function (out) {
      if (timer) clearTimeout(timer);
      return out;
    });
  }

  function netErr() {
    return { ok: false, code: 'NETWORK', error: '网络不可用，请检查网络后重试' };
  }

  function normalizeResp(status, resp) {
    if (!isObj(resp)) {
      return { ok: false, code: 'SERVER_ERROR', error: '服务暂时不可用（HTTP ' + status + '）' };
    }
    if (!('ok' in resp)) resp.ok = status >= 200 && status < 300;
    if (!(status >= 200 && status < 300)) {
      if (resp.ok === true) resp.ok = false;
      if (!('error' in resp)) resp.error = '请求失败（HTTP ' + status + '）';
    }
    return resp;
  }

  function errFromResp(resp) {
    if (!isObj(resp)) return { ok: false, code: 'SERVER_ERROR', error: '服务暂时不可用，请稍后重试' };
    var code = toStr(resp.code) || 'REQUEST_FAILED';
    var msg = toStr(resp.error) || '请求失败';
    return { ok: false, code: code, error: msg };
  }

  function mapError(code) {
    if (code === 'NO_AUTH') return { ok: false, code: 'NO_AUTH', error: '请先登录' };
    if (code === 'RELOGIN') return { ok: false, code: 'RELOGIN', error: '登录已过期，请重新登录' };
    if (code === 'OFFLINE') return { ok: false, code: 'OFFLINE', error: '网络不可用，稍后会自动重试' };
    return { ok: false, code: code || 'REQUEST_FAILED', error: '请求失败，请稍后重试' };
  }

  /* ============================ 会话与令牌 ============================ */
  function applySessionLocked(resp) {
    var u = isObj(resp.user) ? resp.user : {};
    if (!session) session = {};
    if (toStr(resp.access)) session.accessToken = toStr(resp.access);
    if (toStr(resp.refresh)) session.refreshToken = toStr(resp.refresh);
    var exp = Number(resp.expiresIn);
    session.accessExp = Math.floor(Date.now() / 1000) + (isFinite(exp) && exp > 0 ? exp : 7200);
    if (toStr(resp.deviceId)) session.deviceId = toStr(resp.deviceId);
    if (toStr(u.id)) session.userId = toStr(u.id);
    if (toStr(u.username)) session.username = toStr(u.username);
    if ('email' in u) session.email = toStr(u.email);
    if (toStr(u.plan)) session.plan = toStr(u.plan);
    if ('avatarUrl' in u) session.avatarUrl = toStr(u.avatarUrl);
    session.needLogin = false;
    session.lastLoginAt = Date.now();
  }

  function adoptSession(resp) {
    session = {};
    applySessionLocked(resp);
    saveSession();
    resetSyncForSwitch();
  }

  function applyUser(u) {
    if (!isObj(u) || !session) return;
    if (toStr(u.username)) session.username = toStr(u.username);
    if ('email' in u) session.email = toStr(u.email);
    if (toStr(u.plan)) session.plan = toStr(u.plan);
    if ('avatarUrl' in u) session.avatarUrl = toStr(u.avatarUrl);
    saveSession();
  }

  function loggedIn() { return !!(session && session.userId); }
  function sessionValid() { return !!(session && session.userId && session.refreshToken && !session.needLogin); }

  function resetSyncForSwitch() {
    sync.dirty = false;
    sync.lastErr = '';
    sync.conflict = false;
    pendingDoc = null;
    remoteDoc = null;
    sync.lastSyncAt = (session && session.userId) ? getMeta(session.userId).lastSyncAt : 0;
  }

  /** 取可用 access token；过期则用 refresh 换新 */
  function accessToken(force) {
    if (!session || !session.userId || session.needLogin) return Promise.resolve({ tok: '', code: 'NO_AUTH' });
    var now = Math.floor(Date.now() / 1000);
    if (!force && session.accessToken && session.accessExp && now + 60 < session.accessExp) {
      return Promise.resolve({ tok: session.accessToken, code: '' });
    }
    if (!session.refreshToken) {
      session.needLogin = true; saveSession();
      return Promise.resolve({ tok: '', code: 'RELOGIN' });
    }
    var refresh = session.refreshToken;
    return rawJSON('POST', '/api/auth/refresh', '', { refreshToken: refresh }, 15000).then(function (r) {
      if (r.err) return { tok: '', code: 'OFFLINE' };
      if (r.status === 200 && r.resp && r.resp.ok === true) {
        if (!session || session.refreshToken !== refresh) return { tok: '', code: 'NO_AUTH' };
        applySessionLocked(r.resp);
        saveSession();
        return { tok: session.accessToken, code: '' };
      }
      if (r.status === 401 || r.status === 400 || r.status === 403) {
        if (session && session.refreshToken === refresh) {
          session.accessToken = ''; session.accessExp = 0; session.refreshToken = ''; session.needLogin = true;
          saveSession();
        }
        return { tok: '', code: 'RELOGIN' };
      }
      return { tok: '', code: 'OFFLINE' };
    });
  }

  function authedJSON(method, path, body, timeoutMs) {
    return accessToken(false).then(function (t) {
      if (t.code) return { status: 0, resp: null, code: t.code };
      return rawJSON(method, path, t.tok, body, timeoutMs).then(function (r) {
        if (r.err) return { status: 0, resp: null, code: 'OFFLINE' };
        if (r.status === 401) {
          return accessToken(true).then(function (t2) {
            if (t2.code) return { status: 401, resp: null, code: t2.code };
            return rawJSON(method, path, t2.tok, body, timeoutMs).then(function (r2) {
              if (r2.err) return { status: 0, resp: null, code: 'OFFLINE' };
              return { status: r2.status, resp: r2.resp, code: '' };
            });
          });
        }
        return { status: r.status, resp: r.resp, code: '' };
      });
    });
  }

  function authedResult(method, path, body, timeoutMs) {
    return authedJSON(method, path, body, timeoutMs).then(function (r) {
      if (r.code === 'OFFLINE') return { ok: false, code: 'NETWORK', error: '网络不可用，请检查网络后重试' };
      if (r.code === 'RELOGIN' || r.code === 'NO_AUTH') return { ok: false, code: 'RELOGIN', error: '登录已过期，请重新登录' };
      if (r.code) return mapError(r.code);
      var out = normalizeResp(r.status, r.resp);
      if (out.ok === true && isObj(out.user)) applyUser(out.user);
      return out;
    });
  }

  /* ============================ 状态负载 ============================ */
  function statePayload() {
    if (!loggedIn()) {
      return { ok: true, loggedIn: false, sessionValid: false, needLogin: false, cloudEnabled: true };
    }
    var meta = getMeta(session.userId);
    return {
      ok: true,
      loggedIn: true,
      sessionValid: sessionValid(),
      needLogin: !!session.needLogin,
      cloudEnabled: true,
      revision: meta.rev,
      lastSyncAt: sync.lastSyncAt || meta.lastSyncAt,
      deviceId: session.deviceId || '',
      user: {
        id: session.userId,
        username: session.username || '',
        email: session.email || '',
        plan: session.plan || 'free',
        avatarUrl: fullAvatar(session.avatarUrl)
      }
    };
  }

  function statusStr() {
    if (!loggedIn()) return 'loggedOut';
    if (sync.lastErr === 'RELOGIN' || session.needLogin) return 'needLogin';
    if (sync.syncing) return 'syncing';
    if (sync.lastErr === 'OFFLINE') return 'offline';
    if (sync.lastErr === 'ERROR') return sync.conflict ? 'conflict' : 'error';
    if (sync.dirty) return 'pending';
    return 'synced';
  }

  function syncState() {
    var p = statePayload();
    p.status = statusStr();
    p.dataSeq = sync.seq;
    p.dirty = !!sync.dirty;
    return p;
  }

  function markErrFromResult(res) {
    var code = res && res.code;
    if (code === 'OFFLINE' || code === 'NETWORK') { sync.lastErr = 'OFFLINE'; sync.conflict = false; }
    else if (code === 'RELOGIN' || code === 'NO_AUTH') { sync.lastErr = 'RELOGIN'; sync.conflict = false; }
    else { sync.lastErr = 'ERROR'; sync.conflict = false; }
  }

  /* ============================ 云端文档读写 ============================ */
  function fetchRemote() {
    return authedJSON('GET', '/api/sync', null, 30000).then(function (r) {
      if (r.code === 'OFFLINE') return { ok: false, code: 'OFFLINE', error: '网络不可用' };
      if (r.code === 'RELOGIN' || r.code === 'NO_AUTH') return mapError('RELOGIN');
      if (r.code) return mapError(r.code);
      if (r.status !== 200 || !isObj(r.resp) || r.resp.ok !== true) return errFromResp(r.resp);
      var rev = Number(r.resp.revision) || 0;
      var data = null;
      if (rev > 0 && isObj(r.resp.data)) data = toBody(r.resp.data);
      return { ok: true, revision: rev, data: data, updatedAt: Number(r.resp.updatedAt) || 0 };
    });
  }

  function putDoc(doc, baseRev) {
    return authedJSON('PUT', '/api/sync', { baseRevision: Number(baseRev) || 0, data: toBody(doc) }, 50000).then(function (r) {
      if (r.code === 'OFFLINE') return { ok: false, status: 0, code: 'OFFLINE', error: '网络不可用' };
      if (r.code === 'RELOGIN' || r.code === 'NO_AUTH') return { ok: false, status: 0, code: 'RELOGIN', error: '登录已过期，请重新登录' };
      if (r.code) return { ok: false, status: 0, code: r.code, error: '请求失败，请稍后重试' };
      var resp = isObj(r.resp) ? r.resp : {};
      if (r.status === 200 && resp.ok === true) {
        return {
          ok: true, status: 200,
          revision: Number(resp.revision) || 0,
          doc: isObj(resp.data) ? toBody(resp.data) : null,
          merged: !!resp.merged,
          conflicts: Array.isArray(resp.conflicts) ? resp.conflicts : []
        };
      }
      if (r.status === 409) {
        return { ok: false, status: 409, code: toStr(resp.code) || 'CONFLICT', error: toStr(resp.error) || '云端数据有变化', revision: Number(resp.revision) || 0 };
      }
      var e = errFromResp(resp);
      e.status = r.status;
      return e;
    });
  }

  /* ---------- 并集合并（无共同基线；用于版本冲突后的重试） ---------- */
  function entityName(v) {
    if (!isObj(v)) return '?';
    if (toStr(v.name)) return toStr(v.name);
    if (toStr(v.title)) return toStr(v.title);
    var id = toStr(v.id);
    return id.length > 8 ? id.slice(0, 8) : '?';
  }
  function updatedAtOf(v) { return isObj(v) && isFinite(Number(v.updatedAt)) ? Number(v.updatedAt) : 0; }
  function jsonEq(a, b) { return canonical(a) === canonical(b); }

  function mergeCollection(cloudArr, localArr, label, preferCloud, conflicts) {
    var slots = {};
    var order = [];
    var add = function (arr, which) {
      for (var i = 0; i < arr.length; i++) {
        var raw = arr[i];
        if (!isObj(raw)) continue;
        var id = toStr(raw.id);
        if (!id) continue;
        if (!slots[id]) { slots[id] = {}; order.push(id); }
        slots[id][which] = raw;
      }
    };
    add(cloudArr, 'c');
    add(localArr, 'l');
    var out = [];
    var resolveBoth = function (l, c) {
      if (preferCloud || !(updatedAtOf(l) > updatedAtOf(c))) {
        conflicts.push(label + '「' + entityName(c) + '」两边都有且不一致，已保留云端版本');
        return c;
      }
      conflicts.push(label + '「' + entityName(l) + '」两边都有且不一致，已保留较新的本机版本');
      return l;
    };
    for (var k = 0; k < order.length; k++) {
      var sl = slots[order[k]];
      if (sl.c && sl.l) out.push(jsonEq(sl.c, sl.l) ? sl.c : resolveBoth(sl.l, sl.c));
      else if (sl.c) out.push(sl.c);
      else if (sl.l) out.push(sl.l);
    }
    return out;
  }

  /** 登录衔接 / 冲突重试时的合并：先做同义归一（默认分类按方向+名称、账单事项只留云端），再并集合并 */
  function mergeDocs(cloud, local) {
    var adj = toBody(local);
    var conflicts = [];
    var cloudCat = {};
    cloud.categories.forEach(function (c) {
      if (isObj(c) && toStr(c.kind) && toStr(c.name) && toStr(c.id)) cloudCat[c.kind + '|' + c.name] = c.id;
    });
    var catRemap = {};
    adj.categories = adj.categories.filter(function (c) {
      if (!isObj(c)) return true;
      var key = toStr(c.kind) + '|' + toStr(c.name);
      if (cloudCat[key] && cloudCat[key] !== c.id) { catRemap[c.id] = cloudCat[key]; return false; }
      return true;
    });
    var cloudLedgerId = '';
    cloud.items.forEach(function (it) { if (!cloudLedgerId && isObj(it) && it.type === 'money') cloudLedgerId = toStr(it.id); });
    var ledgerRemap = '';
    if (cloudLedgerId) {
      adj.items = adj.items.filter(function (it) {
        if (isObj(it) && it.type === 'money') { ledgerRemap = toStr(it.id); return false; }
        return true;
      });
    }
    adj.logs = adj.logs.map(function (l) {
      if (!isObj(l)) return l;
      var c2 = clone(l);
      if (ledgerRemap && c2.itemId === ledgerRemap) c2.itemId = cloudLedgerId;
      if (catRemap[c2.categoryId]) c2.categoryId = catRemap[c2.categoryId];
      return c2;
    });
    adj.recurring = adj.recurring.map(function (r) {
      if (!isObj(r)) return r;
      var c2 = clone(r);
      if (catRemap[c2.categoryId]) c2.categoryId = catRemap[c2.categoryId];
      return c2;
    });
    var out = { schemaVersion: SCHEMA_VERSION };
    out.items = mergeCollection(cloud.items, adj.items, '事项', false, conflicts);
    out.categories = mergeCollection(cloud.categories, adj.categories, '分类', true, conflicts);
    out.logs = mergeCollection(cloud.logs, adj.logs, '记录', false, conflicts);
    out.anniversaries = mergeCollection(cloud.anniversaries, adj.anniversaries, '日子', false, conflicts);
    out.recurring = mergeCollection(cloud.recurring, adj.recurring, '周期账单', false, conflicts);
    out.reminders = mergeCollection(cloud.reminders, adj.reminders, '提醒', false, conflicts);
    return { doc: out, conflicts: conflicts };
  }

  /* ---------- 推送并处理冲突 ---------- */
  function pushWithRecovery(doc, attempt) {
    var meta = getMeta(session.userId);
    return putDoc(doc, meta.rev).then(function (res) {
      if (res.ok) {
        var finalDoc = res.doc || toBody(doc);
        var h = hashDoc(finalDoc);
        setMeta(session.userId, res.revision, h, Date.now());
        sync.lastSyncAt = Date.now();
        sync.lastErr = '';
        sync.dirty = false;
        pendingDoc = null;
        remoteDoc = finalDoc;
        var localChanged = h !== hashDoc(doc);
        var mergedOther = res.merged || localChanged;
        if (mergedOther) sync.seq++; // 服务端合并结果与刚提交的不同 → 通知界面重新加载
        return { ok: true, savedAt: Date.now(), merged: res.merged, conflicts: res.conflicts, serverDoc: mergedOther ? finalDoc : null };
      }
      if (res.status === 409 && !attempt) {
        // 版本落后 / 云端已有数据：拉取云端最新，并集合并后用最新版本号重试一次
        return fetchRemote().then(function (fr) {
          if (!fr.ok) return res;
          if (fr.revision === 0) {
            setMeta(session.userId, 0, '', Date.now());
            return pushWithRecovery(doc, 1);
          }
          if (!fr.data) return res;
          var merged = mergeDocs(fr.data, doc);
          return putDoc(merged.doc, fr.revision).then(function (res2) {
            if (!res2.ok) return res2;
            var finalDoc = res2.doc || merged.doc;
            var h = hashDoc(finalDoc);
            setMeta(session.userId, res2.revision, h, Date.now());
            sync.lastSyncAt = Date.now();
            sync.lastErr = '';
            sync.dirty = false;
            pendingDoc = null;
            remoteDoc = finalDoc;
            sync.seq++;
            return { ok: true, savedAt: Date.now(), merged: true, conflicts: merged.conflicts.concat(res2.conflicts || []), serverDoc: finalDoc };
          });
        });
      }
      return res;
    });
  }

  function save(state) {
    if (!loggedIn()) return Promise.resolve({ ok: false, code: 'NO_AUTH', error: '请先登录' });
    if (session.needLogin) return Promise.resolve({ ok: false, code: 'RELOGIN', error: '登录已过期，请重新登录' });
    var doc = toBody(state);
    var meta = getMeta(session.userId);
    var h = hashDoc(doc);
    if (meta.rev > 0 && meta.lastHash === h) { sync.dirty = false; return Promise.resolve({ ok: true, savedAt: Date.now() }); }
    if (sync.syncing) {
      // 与拉取撞车：排到微任务后再试（此时拉取很快结束）
      return new Promise(function (resolve) {
        setTimeout(function () { save(doc).then(resolve); }, 120);
      });
    }
    sync.syncing = true;
    return pushWithRecovery(doc, 0).catch(function (e) { return { ok: false, code: 'SAVE_FAILED', error: String(e && e.message || e) }; }).then(function (res) {
      sync.syncing = false;
      if (!res.ok) finishSaveFail(res, doc);
      return finishSaveResult(res);
    });
  }

  function finishSaveFail(res, doc) {
    sync.dirty = true;
    pendingDoc = toBody(doc);
    markErrFromResult(res);
  }

  function finishSaveResult(res) {
    if (res.ok) return { ok: true, savedAt: res.savedAt || Date.now() };
    if (res.code === 'OFFLINE' || res.code === 'NETWORK') return { ok: false, code: 'OFFLINE', error: '网络不可用，数据未能保存到云端，请联网后重试' };
    if (res.code === 'RELOGIN' || res.code === 'NO_AUTH') return { ok: false, code: 'RELOGIN', error: '登录已过期，请重新登录' };
    if (res.code === 'VALIDATION_FAILED') return { ok: false, code: 'VALIDATION_FAILED', error: res.error || '数据校验未通过，未能保存' };
    return { ok: false, code: res.code || 'SAVE_FAILED', error: res.error || '保存到云端失败，请稍后重试' };
  }

  function load() {
    if (!loggedIn()) return Promise.resolve({ ok: false, code: 'NO_AUTH', error: '请先登录' });
    if (session.needLogin) return Promise.resolve({ ok: false, code: 'RELOGIN', error: '登录已过期，请重新登录' });
    return fetchRemote().then(function (fr) {
      if (!fr.ok) {
        if (fr.code !== 'RELOGIN' && fr.code !== 'NO_AUTH') markErrFromResult(fr);
        return { ok: false, code: fr.code || 'NETWORK', error: fr.error || '读取云端数据失败，请检查网络后重试' };
      }
      var doc;
      if (fr.revision > 0 && fr.data) {
        doc = fr.data;
        setMeta(session.userId, fr.revision, hashDoc(doc), Date.now());
        sync.lastSyncAt = Date.now();
      } else {
        // 云端还没有数据：给一份初始文档，第一次保存时创建云端第一版
        doc = (pendingDoc && hasContent(pendingDoc)) ? pendingDoc : initialDoc();
        setMeta(session.userId, 0, '', Date.now());
      }
      remoteDoc = toBody(doc);
      sync.lastErr = '';
      return { ok: true, data: clone(doc), source: 'cloud' };
    });
  }

  function syncNow() {
    if (!loggedIn()) return Promise.resolve(mapError('NO_AUTH'));
    if (session.needLogin) return Promise.resolve(mapError('RELOGIN'));
    if (sync.syncing) return Promise.resolve({ ok: true, changed: false, busy: true });
    sync.syncing = true;
    var chain = Promise.resolve();
    if (pendingDoc) {
      chain = pushWithRecovery(pendingDoc, 0).then(function (res) {
        if (!res.ok) return res;
        return null;
      });
    }
    return chain.then(function (saveRes) {
      if (saveRes && !saveRes.ok) {
        markErrFromResult(saveRes);
        sync.syncing = false;
        return finishSaveResult(saveRes);
      }
      return fetchRemote().then(function (fr) {
        sync.syncing = false;
        if (!fr.ok) {
          if (fr.code !== 'RELOGIN' && fr.code !== 'NO_AUTH') markErrFromResult(fr);
          return { ok: false, code: fr.code || 'NETWORK', error: fr.error || '网络不可用' };
        }
        sync.lastErr = '';
        var meta = getMeta(session.userId);
        if (fr.revision === 0) return { ok: true, changed: false, revision: 0 };
        if (!fr.data) return { ok: true, changed: false, revision: fr.revision };
        var h = hashDoc(fr.data);
        if (fr.revision === meta.rev && h === meta.lastHash) {
          sync.lastSyncAt = meta.lastSyncAt || sync.lastSyncAt;
          return { ok: true, changed: false, revision: fr.revision };
        }
        setMeta(session.userId, fr.revision, h, Date.now());
        sync.lastSyncAt = Date.now();
        remoteDoc = fr.data;
        sync.dirty = false;
        sync.seq++;
        return { ok: true, changed: true, data: clone(fr.data), merged: false, revision: fr.revision };
      });
    });
  }

  function syncResolve(mode) {
    if (!loggedIn() || !sessionValid()) return Promise.resolve(mapError('RELOGIN'));
    if (mode === 'cloud') {
      return fetchRemote().then(function (fr) {
        if (!fr.ok) return fr;
        if (fr.revision === 0 || !fr.data) {
          sync.dirty = false; pendingDoc = null; sync.lastErr = '';
          return { ok: true, changed: false, revision: 0 };
        }
        setMeta(session.userId, fr.revision, hashDoc(fr.data), Date.now());
        remoteDoc = fr.data; sync.lastSyncAt = Date.now(); sync.dirty = false; pendingDoc = null; sync.lastErr = ''; sync.seq++;
        return { ok: true, changed: true, resolved: 'cloud', data: clone(fr.data), revision: fr.revision };
      });
    }
    if (mode === 'local') {
      var doc = pendingDoc || remoteDoc || initialDoc();
      return fetchRemote().then(function (fr) {
        var baseRev = fr.ok ? fr.revision : getMeta(session.userId).rev;
        return putDoc(doc, baseRev).then(function (res) {
          if (!res.ok) { markErrFromResult(res); return finishSaveResult(res); }
          var finalDoc = res.doc || doc;
          setMeta(session.userId, res.revision, hashDoc(finalDoc), Date.now());
          sync.lastSyncAt = Date.now(); sync.dirty = false; pendingDoc = null; sync.lastErr = ''; remoteDoc = finalDoc;
          return { ok: true, resolved: 'local', applied: true, changed: false, revision: res.revision };
        });
      });
    }
    return Promise.resolve({ ok: false, code: 'BAD_REQUEST', error: '未知的选择' });
  }

  /* ============================ 账号 / 资料接口 ============================ */
  function doLoginRaw(identifier, password) {
    return rawJSON('POST', '/api/auth/login', '', { identifier: identifier, password: password, device: deviceName() }, 20000).then(function (r) {
      if (r.err) return netErr();
      return normalizeResp(r.status, r.resp);
    });
  }

  function completeLogin(resp) {
    var u = isObj(resp.user) ? resp.user : {};
    if (!toStr(u.id)) return { ok: false, code: 'SERVER_ERROR', error: '服务器返回的账号信息不完整' };
    adoptSession(resp);
    return { ok: true, mode: 'usedCloud', user: u, needReload: true };
  }

  function authLogin(p) {
    p = isObj(p) ? p : {};
    if (loggedIn()) return Promise.resolve({ ok: false, code: 'ALREADY_LOGGED_IN', error: '请先退出当前账号，再登录其他账号' });
    return doLoginRaw(toStr(p.identifier).trim(), toStr(p.password)).then(function (resp) {
      if (resp.ok !== true) return resp;
      return completeLogin(resp);
    });
  }

  function authRegister(p) {
    p = isObj(p) ? p : {};
    if (loggedIn()) return Promise.resolve({ ok: false, code: 'ALREADY_LOGGED_IN', error: '请先退出当前账号，再注册新账号' });
    return rawJSON('POST', '/api/auth/register', '', {
      username: toStr(p.username), password: toStr(p.password), email: toStr(p.email), code: toStr(p.code), agree: !!p.agree, device: deviceName()
    }, 20000).then(function (r) {
      if (r.err) return netErr();
      return normalizeResp(r.status, r.resp);
    }).then(function (resp) {
      if (resp.ok !== true) return resp;
      var out = completeLogin(resp);
      if (out.ok) out.mode = 'initialized';
      return out;
    });
  }

  function authRelogin(p) {
    p = isObj(p) ? p : {};
    if (!loggedIn()) return Promise.resolve({ ok: false, code: 'NO_AUTH', error: '当前未登录' });
    return doLoginRaw(toStr(p.identifier).trim(), toStr(p.password)).then(function (resp) {
      if (resp.ok !== true) return resp;
      var u = isObj(resp.user) ? resp.user : {};
      if (!toStr(u.id)) return { ok: false, code: 'SERVER_ERROR', error: '服务器返回的账号信息不完整' };
      adoptSession(resp);
      return { ok: true, mode: 'relogin', user: u, needReload: true };
    });
  }

  function authLogout(p) {
    p = isObj(p) ? p : {};
    if (!loggedIn()) return Promise.resolve({ ok: true, loggedIn: false });
    var force = !!p.force;
    if (!force && (sync.dirty || pendingDoc)) {
      return Promise.resolve({ ok: false, code: 'PENDING_SYNC', pending: true, error: '还有改动尚未保存到云端' });
    }
    var refresh = session.refreshToken || '';
    var done = function () {
      session = null; saveSession(); resetSyncForSwitch();
      return { ok: true, loggedIn: false, pending: false };
    };
    if (!refresh) return Promise.resolve(done());
    return rawJSON('POST', '/api/auth/logout', '', { refreshToken: refresh }, 5000).then(done, done);
  }

  function accountDelete(p) {
    p = isObj(p) ? p : {};
    if (!loggedIn()) return Promise.resolve(mapError('NO_AUTH'));
    return authedResult('POST', '/api/account/delete', { password: toStr(p.password) }, 20000).then(function (res) {
      if (res.ok === true) { session = null; saveSession(); resetSyncForSwitch(); }
      return res;
    });
  }

  function registerCode(p) {
    p = isObj(p) ? p : {};
    return rawJSON('POST', '/api/auth/register/code', '', { email: toStr(p.email) }, 20000).then(function (r) {
      if (r.err) return netErr();
      return normalizeResp(r.status, r.resp);
    });
  }

  function authForgot(p) {
    p = isObj(p) ? p : {};
    return rawJSON('POST', '/api/auth/forgot', '', { email: toStr(p.email) }, 20000).then(function (r) {
      if (r.err) return netErr();
      return normalizeResp(r.status, r.resp);
    });
  }

  function authReset(p) {
    p = isObj(p) ? p : {};
    return rawJSON('POST', '/api/auth/reset', '', { email: toStr(p.email), code: toStr(p.code), newPassword: toStr(p.newPassword) }, 20000).then(function (r) {
      if (r.err) return netErr();
      return normalizeResp(r.status, r.resp);
    });
  }

  /* ============================ 偏好（只存提醒天数等界面偏好） ============================ */
  function prefsPayload() {
    return {
      ok: true,
      prefs: {
        window: { x: 0, y: 0, width: 0, height: 0 },
        autoBackup: { enabled: false, dir: '', keep: 7, lastAt: 0 },
        trayDisabled: false,
        remind: {
          billDays: prefs.remindBillDays, eventDays: prefs.remindEventDays, popupDisabled: prefs.remindPopupDisabled,
          itemRemind: prefs.remindItemRemind, billRemind: prefs.remindBillRemind
        }
      },
      autoStart: false,
      defaultBackupDir: ''
    };
  }

  function savePrefs(patch) {
    if (!isObj(patch)) return { ok: false, error: '参数格式错误' };
    var next = {
      remindBillDays: prefs.remindBillDays, remindEventDays: prefs.remindEventDays, remindPopupDisabled: prefs.remindPopupDisabled,
      remindItemRemind: prefs.remindItemRemind, remindBillRemind: prefs.remindBillRemind
    };
    if (isObj(patch.remind)) {
      var rm = patch.remind;
      var checkInt = function (v, msg) {
        var f = Number(v);
        if (!isFinite(f) || f < 0 || f > 365 || Math.floor(f) !== f) return { err: msg };
        return { val: f };
      };
      if ('billDays' in rm) { var a = checkInt(rm.billDays, '账单提醒默认提前天数需为 0–365 的整数'); if (a.err) return { ok: false, error: a.err }; next.remindBillDays = a.val; }
      if ('eventDays' in rm) { var b = checkInt(rm.eventDays, '事件提醒默认提前天数需为 0–365 的整数'); if (b.err) return { ok: false, error: b.err }; next.remindEventDays = b.val; }
      if ('popupDisabled' in rm) next.remindPopupDisabled = !!rm.popupDisabled;
      if ('itemRemind' in rm) next.remindItemRemind = !!rm.itemRemind;
      if ('billRemind' in rm) next.remindBillRemind = !!rm.billRemind;
    }
    prefs = next;
    lsSet(LS_PREFS, { remind: {
      billDays: prefs.remindBillDays, eventDays: prefs.remindEventDays, popupDisabled: prefs.remindPopupDisabled,
      itemRemind: prefs.remindItemRemind, billRemind: prefs.remindBillRemind
    } });
    return prefsPayload();
  }

  /* ============================ 备份导出 / 导入 ============================ */
  function pad2(n) { return ('0' + n).slice(-2); }
  function backupName() {
    var d = new Date();
    return 'BoLog-备份-' + d.getFullYear() + pad2(d.getMonth() + 1) + pad2(d.getDate()) + '-' + pad2(d.getHours()) + pad2(d.getMinutes()) + '.json';
  }

  function exportBackup(state) {
    var doc = toBody(state);
    var payload = { format: 'bolog-backup', version: 1, exportedAt: new Date().toISOString(), data: doc };
    var text = JSON.stringify(payload, null, 2);
    var name = backupName();
    try {
      var blob = new Blob([text], { type: 'application/json' });
      var url = URL.createObjectURL(blob);
      var a = document.createElement('a');
      a.href = url; a.download = name; a.rel = 'noopener';
      document.body.appendChild(a); a.click();
      setTimeout(function () { try { document.body.removeChild(a); URL.revokeObjectURL(url); } catch (e) {} }, 1500);
    } catch (e) {
      return { ok: false, error: '浏览器不支持导出文件' };
    }
    return { ok: true, path: name };
  }

  function parseBackupText(text) {
    var obj = null;
    try { obj = JSON.parse(text); } catch (e) { return { ok: false, error: '不是有效的 JSON 文件' }; }
    if (!isObj(obj) || obj.format !== 'bolog-backup') return { ok: false, error: '不是 BoLog 备份文件' };
    if (Number(obj.version) !== 1) return { ok: false, error: '备份版本不受支持（需要 v1）' };
    if (!isObj(obj.data)) return { ok: false, error: '备份缺少 data 字段' };
    var sv = Number(obj.data.schemaVersion);
    if (isFinite(sv) && sv > SCHEMA_VERSION) return { ok: false, error: '备份来自更新版本的 BoLog（数据版本 v' + sv + '），请升级后再导入' };
    var body = toBody(obj.data);
    return {
      ok: true,
      data: body,
      preview: {
        items: body.items.length, logs: body.logs.length, categories: body.categories.length,
        anniversaries: body.anniversaries.length, recurring: body.recurring.length, reminders: body.reminders.length,
        exportedAt: toStr(obj.exportedAt)
      }
    };
  }

  function importBackup() {
    return new Promise(function (resolve) {
      var input = document.createElement('input');
      input.type = 'file';
      input.accept = '.json,application/json';
      input.style.position = 'fixed'; input.style.left = '-9999px'; input.style.top = '0';
      document.body.appendChild(input);
      var settled = false;
      var finish = function (v) {
        if (settled) return; settled = true;
        try { document.body.removeChild(input); } catch (e) {}
        resolve(v);
      };
      input.addEventListener('change', function () {
        var f = input.files && input.files[0];
        if (!f) { finish({ ok: true, canceled: true }); return; }
        if (f.size > 20 * 1024 * 1024) { finish({ ok: false, error: '备份文件超过 20 MB，无法导入' }); return; }
        var fr = new FileReader();
        fr.onload = function () { finish(parseBackupText(String(fr.result || ''))); };
        fr.onerror = function () { finish({ ok: false, error: '读取备份文件失败' }); };
        fr.readAsText(f);
      });
      // 取消选择（iOS 上 focus 回来时 files 为空）时按取消处理
      window.addEventListener('focus', function once() {
        window.removeEventListener('focus', once);
        setTimeout(function () { if (!input.files || !input.files.length) finish({ ok: true, canceled: true }); }, 800);
      });
      try { input.click(); } catch (e) { finish({ ok: false, error: '无法打开文件选择' }); }
    });
  }

  function replaceData(data) {
    if (!loggedIn()) return Promise.resolve({ ok: false, code: 'NO_AUTH', error: '请先登录' });
    var doc = toBody(data);
    var meta = getMeta(session.userId);
    sync.syncing = true;
    return fetchRemote().then(function (fr) {
      var baseRev = fr.ok ? fr.revision : meta.rev;
      return putDoc(doc, baseRev).then(function (res) {
        sync.syncing = false;
        if (!res.ok) {
          if (res.status === 409 && fr.ok) {
            return putDoc(doc, fr.revision).then(function (res2) {
              if (!res2.ok) return { ok: false, error: res2.error || '导入失败' };
              var fd = res2.doc || doc;
              setMeta(session.userId, res2.revision, hashDoc(fd), Date.now());
              remoteDoc = fd; sync.lastSyncAt = Date.now(); sync.lastErr = ''; sync.dirty = false; pendingDoc = null; sync.seq++;
              return { ok: true, data: clone(fd) };
            });
          }
          return { ok: false, error: res.error || '导入失败，请稍后重试' };
        }
        var finalDoc = res.doc || doc;
        setMeta(session.userId, res.revision, hashDoc(finalDoc), Date.now());
        remoteDoc = finalDoc; sync.lastSyncAt = Date.now(); sync.lastErr = ''; sync.dirty = false; pendingDoc = null; sync.seq++;
        return { ok: true, data: clone(finalDoc) };
      });
    });
  }

  function resetData(opts) {
    opts = isObj(opts) ? opts : {};
    if (!loggedIn()) return Promise.resolve({ ok: false, code: 'NO_AUTH', error: '请先登录' });
    return fetchRemote().then(function (fr) {
      if (!fr.ok) return { ok: false, error: '网络不可用，无法重置云端数据' };
      var baseRev = fr.revision;
      var cur = fr.data || toBody(null);
      var now = Date.now();
      var fresh = initialDoc();
      var next = { schemaVersion: SCHEMA_VERSION, items: [], categories: [], logs: [], anniversaries: [], recurring: [], reminders: [] };
      if (opts.items) next.items = fresh.items;
      else next.items = cur.items.filter(function (it) { return !(isObj(it) && it.deletedAt != null); }).map(function (it) { var c = clone(it); delete c.remindLastDate; return c; });
      if (opts.reminders) next.reminders = [];
      else next.reminders = cur.reminders.map(function (r) { var c = clone(r); if (isObj(c)) delete c.lastNotifiedDate; return c; });
      if (opts.recurring) next.recurring = [];
      else next.recurring = cur.recurring.map(function (r) { var c = clone(r); if (isObj(c)) delete c.lastNotifiedDate; return c; });
      if (opts.categories) next.categories = fresh.categories;
      else next.categories = cur.categories;
      sync.syncing = true;
      return putDoc(next, baseRev).then(function (res) {
        sync.syncing = false;
        if (!res.ok) return { ok: false, error: res.error || '重置失败，请稍后重试' };
        var fd = res.doc || next;
        setMeta(session.userId, res.revision, hashDoc(fd), Date.now());
        remoteDoc = fd; sync.lastSyncAt = Date.now(); sync.lastErr = ''; sync.dirty = false; pendingDoc = null; sync.seq++;
        return { ok: true, data: clone(fd) };
      });
    });
  }

  /* ============================ 后台拉取（感知其它设备改动） ============================ */
  function backgroundPull() {
    if (!loggedIn() || !sessionValid() || sync.syncing) return;
    if (typeof document !== 'undefined' && document.hidden) return;
    syncNow().catch(function () {});
  }
  var pollTimer = setInterval(backgroundPull, POLL_MS);
  try {
    window.addEventListener('online', function () { setTimeout(backgroundPull, 600); });
    document.addEventListener('visibilitychange', function () { if (!document.hidden) setTimeout(backgroundPull, 400); });
  } catch (e) { /* ignore */ }

  /* ============================ window.bolog ============================ */
  window.bolog = {
    isWeb: true,
    version: APP_VERSION,
    apiBase: API_BASE,

    /* 数据（云端直读直写） */
    load: load,
    save: save,
    replaceData: replaceData,
    resetData: resetData,
    exportBackup: exportBackup,
    importBackup: importBackup,
    info: function () {
      return {
        version: APP_VERSION, updateNotice: '', cloudEnabled: true,
        dataDir: '云端（账号同步）', dataFile: '', dataDirSource: 'cloud', fallbackReason: '', isWeb: true
      };
    },

    /* 桌面专属能力：网页版不支持 */
    openDataDir: function () { return { ok: false, error: '网页版的数据保存在云端，没有本机数据文件夹' }; },
    pickBackupDir: function () { return { ok: false, error: '网页版不支持自动备份到文件夹' }; },
    backupNow: function () { return { ok: false, error: '网页版不支持自动备份到文件夹' }; },
    checkUpdate: function () { return { ok: true, hasUpdate: false, latest: APP_VERSION }; },
    updateProgress: function () { return { ok: false }; },
    installUpdate: function () { return { ok: false, error: '网页版无需安装更新' }; },

    /* 偏好（仅提醒天数等界面设置） */
    getPrefs: function () { return prefsPayload(); },
    savePrefs: function (p) { return savePrefs(p); },

    /* 提醒：应用内到点弹层（对应 Windows 端自绘气泡）。iOS 在 app 前台不弹系统通知横幅，
     * 所以前台到点由这里在页面内提醒 + 播提醒音；后台/关闭时由服务端 Web Push 推送系统通知。 */
    showReminderPopup: function (p) {
      p = isObj(p) ? p : {};
      try {
        var root = document.getElementById('reminder-popup-root');
        if (!root) {
          root = document.createElement('div');
          root.id = 'reminder-popup-root';
          document.body.appendChild(root);
        }
        root.innerHTML = '';
        var mask = document.createElement('div');
        mask.className = 'rem-pop-mask';
        var card = document.createElement('div');
        card.className = 'rem-pop-card';
        card.setAttribute('role', 'alertdialog');
        card.setAttribute('aria-modal', 'true');
        var ico = document.createElement('div');
        ico.className = 'rem-pop-ico';
        ico.textContent = '🔔';
        var title = document.createElement('div');
        title.className = 'rem-pop-title';
        title.textContent = toStr(p.title) || 'BoLog 提醒';
        var body = document.createElement('div');
        body.className = 'rem-pop-body';
        body.textContent = toStr(p.body);
        var btn = document.createElement('button');
        btn.type = 'button';
        btn.className = 'btn btn-primary rem-pop-ok';
        btn.textContent = '知道了';
        var close = function () { try { root.innerHTML = ''; } catch (e) {} };
        btn.addEventListener('click', function (e) { e.stopPropagation(); close(); });
        mask.addEventListener('click', function (e) { if (e.target === mask) close(); });
        card.appendChild(ico); card.appendChild(title); card.appendChild(body); card.appendChild(btn);
        mask.appendChild(card);
        root.appendChild(mask);
        if (window.BoSfx) { try { window.BoSfx.play('remind'); } catch (e) {} }
        return { ok: true, shown: true };
      } catch (e) {
        return { ok: false, shown: false, error: '弹层显示失败' };
      }
    },
    hideReminderPopup: function () {
      try {
        var root = document.getElementById('reminder-popup-root');
        if (root) root.innerHTML = '';
      } catch (e) {}
      return { ok: true };
    },

    /* 账号 */
    getAuthState: function () { return statePayload(); },
    registerCode: function (p) { return registerCode(p); },
    authRegister: function (p) { return authRegister(p); },
    authLogin: function (p) { return authLogin(p); },
    authRelogin: function (p) { return authRelogin(p); },
    authLogout: function (p) { return authLogout(p); },
    authForgot: function (p) { return authForgot(p); },
    authReset: function (p) { return authReset(p); },
    accountDelete: function (p) { return accountDelete(p); },

    /* 个人资料 */
    me: function () { return authedResult('GET', '/api/me', null, 15000); },
    changeUsername: function (p) { p = isObj(p) ? p : {}; return authedResult('PUT', '/api/me/username', { username: toStr(p.username), password: toStr(p.password) }, 20000); },
    changePassword: function (p) { p = isObj(p) ? p : {}; return authedResult('PUT', '/api/me/password', { oldPassword: toStr(p.oldPassword), newPassword: toStr(p.newPassword) }, 20000); },
    emailCode: function (p) { p = isObj(p) ? p : {}; return authedResult('POST', '/api/me/email/code', { email: toStr(p.email) }, 20000); },
    changeEmail: function (p) { p = isObj(p) ? p : {}; return authedResult('PUT', '/api/me/email', { email: toStr(p.email), code: toStr(p.code) }, 20000); },
    uploadAvatar: function (p) { p = isObj(p) ? p : {}; return authedResult('POST', '/api/me/avatar', { data: toStr(p.data) }, 30000); },
    removeAvatar: function () { return authedResult('DELETE', '/api/me/avatar', null, 20000); },
    listDevices: function () { return authedResult('GET', '/api/me/devices', null, 15000); },
    revokeDevice: function (p) { p = isObj(p) ? p : {}; return authedResult('DELETE', '/api/me/devices/' + encodeURIComponent(toStr(p.id).trim()), null, 15000); },

    /* 同步 */
    syncNow: syncNow,
    syncResolve: function (p) { p = isObj(p) ? p : {}; return syncResolve(toStr(p.mode)); },
    syncState: function () { return syncState(); },

    /* 系统通知（Web Push） */
    pushKey: function () {
      return rawJSON('GET', '/api/push/key', '', null, 15000).then(function (r) {
        if (r.err) return netErr();
        return normalizeResp(r.status, r.resp);
      });
    },
    pushSubscribe: function (p) {
      p = isObj(p) ? p : {};
      var keys = isObj(p.keys) ? p.keys : {};
      return authedResult('POST', '/api/push/subscribe', {
        endpoint: toStr(p.endpoint), keys: { p256dh: toStr(keys.p256dh), auth: toStr(keys.auth) },
        tzOffset: Number(p.tzOffset) || 0, billDays: Number(p.billDays), eventDays: Number(p.eventDays), ua: toStr(p.ua)
      }, 20000);
    },
    pushUnsubscribe: function (p) {
      p = isObj(p) ? p : {};
      return authedResult('POST', '/api/push/unsubscribe', { endpoint: toStr(p.endpoint) }, 15000);
    },
    pushStatus: function () { return authedResult('GET', '/api/push/status', null, 15000); },
    pushTest: function (delay) { return authedResult('POST', '/api/push/test', delay ? { delay: Number(delay) || 0 } : null, 20000); },

    /* 外链 */
    openExternal: function (p) {
      p = isObj(p) ? p : {};
      var url = toStr(p.url);
      if (!/^https?:\/\//i.test(url)) return { ok: false, error: '不支持的链接' };
      try { window.open(url, '_blank', 'noopener,noreferrer'); } catch (e) {}
      return { ok: true };
    }
  };

  window.addEventListener('pagehide', function () { try { clearInterval(pollTimer); } catch (e) {} });

  // PWA：注册 Service Worker（仅缓存应用外壳，方便添加到主屏幕后离线打开页面外壳）
  if ('serviceWorker' in navigator && window.isSecureContext) {
    window.addEventListener('load', function () {
      try { navigator.serviceWorker.register('./sw.js').catch(function () {}); } catch (e) {}
    });
  }
})();
