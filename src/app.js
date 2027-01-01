(function(){
  'use strict';

  /* ================= utils ================= */
  const pad = n => String(n).padStart(2, '0');
  const WEEK = ['日','一','二','三','四','五','六'];
  const R = window.BoReminders;
  function fmtDate(d){ return d.getFullYear() + '-' + pad(d.getMonth()+1) + '-' + pad(d.getDate()); }
  function dstr(s){ const a = s.split('-').map(Number); return new Date(a[0], a[1]-1, a[2]); }
  function addDays(s, n){ const d = dstr(s); d.setDate(d.getDate()+n); return fmtDate(d); }
  function md(s){ const d = dstr(s); return (d.getMonth()+1) + '月' + d.getDate() + '日'; }
  function wk(s){ return '周' + WEEK[dstr(s).getDay()]; }
  let TODAY = fmtDate(new Date());
  function refreshToday(){
    const now = fmtDate(new Date());
    if(now === TODAY) return;
    const was = TODAY;
    TODAY = now;
    if(ui && ui.viewDate === was) ui.viewDate = now;
    if(ui && ui.byday){
      if(ui.byday.mode !== 'range' && ui.byday.date === was) ui.byday.date = now;
      if(ui.byday.mode === 'range' && ui.byday.end === was) ui.byday.end = now;
    }
    purgeExpiredLocal();
    if(ui) render();
  }
  /** 本地清理已满 30 天的回收站事项（正常由 Go 层在保存时清理；这里兜底跨天常驻场景） */
  function purgeExpiredLocal(){
    if(!state) return;
    const dead = new Set();
    state.items.forEach(i => { if(isDeleted(i) && deleteRemainDays(i) <= 0) dead.add(i.id); });
    if(!dead.size) return;
    state.items = state.items.filter(i => !dead.has(i.id));
    const ts = nowTs();
    const kept = state.logs.filter(l => !dead.has(l.itemId));
    const keptIds = new Set(kept.map(l => l.id));
    state.logs.forEach(l => { if(l && !keptIds.has(l.id)) rollbackBillForLog(l, ts); });
    state.logs = kept;
    if(ui && ui.review && dead.has(ui.review.itemId)) ui.review.itemId = null;
    persist();
  }
  function esc(s){ return String(s == null ? '' : s).replace(/[&<>"']/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c])); }
  function fmtVal(n){ const v = Number(n); return String(Math.round(v*100)/100); }
  function money(n){ return '¥' + Number(n).toLocaleString('zh-CN', {minimumFractionDigits:2, maximumFractionDigits:2}); }
  function signedMoney(n){ return n < 0 ? '-' + money(-n) : money(n); }
  function genId(){ return crypto.randomUUID(); }

  const TYPES = {
    check: {label:'打卡', desc:'完成后打卡记录'},
    number:{label:'记数', desc:'记录数值变化'},
    money: {label:'账单', desc:'记录收入与支出'}
  };
  function typeColor(t){ return t === 'check' ? 'sage' : t === 'number' ? 'blue' : 'apricot'; }

  const ICON_CHECK = '<svg viewBox="0 0 24 24" width="21" height="21" fill="none" stroke="currentColor" stroke-width="2.8" stroke-linecap="round" stroke-linejoin="round"><path d="M5 12.5l4.5 4.5L19 7.5"/></svg>';
  const ICON_CAL = '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><rect x="3.5" y="5" width="17" height="15.5" rx="3"/><path d="M3.5 10h17M8 3v4M16 3v4"/></svg>';
  const SPROUT = '<svg class="sprout" width="34" height="34" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"><path d="M12 21v-8"/><path d="M12 13c0-4.2 3-7 8-7 0 4.2-3.4 7-8 7z"/><path d="M12 16.5c0-3-2.4-5-6-5 0 3 2.4 5 6 5z"/></svg>';

  /* ================= state ================= */
  const api = window.bolog;
  const WEB = !!(api && api.isWeb);
  let state = null;
  let ui = null;
  let appInfo = null;
  let appPrefs = null;
  let appSync = null;
  let authInfo = null;
  let updateChecking = false;
  let updateTimer = null;
  let updateInstalling = false;
  let pollTimer = null;
  let updateState = { status:'idle', checkedAt:0, latest:'', notes:'', size:0, mandatory:false, minVersion:'', error:'' };

  function freshUi(){
    return {
      page: 'today',
      viewDate: TODAY,
      review: { tab:'overview', itemId:null, range:'30', start:'', end:'', moneyKind:'expense', moneyTrend:null },
      byday: { mode:'day', date:null, start:'', end:'' },
      bills: { tab:'review' },
      justChecked: null,
      _focusCat: null
    };
  }
  let saveChain = Promise.resolve();
  function persist(){
    const snapshot = JSON.parse(JSON.stringify(state));
    saveChain = saveChain
      .then(() => api.save(snapshot))
      .then(res => {
        if(!res || !res.ok) throw new Error((res && res.error) || '未知错误');
      })
      .catch(err => { toast('保存失败：' + (err && err.message ? err.message : err)); });
    return saveChain;
  }
  function nowTs(){ return Date.now(); }

  /* ================= lookups ================= */
  const DAY_MS = 24 * 60 * 60 * 1000;
  const DELETE_TTL_MS = 30 * DAY_MS;
  function isDeleted(it){ return !!it && typeof it.deletedAt === 'number'; }
  function deleteRemainDays(it){
    const left = (it.deletedAt + DELETE_TTL_MS) - Date.now();
    return Math.max(0, Math.ceil(left / DAY_MS));
  }
  function itemLabel(it){ return it && it.type === 'money' ? '账单' : (it ? it.name : ''); }
  function itemById(id){ return state.items.find(i => i.id === id); }
  function ledgerAny(){ return state.items.find(i => i.type === 'money') || null; }
  function liveItems(){ return state.items.filter(i => !isDeleted(i)); }
  function itemOrder(it){ return (typeof it.order === 'number' && isFinite(it.order)) ? it.order : it.createdAt; }
  function itemCmp(a, b){ return (itemOrder(a) - itemOrder(b)) || (a.createdAt - b.createdAt); }
  function nextItemOrder(){ return state.items.reduce((m, i) => Math.max(m, itemOrder(i)), 0) + 1; }
  function activeItems(){ return state.items.filter(i => i.active && !isDeleted(i)).sort(itemCmp); }
  function itemByName(name, type, exceptId){ return state.items.find(i => i.name === name && i.type === type && i.id !== exceptId) || null; }
  function logsOf(itemId){ return state.logs.filter(l => l.itemId === itemId); }
  function dateLogs(date){
    return state.logs.filter(l => {
      if(l.date !== date) return false;
      const it = itemById(l.itemId);
      return !!it && !isDeleted(it);
    }).sort((a,b) => a.createdAt - b.createdAt);
  }
  function checkLog(itemId, date){ return state.logs.find(l => l.itemId === itemId && l.date === date); }
  function numberLog(itemId, date){ return state.logs.find(l => l.itemId === itemId && l.date === date); }
  function catById(id){ return state.categories.find(c => c.id === id); }
  function catName(id){ const c = catById(id); return c ? c.name : '未分类'; }

  /* ================= 提醒（v1.4）辅助 ================= */
  function remindPrefs(){
    const p = (appPrefs && appPrefs.prefs && appPrefs.prefs.remind) || {};
    return {
      billDays: (typeof p.billDays === 'number' && p.billDays >= 0) ? p.billDays : 7,
      eventDays: (typeof p.eventDays === 'number' && p.eventDays >= 0) ? p.eventDays : 1,
      popupDisabled: !!p.popupDisabled,
      itemRemind: p.itemRemind !== false,
      billRemind: p.billRemind !== false
    };
  }
  function nowMinutes(){ return R.nowMinutesOf(new Date()); }
  function ensureStateShape(){
    if(!state) return;
    if(!Array.isArray(state.items)) state.items = [];
    if(!Array.isArray(state.categories)) state.categories = [];
    if(!Array.isArray(state.logs)) state.logs = [];
    if(!Array.isArray(state.anniversaries)) state.anniversaries = [];
    if(!Array.isArray(state.recurring)) state.recurring = [];
    if(!Array.isArray(state.reminders)) state.reminders = [];
  }
  function attrDate(s){ return esc(s || TODAY); }
  function activeLedger(){
    const l = ledgerAny();
    return (l && !isDeleted(l) && l.active) ? l : null;
  }
  /** 日期 + 可选时间（HH:mm / HH:mm:ss）→ 「1月10日 周日 09:00」 */
  function whenLabel(date, time){
    return md(date) + ' ' + wk(date) + (time ? ' ' + R.fmtTime(time) : '');
  }
  /** 某周期账单最近一次入账的流水日期（通过 log.recurringId 关联） */
  function lastPaidOf(r){
    let best = '';
    (state.logs || []).forEach(l => {
      if(!l || l.recurringId !== r.id) return;
      const it = itemById(l.itemId);
      if(!it || isDeleted(it)) return;
      if(l.date && l.date > best) best = l.date;
    });
    return best;
  }
  /** 某个续费流水是否落在「今天」所在的周期里（每月按自然月、每年按自然年） */
  function isSameCyclePeriod(bill, date, today){
    if(!bill || !date || !today) return false;
    return bill.cycle === 'yearly' ? date.slice(0,4) === today.slice(0,4) : date.slice(0,7) === today.slice(0,7);
  }
  /** 落在这个周期内的续费流水（只算未删除账单下的记录） */
  function cycleLogsOf(bill, today){
    return (state.logs || []).filter(l => {
      if(!l || l.recurringId !== bill.id || !isSameCyclePeriod(bill, l.date, today)) return false;
      const it = itemById(l.itemId);
      return !!it && !isDeleted(it);
    });
  }
  /** 旧版本遗留状态修复：续费流水已被删除、但下次付费日仍被顺延的账单，在没有任何续费流水时恢复到下一个应付日 */
  function healStaleBillState(){
    if(!state || !Array.isArray(state.recurring) || !state.recurring.length) return false;
    let changed = false;
    const ts = nowTs();
    state.recurring.forEach(bill => {
      if(!bill || !bill.nextDate) return;
      if((state.logs || []).some(l => l && l.recurringId === bill.id)) return;
      const dueNow = R.nextBillDate(bill, TODAY);
      if(dueNow && bill.nextDate > dueNow){
        bill.nextDate = dueNow;
        delete bill.lastNotifiedDate;
        bill.updatedAt = ts;
        changed = true;
      }
    });
    return changed;
  }
  /** 删除周期记账生成的续费流水后，把账单的下次付费日回退到该笔续费对应的应付日（支付状态重置），并允许本期重新提醒 */
  function rollbackBillForLog(log, ts){
    if(!log || !log.recurringId) return false;
    const bill = (state.recurring || []).find(b => b && b.id === log.recurringId);
    if(!bill) return false;
    const due = R.billDueAfterLogRemoved(bill, log, bill.nextDate);
    if(!due) return false;
    bill.nextDate = due;
    delete bill.lastNotifiedDate;
    bill.updatedAt = ts || nowTs();
    return true;
  }

  /* ================= toast / overlay ================= */
  function toast(msg){
    const root = document.getElementById('toast-root');
    const el = document.createElement('div');
    el.className = 'toast';
    el.textContent = msg;
    root.appendChild(el);
    setTimeout(() => { el.classList.add('out'); setTimeout(() => el.remove(), 280); }, 1900);
  }

  let keyHandler = null;
  document.addEventListener('keydown', e => { if(keyHandler) keyHandler(e); });

  function openOverlay(html){
    const root = document.getElementById('overlay-root');
    root.innerHTML = html;
    const overlay = root.firstElementChild;
    const close = () => { root.innerHTML = ''; keyHandler = null; };
    overlay.addEventListener('mousedown', e => { if(e.target === overlay) close(); });
    overlay.querySelectorAll('[data-close]').forEach(b => b.addEventListener('click', close));
    return {overlay, close};
  }

  function confirmDialog(opt){
    const danger = opt.danger !== false;
    const {overlay, close} = openOverlay(
      '<div class="overlay"><div class="modal" style="max-width:380px">' +
        '<div class="modal-head"><h3>' + esc(opt.title) + '</h3><button class="x-btn" data-close>×</button></div>' +
        '<p class="dialog-text">' + opt.text + '</p>' +
        '<div class="modal-foot"><button class="btn btn-soft" data-close>' + esc(opt.cancelText || '取消') + '</button>' +
        '<button class="btn ' + (danger ? 'btn-danger' : 'btn-primary') + '" id="dlg-ok">' + esc(opt.okText || '确定') + '</button></div>' +
      '</div></div>');
    const ok = () => { close(); if(opt.onOk) opt.onOk(); };
    overlay.querySelector('#dlg-ok').addEventListener('click', ok);
    keyHandler = e => {
      if(e.key === 'Escape') close();
      if(e.key === 'Enter'){ e.preventDefault(); ok(); }
    };
  }

  function infoDialog(text){
    const {overlay, close} = openOverlay(
      '<div class="overlay"><div class="modal" style="max-width:380px">' +
        '<div class="modal-head"><h3>提示</h3><button class="x-btn" data-close>×</button></div>' +
        '<p class="dialog-text">' + esc(text) + '</p>' +
        '<div class="modal-foot"><button class="btn btn-primary" id="dlg-ok">知道了</button></div>' +
      '</div></div>');
    overlay.querySelector('#dlg-ok').addEventListener('click', close);
    keyHandler = e => { if(e.key === 'Escape' || e.key === 'Enter'){ e.preventDefault(); close(); } };
  }

  /* ================= render root ================= */
  const mainEl = document.getElementById('main');
  function render(){
    document.querySelectorAll('.nav-btn').forEach(b => b.classList.toggle('active', b.dataset.page === ui.page));
    if(ui.page === 'today') renderToday();
    else if(ui.page === 'review') renderReviewTab();
    else if(ui.page === 'anniversaries') renderAnniversaries();
    else if(ui.page === 'reminders') renderReminders();
    else if(ui.page === 'bills') renderBillsTab();
    else if(ui.page === 'items') renderItems();
    else if(ui.page === 'profile') renderProfile();
    else if(ui.page === 'settings') renderSettings();
    updateNavBadge();
    renderUserMenu();
  }

  document.querySelectorAll('.nav-btn').forEach(b => {
    b.addEventListener('click', () => {
      ui.page = b.dataset.page;
      if(ui.page === 'today') ui.viewDate = TODAY;
      render();
    });
  });

  /* ================= 今天 ================= */
  function renderToday(){
    const date = ui.viewDate;
    const isToday = date === TODAY;
    const items = activeItems();
    const dLogs = dateLogs(date);

    let cardsHtml;
    if(items.length === 0){
      const ledger = ledgerAny();
      const ledgerReady = !!ledger && !isDeleted(ledger) && ledger.active;
      const liveCount = liveItems().length;
      cardsHtml = '<div class="empty-card">' + SPROUT + '<div>' + (liveCount ? '目前没有已启用的事项，请启用或新建事项' : '暂无事项，请先添加') + '</div>' +
        '<div class="preset-row">' +
          '<button class="btn btn-soft btn-sm" data-action="quick-add" data-name="体重" data-type="number" data-unit="kg">＋ 体重（kg）</button>' +
          '<button class="btn btn-soft btn-sm" data-action="quick-add" data-name="锻炼" data-type="check">＋ 锻炼</button>' +
          (ledgerReady ? '' : '<button class="btn btn-soft btn-sm" data-action="quick-add" data-name="账单" data-type="money">＋ 账单</button>') +
        '</div>' +
        '<button class="btn btn-primary" data-action="open-add">＋ 自定义事项</button></div>';
    } else {
      cardsHtml = '<div class="item-grid">' + items.map(it => cardHtml(it, date)).join('') + '</div>';
    }

    const recHtml = dLogs.length
      ? '<div class="rec-list">' + dLogs.map(l => recRowHtml(l)).join('') + '</div>'
      : '<div class="empty-mini">' + (items.length ? '这一天暂无记录，可通过上方卡片补记' : '这一天还没有记录') + '</div>';

    mainEl.innerHTML =
      '<div class="page">' +
        '<header class="topbar">' +
          '<div>' +
            '<h1>' + (isToday ? '今天' : md(date) + '<span class="badge">补记</span>') + '</h1>' +
            '<p class="sub">' + (isToday
              ? md(date) + ' ' + wk(date) + ' · 慢慢记，不着急'
              : '正在看过去的一天，记录会保存到 ' + md(date)) + '</p>' +
          '</div>' +
          '<div class="date-nav">' +
            '<button class="dn-btn" data-action="date-prev" title="前一天">‹</button>' +
            '<button class="dn-date" data-action="open-calendar" title="选择日期">' + ICON_CAL + md(date) + ' ' + wk(date) + '</button>' +
            '<button class="dn-btn" data-action="date-next" title="后一天"' + (isToday ? ' disabled' : '') + '>›</button>' +
            (isToday ? '' : '<button class="btn-today" data-action="go-today">回到今天</button>') +
          '</div>' +
        '</header>' +
        (isToday ? todayRemindersHtml() : '') +
        cardsHtml +
        '<section class="records">' +
          '<div class="section-head"><h2>' + (isToday ? '今日记录' : '当日记录') + '</h2>' +
            '<button class="btn btn-soft btn-sm" data-action="open-add">＋ 添加</button></div>' +
          recHtml +
        '</section>' +
      '</div>';

    if(ui.justChecked){
      const k = ui.justChecked;
      ui.justChecked = null;
      setTimeout(() => { const el = mainEl.querySelector('[data-key="' + k + '"]'); if(el) el.classList.remove('just'); }, 450);
    }
    updateNavBadge();
  }

  function nearbyRowHtml(x){
    const cls = x.kind === 'event' ? 'sage' : 'blue';
    let sub, btn;
    if(x.kind === 'event'){
      sub = whenLabel(x.date, x.time) + ' · <span class="near-status ' + x.status.tone + '">' + x.status.text + '</span>';
      btn = '<button class="near-btn" data-action="remind-done" data-id="' + esc(x.id) + '">完成</button>';
    } else {
      sub = '每日 ' + esc(x.time) + ' · <span class="near-status today">到点未记录</span>';
      btn = '<button class="near-btn" data-action="daily-record" data-id="' + esc(x.id) + '">去记录</button>';
    }
    return '<div class="near-row">' +
      '<span class="near-dot ' + cls + '"></span>' +
      '<div class="near-main"><div class="near-title">' + esc(x.title) + '</div><div class="near-sub">' + sub + '</div></div>' +
      btn +
    '</div>';
  }

  function todayRemindersHtml(){
    if(!remindPrefs().itemRemind){
      return '<div class="near-none"><span>事项提醒已关闭</span><button class="mini-btn" data-action="open-settings">前往设置</button></div>';
    }
    const list = R.collectNearby(state, remindPrefs(), TODAY, nowMinutes(), Date.now());
    if(!list.length){
      return '<div class="near-none"><span>近期没有事项提醒</span><button class="mini-btn" data-action="go-reminders">查看提醒</button></div>';
    }
    const shown = list.slice(0, 5);
    return '<section class="near-card">' +
      '<div class="near-head"><h2>近期提醒</h2><span class="near-count">' + list.length + ' 项</span></div>' +
      '<div class="near-list">' + shown.map(nearbyRowHtml).join('') + '</div>' +
      (list.length > shown.length
        ? '<button class="near-more" data-action="go-reminders">查看全部 ' + list.length + ' 条 →</button>'
        : '') +
    '</section>';
  }

  function updateNavBadge(){
    const el = document.getElementById('nav-remind-badge');
    if(!el) return;
    let n = 0;
    if(state && ui) n = R.badgeCount(state, remindPrefs(), TODAY, nowMinutes(), Date.now());
    if(n > 0){ el.textContent = n > 99 ? '99+' : String(n); el.hidden = false; }
    else { el.hidden = true; }
  }

  function cardHtml(it, date){
    const tag = '<span class="type-tag ' + typeColor(it.type) + '">' + TYPES[it.type].label + '</span>';
    const name = '<span class="item-name">' + esc(itemLabel(it)) + '</span>';
    if(it.type === 'check'){
      const log = checkLog(it.id, date);
      const done = !!log;
      const just = ui.justChecked === it.id + '|' + date;
      return '<button class="item-card check-card' + (done ? ' done' : '') + (just ? ' just' : '') + '" data-key="' + it.id + '|' + date + '" data-action="toggle-check" data-id="' + it.id + '">' +
        '<div class="card-top">' + name + tag + '</div>' +
        '<div class="check-body"><span class="check-ring">' + (done ? ICON_CHECK : '') + '</span>' +
        '<span class="check-text">' + (done ? '已完成' : '点一下打卡') + '</span></div>' +
        (done && log.note ? '<div class="check-note">' + esc(log.note) + '</div>' : '') +
      '</button>';
    }
    if(it.type === 'number'){
      const log = numberLog(it.id, date);
      return '<button class="item-card number-card" data-action="open-number" data-id="' + it.id + '">' +
        '<div class="card-top">' + name + tag + '</div>' +
        '<div class="num-line">' + (log
          ? '<span class="num-val">' + fmtVal(log.value) + '</span><span class="num-unit">' + esc(it.unit || '') + '</span>'
          : '<span class="unrecorded">未记</span>') + '</div>' +
        '<div class="card-foot">' + (log ? ('已记录' + (log.note ? ' · ' + esc(log.note) : '') + ' · 点一下可以改') : '点一下记下') + '</div>' +
      '</button>';
    }
    const logs = state.logs.filter(l => l.itemId === it.id && l.date === date);
    const inc = logs.filter(l => l.kind === 'income').reduce((a, l) => a + Math.round(l.amount * 100), 0) / 100;
    const exp = logs.filter(l => l.kind === 'expense').reduce((a, l) => a + Math.round(l.amount * 100), 0) / 100;
    return '<div class="item-card money-card">' +
      '<div class="card-top">' + name + tag + '</div>' +
      '<div class="money-lines">' +
        '<div class="money-line"><span class="m-label">支出</span><span class="m-val expense">' + money(exp) + '</span></div>' +
        '<div class="money-line"><span class="m-label">收入</span><span class="m-val income">' + money(inc) + '</span></div>' +
      '</div>' +
      '<div class="money-actions">' +
        '<button class="btn btn-apricot" data-action="open-money" data-id="' + it.id + '">随手记</button>' +
        '<button class="btn btn-soft" data-action="cycle-record">周期记</button>' +
      '</div>' +
    '</div>';
  }

  function recRowHtml(log){
    const it = itemById(log.itemId);
    if(!it) return '';
    if(it.type === 'check'){
      return '<div class="rec-row">' +
        '<span class="rec-dot sage"></span>' +
        '<div class="rec-main"><span class="rec-name">' + esc(itemLabel(it)) + '</span><span class="rec-val">已完成</span>' + (log.note ? '<span class="rec-note">' + esc(log.note) + '</span>' : '') + '</div>' +
        '<div class="rec-actions">' +
          '<button class="mini-btn" data-action="edit-check-note" data-id="' + log.id + '">' + (log.note ? '改备注' : '备注') + '</button>' +
          '<button class="mini-btn" data-action="toggle-check" data-id="' + it.id + '">取消打卡</button>' +
        '</div>' +
      '</div>';
    }
    if(it.type === 'number'){
      return '<div class="rec-row">' +
        '<span class="rec-dot blue"></span>' +
        '<div class="rec-main"><span class="rec-name">' + esc(itemLabel(it)) + '</span><span class="rec-val">' + fmtVal(log.value) + ' ' + esc(it.unit || '') + '</span>' + (log.note ? '<span class="rec-note">' + esc(log.note) + '</span>' : '') + '</div>' +
        '<div class="rec-actions">' +
          '<button class="mini-btn" data-action="edit-log" data-id="' + log.id + '">编辑</button>' +
          '<button class="mini-btn danger" data-action="del-log" data-id="' + log.id + '">删除</button>' +
        '</div>' +
      '</div>';
    }
    const isIn = log.kind === 'income';
    return '<div class="rec-row">' +
      '<span class="rec-dot apricot"></span>' +
      '<div class="rec-main"><span class="rec-name">' + esc(catName(log.categoryId)) + '</span>' + (log.note ? '<span class="rec-note">' + esc(log.note) + '</span>' : '') + '</div>' +
      '<span class="rec-amount' + (isIn ? ' in' : '') + '">' + (isIn ? '+' : '-') + money(log.amount) + '</span>' +
      '<span class="rec-kind">' + (isIn ? '收入' : '支出') + '</span>' +
      '<div class="rec-actions">' +
        '<button class="mini-btn" data-action="edit-log" data-id="' + log.id + '">编辑</button>' +
        '<button class="mini-btn danger" data-action="del-log" data-id="' + log.id + '">删除</button>' +
      '</div>' +
    '</div>';
  }

  function toggleCheck(itemId){
    const date = ui.viewDate;
    const exist = checkLog(itemId, date);
    if(exist){
      state.logs = state.logs.filter(l => l.id !== exist.id);
      if(window.BoSfx) window.BoSfx.play('uncheck');
      toast('已取消打卡');
    } else {
      const ts = nowTs();
      state.logs.push({id: genId(), itemId, date, value: 1, note: '', createdAt: ts, updatedAt: ts});
      ui.justChecked = itemId + '|' + date;
      if(window.BoSfx) window.BoSfx.play('check');
      toast('已打卡');
    }
    persist();
    renderToday();
  }

  /* ---------- calendar (choose date) ---------- */
  function openCalendarModal(){
    let cur = (() => { const d = dstr(ui.viewDate); return {y: d.getFullYear(), m: d.getMonth()}; })();
    const now = dstr(TODAY);
    const {overlay, close} = openOverlay(
      '<div class="overlay"><div class="modal" style="max-width:352px">' +
        '<div class="modal-head"><h3>选择日期</h3><button class="x-btn" data-close>×</button></div>' +
        '<div class="cal-nav"><button id="cal-prev">‹</button><span id="cal-label"></span><button id="cal-next">›</button></div>' +
        '<div class="cal-grid" id="cal-grid"></div>' +
        '<div class="m-date-note">看不了未来，只能选今天或更早</div>' +
      '</div></div>');
    const label = overlay.querySelector('#cal-label');
    const grid = overlay.querySelector('#cal-grid');
    const btnPrev = overlay.querySelector('#cal-prev');
    const btnNext = overlay.querySelector('#cal-next');

    function draw(){
      label.textContent = cur.y + '年' + (cur.m + 1) + '月';
      const atNow = cur.y === now.getFullYear() && cur.m === now.getMonth();
      btnNext.disabled = atNow;
      const first = new Date(cur.y, cur.m, 1);
      const startWk = (first.getDay() + 6) % 7;
      const days = new Date(cur.y, cur.m + 1, 0).getDate();
      let h = '';
      ['一','二','三','四','五','六','日'].forEach(w => { h += '<div class="cal-wk">' + w + '</div>'; });
      for(let i = 0; i < startWk; i++) h += '<div></div>';
      for(let d = 1; d <= days; d++){
        const ds = fmtDate(new Date(cur.y, cur.m, d));
        const future = ds > TODAY;
        const cls = 'cal-day' + (future ? ' out' : ' in') + (ds === TODAY ? ' today' : '') + (ds === ui.viewDate ? ' sel' : '');
        h += '<button class="' + cls + '" data-ds="' + ds + '"' + (future ? ' disabled' : '') + '>' + d + '</button>';
      }
      grid.innerHTML = h;
    }
    grid.addEventListener('click', e => {
      const b = e.target.closest('[data-ds]');
      if(!b || b.disabled) return;
      ui.viewDate = b.dataset.ds;
      close();
      renderToday();
    });
    btnPrev.addEventListener('click', () => { cur.m--; if(cur.m < 0){ cur.m = 11; cur.y--; } draw(); });
    btnNext.addEventListener('click', () => { if(btnNext.disabled) return; cur.m++; if(cur.m > 11){ cur.m = 0; cur.y++; } draw(); });
    keyHandler = e => { if(e.key === 'Escape') close(); };
    draw();
  }

  /* ---------- 记数弹窗 ---------- */
  function openNumberModal(itemId){
    const date = ui.viewDate;
    const it = itemById(itemId);
    const log = numberLog(itemId, date);
    const {overlay, close} = openOverlay(
      '<div class="overlay"><div class="modal" style="max-width:380px">' +
        '<div class="modal-head"><h3>' + esc(itemLabel(it)) + '</h3><button class="x-btn" data-close>×</button></div>' +
        '<div class="field">' +
          '<label>' + (date === TODAY ? '今天' : md(date)) + '的' + esc(itemLabel(it)) + (it.unit ? '（' + esc(it.unit) + '）' : '') + '</label>' +
          '<div class="num-edit"><input id="num-input" class="input" inputmode="decimal" autocomplete="off" placeholder="输入数字" value="' + (log ? log.value : '') + '">' +
          '<span class="num-edit-unit">' + esc(it.unit || '') + '</span></div>' +
          '<div class="hint" id="num-hint">请输入数字</div>' +
        '</div>' +
        '<div class="field" style="margin-bottom:0"><label>备注（可选）</label>' +
          '<input id="num-note" class="input" maxlength="30" autocomplete="off" placeholder="写点什么…" value="' + (log && log.note ? esc(log.note) : '') + '"></div>' +
        '<div class="modal-foot"><button class="btn btn-soft" data-close>取消</button><button class="btn btn-primary" id="num-save">保存</button></div>' +
      '</div></div>');
    const inp = overlay.querySelector('#num-input');
    const noteEl = overlay.querySelector('#num-note');
    const hint = overlay.querySelector('#num-hint');
    const saveBtn = overlay.querySelector('#num-save');
    inp.focus(); inp.select();
    const valid = () => /^-?\d+(\.\d+)?$/.test(inp.value.trim()) && Math.abs(parseFloat(inp.value)) <= 1e12;
    const refresh = () => {
      saveBtn.disabled = !valid();
      hint.classList.toggle('show', inp.value.trim() !== '' && !valid());
    };
    inp.addEventListener('input', refresh);
    refresh();
    const doSave = () => {
      if(!valid()) return;
      const val = parseFloat(inp.value);
      const note = noteEl.value.trim().slice(0, 30);
      const ts = nowTs();
      if(log){ log.value = val; log.note = note; log.updatedAt = ts; }
      else { state.logs.push({id: genId(), itemId, date, value: val, note, createdAt: ts, updatedAt: ts}); }
      persist(); close(); renderToday(); if(window.BoSfx) window.BoSfx.play('save'); toast('已保存');
    };
    saveBtn.addEventListener('click', doSave);
    keyHandler = e => {
      if(e.key === 'Escape') close();
      if(e.key === 'Enter'){ e.preventDefault(); doSave(); }
    };
  }

  /* ---------- 打卡备注弹窗 ---------- */
  function openCheckNoteModal(logId){
    const log = state.logs.find(l => l.id === logId);
    if(!log) return;
    const it = itemById(log.itemId);
    if(!it || it.type !== 'check') return;
    const {overlay, close} = openOverlay(
      '<div class="overlay"><div class="modal" style="max-width:380px">' +
        '<div class="modal-head"><h3>' + esc(itemLabel(it)) + ' · 打卡备注</h3><button class="x-btn" data-close>×</button></div>' +
        '<div class="field" style="margin-bottom:0"><label>' + md(log.date) + ' ' + wk(log.date) + ' · 备注（可选）</label>' +
          '<input id="cn-note" class="input" maxlength="30" autocomplete="off" placeholder="比如：三公里、状态不错" value="' + esc(log.note || '') + '"></div>' +
        '<div class="m-date-note">留空保存即清除备注</div>' +
        '<div class="modal-foot"><button class="btn btn-soft" data-close>取消</button><button class="btn btn-primary" id="cn-save">保存</button></div>' +
      '</div></div>');
    const inp = overlay.querySelector('#cn-note');
    inp.focus(); inp.select();
    const doSave = () => {
      log.note = inp.value.trim().slice(0, 30);
      log.updatedAt = nowTs();
      persist(); close(); renderToday(); if(window.BoSfx) window.BoSfx.play('save'); toast('已保存备注');
    };
    overlay.querySelector('#cn-save').addEventListener('click', doSave);
    keyHandler = e => {
      if(e.key === 'Escape') close();
      if(e.key === 'Enter'){ e.preventDefault(); doSave(); }
    };
  }

  /* ---------- 记一笔弹窗 ---------- */
  function catChipsHtml(kind, selectedId){
    const cats = state.categories.filter(c => c.kind === kind && (!c.hidden || c.id === selectedId));
    return cats.map(c => '<button type="button" class="cat-chip' + (c.id === selectedId ? ' active' : '') + '" data-cat="' + esc(c.id) + '">' + esc(c.name) + '</button>').join('');
  }

  function openMoneyModal(itemId, log){
    const it = itemById(itemId);
    if(!it) return;
    const editing = !!log;
    const date = editing ? log.date : ui.viewDate;
    let kind = editing ? log.kind : 'expense';
    let categoryId = editing ? log.categoryId : '';
    if(categoryId && !catById(categoryId)) categoryId = '';
    const initAmount = editing ? log.amount : '';
    const initNote = editing ? (log.note || '') : '';
    const title = editing ? '编辑记录' : '随手记';

    const {overlay, close} = openOverlay(
      '<div class="overlay"><div class="modal" style="max-width:446px">' +
        '<div class="modal-head"><h3>' + esc(title) + '</h3><button class="x-btn" data-close>×</button></div>' +
        '<div class="seg seg-lg" id="m-seg">' +
          '<button type="button" data-kind="expense">支出</button><button type="button" data-kind="income">收入</button>' +
        '</div>' +
        '<div class="amount-row"><span class="yen">¥</span><input id="m-amount" class="amount-input" inputmode="decimal" autocomplete="off" placeholder="0.00" value="' + (initAmount === '' ? '' : esc(initAmount)) + '"></div>' +
        '<div class="field"><label>分类</label><div class="chips" id="m-cats"></div>' +
          '<div class="hint" id="m-cat-hint">请选择分类</div></div>' +
        '<div class="m-date-note">记到 ' + md(date) + ' ' + wk(date) + '</div>' +
        '<div class="field" style="margin-bottom:0"><label>备注（可选）</label><input id="m-note" class="input" maxlength="30" autocomplete="off" placeholder="写点什么…" value="' + esc(initNote) + '"></div>' +
        '<div class="modal-foot"><button class="btn btn-soft" data-close>取消</button><button class="btn btn-primary" id="m-save">保存</button></div>' +
      '</div></div>');

    const seg = overlay.querySelector('#m-seg');
    const catsEl = overlay.querySelector('#m-cats');
    const catHint = overlay.querySelector('#m-cat-hint');
    const amountEl = overlay.querySelector('#m-amount');
    const noteEl = overlay.querySelector('#m-note');
    const saveBtn = overlay.querySelector('#m-save');

    function drawSeg(){
      seg.querySelectorAll('button').forEach(b => b.classList.toggle('active', b.dataset.kind === kind));
    }
    function drawCats(){
      catsEl.innerHTML = catChipsHtml(kind, categoryId);
    }
    const validAmount = () => /^\d+(\.\d{1,2})?$/.test(amountEl.value.trim()) && parseFloat(amountEl.value) > 0 && parseFloat(amountEl.value) <= 1e9;
    function refresh(){
      const okAmt = validAmount();
      saveBtn.disabled = !(okAmt && !!categoryId);
      catHint.textContent = '请选择分类';
      catHint.classList.toggle('show', okAmt && !categoryId);
    }

    seg.addEventListener('click', e => {
      const b = e.target.closest('button[data-kind]');
      if(!b || b.dataset.kind === kind) return;
      kind = b.dataset.kind;
      categoryId = '';
      drawSeg(); drawCats(); refresh();
    });
    catsEl.addEventListener('click', e => {
      const b = e.target.closest('[data-cat]');
      if(!b) return;
      categoryId = b.dataset.cat;
      catsEl.querySelectorAll('.cat-chip').forEach(c => c.classList.toggle('active', c.dataset.cat === categoryId));
      refresh();
    });
    amountEl.addEventListener('input', () => {
      const v = amountEl.value;
      if(/[^\d.]/.test(v) || (v.match(/\./g) || []).length > 1){
        amountEl.value = v.replace(/[^\d.]/g, '').replace(/^(\d*\.\d*).*$/, '$1');
      }
      refresh();
    });
    drawSeg(); drawCats(); refresh();
    amountEl.focus();

    function doSave(){
      if(saveBtn.disabled) return;
      const amt = Math.round(parseFloat(amountEl.value) * 100) / 100;
      const note = noteEl.value.trim().slice(0, 30);
      const ts = nowTs();
      if(editing){
        Object.assign(log, {kind, categoryId, amount: amt, note, updatedAt: ts});
        if(window.BoSfx) window.BoSfx.play('save');
        toast('已保存');
      } else {
        state.logs.push({id: genId(), itemId, date, kind, categoryId, amount: amt, note, createdAt: ts, updatedAt: ts});
        if(window.BoSfx) window.BoSfx.play('bill');
        toast('已记一笔');
      }
      persist(); close(); render();
    }
    saveBtn.addEventListener('click', doSave);
    keyHandler = e => {
      if(e.key === 'Escape') close();
      if(e.key === 'Enter' && !(e.target && e.target.closest && e.target.closest('#datepicker'))){ e.preventDefault(); if(!saveBtn.disabled) doSave(); }
    };
  }

  /* ---------- 添加 / 新建事项 ---------- */
  function dailyReminderFieldsHtml(prefix, timeVal){
    return '<div class="field daily-rem-field">' +
      '<label class="check-line"><input type="checkbox" id="' + prefix + '-rem-on"><span>每日提醒</span></label>' +
      '<div id="' + prefix + '-rem-row" class="daily-rem-row" style="display:none">' +
        '<input id="' + prefix + '-rem-time" type="time" class="input time-input" step="60" value="' + esc(timeVal || '20:00') + '">' +
        '<span class="daily-rem-hint">每天到这个时间还没记录就提醒</span>' +
      '</div>' +
      '<div class="hint" id="' + prefix + '-rem-hint">请选择提醒时间</div>' +
    '</div>';
  }

  function openAddModal(recordToday){
    const m = {type: 'check'};
    const ledger = ledgerAny();
    const ledgerMode = !ledger ? 'none'
      : isDeleted(ledger) ? (deleteRemainDays(ledger) > 0 ? 'deleted' : 'none')
      : (ledger.active ? 'active' : 'inactive');
    const {overlay, close} = openOverlay(
      '<div class="overlay"><div class="modal">' +
        '<div class="modal-head"><h3>' + (recordToday ? '添加事项' : '新建事项') + '</h3><button class="x-btn" data-close>×</button></div>' +
        '<div class="type-picker" id="a-types">' +
          ['check','number','money'].map(tp => {
            const blocked = tp === 'money' && ledgerMode === 'active';
            let desc = TYPES[tp].desc;
            if(tp === 'money'){
              if(ledgerMode === 'active') desc = '已有账单，直接记';
              else if(ledgerMode === 'deleted') desc = '已删除，可恢复';
              else if(ledgerMode === 'inactive') desc = '已停用，可恢复';
            }
            return '<button class="type-opt' + (tp === 'check' ? ' selected' : '') + '" data-type="' + tp + '"' + (blocked ? ' disabled title="只能有一个账单"' : '') + '>' +
              '<span class="t-dot ' + typeColor(tp) + '"></span>' +
              '<span class="t-name">' + TYPES[tp].label + '</span>' +
              '<span class="t-desc">' + desc + '</span>' +
            '</button>';
          }).join('') +
        '</div>' +
        '<div id="a-inactive"></div>' +
        '<div class="field" id="a-name-field"><label>名称</label>' +
          '<input id="a-name" class="input" maxlength="16" autocomplete="off" placeholder="比如：锻炼、聚会">' +
          '<div class="hint" id="a-name-hint"></div></div>' +
        '<div class="a-tip" id="a-state-note" style="display:none;margin-bottom:12px"></div>' +
        '<div id="a-extra"></div>' +
        (recordToday ? '<div class="m-date-note">将记录到 ' + md(ui.viewDate) + ' ' + wk(ui.viewDate) + '</div>' : '') +
        '<div class="modal-foot"><button class="btn btn-soft" data-close>取消</button>' +
          '<button class="btn btn-primary" id="a-submit" disabled>' + (recordToday ? '添加' : '创建') + '</button></div>' +
      '</div></div>');

    const nameField = overlay.querySelector('#a-name-field');
    const nameInput = overlay.querySelector('#a-name');
    const nameHint = overlay.querySelector('#a-name-hint');
    const inactiveEl = overlay.querySelector('#a-inactive');
    const stateNote = overlay.querySelector('#a-state-note');
    const extra = overlay.querySelector('#a-extra');
    const submitBtn = overlay.querySelector('#a-submit');
    let current = {mode:'new', item:null};

    function effectiveName(){ return m.type === 'money' ? '账单' : nameInput.value.trim(); }
    function matchState(){
      const name = effectiveName();
      if(m.type === 'money'){
        const l = ledgerAny();
        if(!l) return {mode:'new', item:null};
        if(isDeleted(l)) return deleteRemainDays(l) > 0 ? {mode:'restore', item:l} : {mode:'new', item:null};
        return {mode: l.active ? 'blocked' : 'revive', item:l};
      }
      if(!name) return {mode:'new', item:null};
      // 名称按类型隔离：只和同类型事项比对
      const ex = itemByName(name, m.type);
      if(!ex) return {mode:'new', item:null};
      if(isDeleted(ex)) return deleteRemainDays(ex) > 0 ? {mode:'restore', item:ex} : {mode:'new', item:null};
      return {mode: ex.active ? 'blocked' : 'revive', item:ex};
    }
    function drawInactive(){
      const list = state.items.filter(i => i.type === m.type && !i.active && !isDeleted(i));
      if(!list.length){ inactiveEl.innerHTML = ''; return; }
      const cur = effectiveName();
      inactiveEl.innerHTML = '<div class="inactive-box"><div class="inactive-title">已停用的事项 · 点击即可重新启用</div><div class="chips">' +
        list.map(i => '<button type="button" class="cat-chip' + (cur === itemLabel(i) ? ' active' : '') + '" data-revive="' + esc(i.id) + '">' + esc(itemLabel(i)) + '</button>').join('') +
        '</div></div>';
    }
    function renderExtra(){
      if(m.type === 'check') extra.innerHTML = dailyReminderFieldsHtml('a', '20:00');
      else if(m.type === 'number'){
        extra.innerHTML =
          (recordToday ? '<div class="field"><label>' + (ui.viewDate === TODAY ? '今天' : md(ui.viewDate)) + '的值</label>' +
            '<input id="a-value" class="input" inputmode="decimal" autocomplete="off" placeholder="比如 72.5">' +
            '<div class="hint" id="a-value-hint">请输入数字</div></div>' : '') +
          '<div class="field"><label>单位（可选）</label><input id="a-unit" class="input" maxlength="4" autocomplete="off" placeholder="比如 kg、小时"></div>' +
          dailyReminderFieldsHtml('a', '20:00');
      } else {
        extra.innerHTML = '<div class="a-tip">账单只创建一次，名称固定为「账单」；建好后在「今天」点「随手记」记每笔收支。</div>';
      }
    }
    function refresh(){
      const isMoney = m.type === 'money';
      nameField.style.display = isMoney ? 'none' : '';
      const st = matchState();
      current = st;
      const label = st.item ? itemLabel(st.item) : (isMoney ? '账单' : effectiveName());
      drawInactive();
      nameHint.textContent = ''; nameHint.classList.remove('show');
      stateNote.style.display = 'none'; stateNote.textContent = ''; stateNote.className = 'a-tip';
      let err = '';
      if(st.mode === 'blocked') err = isMoney ? '已有账单，可直接使用「随手记」' : '同类型已有同名事项，不能重复创建';
      if(err){ nameHint.textContent = err; nameHint.classList.add('show'); }
      if(st.mode === 'restore'){
        const days = deleteRemainDays(st.item);
        const cnt = state.logs.filter(l => l.itemId === st.item.id).length;
        const typeTxt = st.item.type === 'money' ? '账单' : TYPES[st.item.type].label;
        stateNote.textContent = '同名' + typeTxt + '「' + label + '」在 30 天内被删除，还可恢复 ' + days + ' 天；保存会连同 ' + cnt + ' 条记录一起恢复。';
        stateNote.classList.add('warn');
        stateNote.style.display = 'block';
      } else if(st.mode === 'revive'){
        const typeTxt = st.item.type === 'money' ? '账单' : TYPES[st.item.type].label;
        stateNote.textContent = '「' + label + '」（' + typeTxt + '）已停用，保存会直接重新启用它。';
        stateNote.style.display = 'block';
      }
      const restoreLike = st.mode === 'restore' || st.mode === 'revive';
      extra.style.display = restoreLike ? 'none' : '';
      let ok = false;
      if(restoreLike) ok = true;
      else if(st.mode === 'new'){
        const name = effectiveName();
        ok = !!name;
        if(ok && recordToday && m.type === 'number'){
          const valEl = overlay.querySelector('#a-value');
          const v = valEl ? valEl.value.trim() : '';
          const vok = /^-?\d+(\.\d+)?$/.test(v) && Math.abs(parseFloat(v)) <= 1e12;
          if(!vok) ok = false;
          const vh = overlay.querySelector('#a-value-hint');
          if(vh) vh.classList.toggle('show', v !== '' && !vok);
        }
      }
      submitBtn.disabled = !ok;
      if(st.mode === 'restore') submitBtn.textContent = isMoney ? '恢复账单' : '恢复事项';
      else if(st.mode === 'revive') submitBtn.textContent = isMoney ? '重新启用账单' : '重新启用';
      else if(isMoney) submitBtn.textContent = '创建账单';
      else if(recordToday) submitBtn.textContent = m.type === 'check' ? '添加并打卡' : '添加并记录';
      else submitBtn.textContent = '创建';
    }
    overlay.addEventListener('click', e => {
      const tb = e.target.closest('#a-types [data-type]');
      if(tb){
        if(tb.disabled) return;
        m.type = tb.dataset.type;
        overlay.querySelectorAll('#a-types .type-opt').forEach(b => b.classList.toggle('selected', b.dataset.type === m.type));
        renderExtra(); refresh();
        return;
      }
      const rb = e.target.closest('#a-inactive [data-revive]');
      if(rb){
        const it = itemById(rb.dataset.revive);
        if(it){
          if(m.type !== 'money'){ nameInput.value = itemLabel(it); }
          refresh();
        }
      }
    });
    overlay.addEventListener('input', e => {
      if(e.target.id === 'a-name' || e.target.id === 'a-value') refresh();
    });
    overlay.addEventListener('change', e => {
      if(e.target.id === 'a-rem-on'){
        const row = overlay.querySelector('#a-rem-row');
        if(row) row.style.display = e.target.checked ? '' : 'none';
        const h = overlay.querySelector('#a-rem-hint');
        if(h && !e.target.checked) h.classList.remove('show');
      }
    });
    function doSubmit(){
      if(submitBtn.disabled) return;
      const st = matchState();
      if(st.mode === 'restore'){ const it = st.item; close(); restoreItem(it.id); return; }
      if(st.mode === 'revive'){ const it = st.item; close(); reviveItem(it.id); return; }
      if(st.mode !== 'new'){ refresh(); return; }
      const name = effectiveName();
      if(state.items.some(i => i.name === name && i.type === m.type)){ toast('同类型已有同名事项'); refresh(); return; }
      const id = genId();
      const ts = nowTs();
      const item = {id, name, type: m.type, unit: '', active: true, order: nextItemOrder(), createdAt: ts, updatedAt: ts};
      if(m.type === 'number'){
        const u = overlay.querySelector('#a-unit');
        item.unit = u ? u.value.trim().slice(0, 4) : '';
      }
      if(m.type === 'check' || m.type === 'number'){
        const on = overlay.querySelector('#a-rem-on');
        const tm = overlay.querySelector('#a-rem-time');
        const th = overlay.querySelector('#a-rem-hint');
        if(on && on.checked){
          const tv = ((tm && tm.value) || '').slice(0, 5);
          if(R.timeToMinutes(tv) === null){
            if(th) th.classList.add('show');
            return;
          }
          item.remindTime = tv;
        }
      }
      state.items.push(item);
      if(recordToday && m.type === 'check'){
        state.logs.push({id: genId(), itemId: id, date: ui.viewDate, value: 1, note: '', createdAt: ts, updatedAt: ts});
        if(window.BoSfx) window.BoSfx.play('check');
        toast('已添加「' + name + '」并打卡');
      } else if(recordToday && m.type === 'number'){
        const raw = overlay.querySelector('#a-value').value;
        state.logs.push({id: genId(), itemId: id, date: ui.viewDate, value: parseFloat(raw), note: '', createdAt: ts, updatedAt: ts});
        if(window.BoSfx) window.BoSfx.play('save');
        toast('已添加「' + name + '」并记录');
      } else if(m.type === 'money'){
        toast('账单已建好，点「随手记」开始记账');
      } else {
        if(window.BoSfx) window.BoSfx.play('save');
        toast('已创建「' + name + '」');
      }
      persist(); close(); render();
    }
    submitBtn.addEventListener('click', doSubmit);
    keyHandler = e => {
      if(e.key === 'Escape') close();
      if(e.key === 'Enter'){ e.preventDefault(); if(!submitBtn.disabled) doSubmit(); }
    };
    renderExtra();
    refresh();
    if(m.type !== 'money') nameInput.focus();
  }

  /* ---------- 编辑事项 ---------- */
  function openEditItemModal(id){
    const it = itemById(id);
    if(!it || isDeleted(it) || it.type === 'money') return;
    const canDaily = it.type === 'check' || it.type === 'number';
    const {overlay, close} = openOverlay(
      '<div class="overlay"><div class="modal" style="max-width:420px">' +
        '<div class="modal-head"><h3>编辑事项</h3><button class="x-btn" data-close>×</button></div>' +
        '<div class="field"><label>名称</label><input id="ei-name" class="input" maxlength="16" autocomplete="off" value="' + esc(it.name) + '">' +
          '<div class="hint" id="ei-hint"></div></div>' +
        (it.type === 'number' ? '<div class="field"><label>单位（可选）</label><input id="ei-unit" class="input" maxlength="4" autocomplete="off" value="' + esc(it.unit || '') + '"></div>' : '') +
        (canDaily ? dailyReminderFieldsHtml('e', it.remindTime || '20:00') : '') +
        '<div class="field" style="margin-bottom:0"><label>类型</label><div class="ei-type"><span class="type-tag ' + typeColor(it.type) + '">' + TYPES[it.type].label + '</span>' +
          '<span class="ei-note">类型创建后不可改</span></div></div>' +
        '<div class="modal-foot"><button class="btn btn-soft" data-close>取消</button><button class="btn btn-primary" id="ei-save">保存</button></div>' +
      '</div></div>');
    const nameEl = overlay.querySelector('#ei-name');
    const hint = overlay.querySelector('#ei-hint');
    const saveBtn = overlay.querySelector('#ei-save');
    const remOn = overlay.querySelector('#e-rem-on');
    const remRow = overlay.querySelector('#e-rem-row');
    const remTime = overlay.querySelector('#e-rem-time');
    const remHint = overlay.querySelector('#e-rem-hint');
    function remValid(){
      if(!remOn || !remOn.checked) return true;
      return R.timeToMinutes(((remTime && remTime.value) || '').slice(0, 5)) !== null;
    }
    function drawRem(){
      if(!remRow || !remOn) return;
      remRow.style.display = remOn.checked ? '' : 'none';
      if(remHint) remHint.classList.toggle('show', remOn.checked && !remValid());
    }
    if(remOn){
      if(it.remindTime){
        remOn.checked = true;
        if(remTime) remTime.value = it.remindTime;
      }
      remOn.addEventListener('change', () => { drawRem(); refresh(); });
      if(remTime){
        remTime.addEventListener('input', () => { drawRem(); refresh(); });
        remTime.addEventListener('change', () => { drawRem(); refresh(); });
      }
    }
    nameEl.focus(); nameEl.select();
    function err(){
      const n = nameEl.value.trim();
      if(!n) return '请填写事项名称';
      const conflict = itemByName(n, it.type, it.id);
      if(conflict){
        if(isDeleted(conflict)) return '同类型同名事项已删除（30 天内可恢复），请更换名称';
        return conflict.active ? '同类型已有同名启用中的事项' : '同类型同名事项已停用，请直接启用';
      }
      return '';
    }
    function refresh(){
      const n = nameEl.value.trim();
      const e = err();
      hint.textContent = e;
      hint.classList.toggle('show', n !== '' && !!e);
      const rv = remValid();
      if(remHint) remHint.classList.toggle('show', !!(remOn && remOn.checked) && !rv);
      saveBtn.disabled = n === '' || !!e || !rv;
    }
    nameEl.addEventListener('input', refresh);
    drawRem();
    refresh();
    function doSave(){
      if(saveBtn.disabled) return;
      it.name = nameEl.value.trim();
      if(it.type === 'number'){
        const u = overlay.querySelector('#ei-unit');
        it.unit = u ? u.value.trim().slice(0, 4) : '';
      }
      if(canDaily && remOn){
        if(remOn.checked){
          const tv = ((remTime && remTime.value) || '').slice(0, 5);
          if(R.timeToMinutes(tv) === null) return;
          if(it.remindTime !== tv){
            it.remindTime = tv;
            delete it.remindLastDate;
          }
        } else if(it.remindTime){
          delete it.remindTime;
          delete it.remindLastDate;
        }
      }
      it.updatedAt = nowTs();
      persist(); close(); render(); if(window.BoSfx) window.BoSfx.play('save'); toast('已保存');
    }
    saveBtn.addEventListener('click', doSave);
    keyHandler = e => {
      if(e.key === 'Escape') close();
      if(e.key === 'Enter'){ e.preventDefault(); if(!saveBtn.disabled) doSave(); }
    };
  }

  function reviveItem(id){
    const it = itemById(id);
    if(!it || isDeleted(it)) return false;
    if(it.active) return true;
    const conflict = state.items.find(i => i.id !== it.id && i.name === it.name && i.type === it.type && !isDeleted(i));
    if(conflict){ infoDialog('同类型已有同名事项「' + itemLabel(conflict) + '」，无法重新启用。'); return false; }
    it.active = true;
    it.updatedAt = nowTs();
    persist(); render();
    toast('已重新启用「' + itemLabel(it) + '」');
    return true;
  }

  function restoreItem(id){
    const it = itemById(id);
    if(!it || !isDeleted(it)) return false;
    if(deleteRemainDays(it) <= 0){ infoDialog('「' + itemLabel(it) + '」已超过 30 天，无法恢复。'); return false; }
    const conflict = state.items.find(i => i.id !== id && i.name === it.name && i.type === it.type);
    if(conflict){ infoDialog('同类型已有同名事项「' + itemLabel(conflict) + '」，无法恢复。'); return false; }
    delete it.deletedAt;
    it.active = true;
    it.updatedAt = nowTs();
    const n = state.logs.filter(l => l.itemId === id).length;
    persist(); render();
    toast('已恢复「' + itemLabel(it) + '」' + (n ? '及 ' + n + ' 条记录' : ''));
    return true;
  }

  function purgeItemForever(id){
    const it = itemById(id);
    if(!it || !isDeleted(it)) return;
    const label = itemLabel(it);
    const n = state.logs.filter(l => l.itemId === id).length;
    confirmDialog({
      title: '彻底删除「' + label + '」？',
      text: '将永久删除该事项和它的 ' + n + ' 条记录，无法恢复；名称也会释放。',
      okText: '彻底删除',
      onOk: () => {
        const ts = nowTs();
        state.items = state.items.filter(x => x.id !== id);
        const kept = state.logs.filter(l => l.itemId !== id);
        const keptIds = new Set(kept.map(l => l.id));
        state.logs.forEach(l => { if(l && !keptIds.has(l.id)) rollbackBillForLog(l, ts); });
        state.logs = kept;
        persist(); render();
        toast('已彻底删除「' + label + '」');
      }
    });
  }

  function toggleItem(id){
    const it = itemById(id);
    if(!it || isDeleted(it)) return;
    if(!it.active){ reviveItem(id); return; }
    it.active = false;
    it.updatedAt = nowTs();
    persist(); render();
    toast('已停用「' + itemLabel(it) + '」');
  }

  function askDeleteItem(id){
    const it = itemById(id);
    if(!it || isDeleted(it)) return;
    const label = itemLabel(it);
    const n = state.logs.filter(l => l.itemId === id).length;
    confirmDialog({
      title: '删除「' + label + '」？',
      text: '它的 ' + n + ' 条记录会一起移入回收站，30 天内可以在「我的事项」底部恢复；超过 30 天将彻底清除。',
      okText: '删除',
      onOk: () => {
        it.deletedAt = nowTs();
        it.active = false;
        it.updatedAt = nowTs();
        persist(); render();
        toast('已删除「' + label + '」，30 天内可恢复');
      }
    });
  }

  function quickAddItem(name, type, unit){
    if(!name || !type) return;
    if(type === 'money') name = '账单';
    const existing = itemByName(name, type);
    if(existing){
      if(isDeleted(existing)){
        if(deleteRemainDays(existing) <= 0){ toast('已超过 30 天，请重新创建'); return; }
        confirmDialog({
          title: '恢复已删除的事项？',
          text: '「' + itemLabel(existing) + '」在 30 天内被删除，可以直接恢复它和之前的记录。',
          okText: '恢复事项',
          danger: false,
          onOk: () => restoreItem(existing.id)
        });
        return;
      }
      if(!existing.active){ reviveItem(existing.id); return; }
      toast(type === 'money' ? '已存在账单，可直接使用「随手记」' : '同类型已有同名事项');
      return;
    }
    const ts = nowTs();
    state.items.push({id: genId(), name, type, unit: type === 'number' ? unit.slice(0, 4) : '', active: true, order: nextItemOrder(), createdAt: ts, updatedAt: ts});
    persist(); render();
    toast(type === 'money' ? '已建好账单，点「随手记」开始记账' : '已添加「' + name + '」，点一下就能记');
  }

  function moveItem(id, dir){
    const live = liveItems().slice().sort(itemCmp);
    const idx = live.findIndex(i => i.id === id);
    if(idx < 0) return;
    const j = idx + dir;
    if(j < 0 || j >= live.length) return;
    const moved = live[idx];
    const other = live[j];
    live[idx] = other;
    live[j] = moved;
    live.forEach((it, i) => { it.order = i; it.updatedAt = nowTs(); });
    const dead = state.items.filter(isDeleted).sort(itemCmp);
    dead.forEach((it, i) => { it.order = live.length + i; });
    persist(); render();
    toast(dir < 0 ? '已上移「' + itemLabel(moved) + '」' : '已下移「' + itemLabel(moved) + '」');
  }

  function askDeleteLog(id){
    const log = state.logs.find(l => l.id === id);
    if(!log) return;
    confirmDialog({
      title: '删除这条记录？',
      text: '删除后不可恢复，当天的统计也会跟着变。',
      okText: '删除',
      onOk: () => {
        rollbackBillForLog(log);
        state.logs = state.logs.filter(l => l.id !== id);
        persist(); render(); toast('已删除');
      }
    });
  }

  /* ================= 回顾 ================= */
  function getRange(){
    const r = ui.review.range;
    if(r === '7') return [addDays(TODAY, -6), TODAY];
    if(r === '30') return [addDays(TODAY, -29), TODAY];
    if(r === 'month'){ const d = dstr(TODAY); return [fmtDate(new Date(d.getFullYear(), d.getMonth(), 1)), TODAY]; }
    let s = ui.review.start || addDays(TODAY, -13);
    let e = ui.review.end || TODAY;
    if(s > e){ const t = s; s = e; e = t; }
    if(s > TODAY) s = TODAY;
    if(e > TODAY) e = TODAY;
    ui.review.start = s; ui.review.end = e;
    return [s, e];
  }

  function reviewHeaderHtml(){
    const tab = ui.review.tab === 'detail' ? 'detail' : 'overview';
    return '<header class="topbar"><div><h1>回顾</h1><p class="sub">' +
      (tab === 'detail' ? '按日期查看每条记录，可按日期或事项清理' : '选一件事，看看这段时间的变化') +
      '</p></div>' +
      '<div class="seg page-tabs" id="review-tabs">' +
        '<button type="button" data-action="review-tab" data-tab="overview"' + (tab === 'overview' ? ' class="active"' : '') + '>回顾</button>' +
        '<button type="button" data-action="review-tab" data-tab="detail"' + (tab === 'detail' ? ' class="active"' : '') + '>明细</button>' +
      '</div></header>';
  }

  function renderReviewTab(){
    if(ui.review.tab === 'detail') renderByday();
    else renderReview();
  }

  function rangeChipsHtml(){
    const range = ui.review.range;
    const [start, end] = getRange();
    return [['7','近 7 天'],['30','近 30 天'],['month','本月'],['custom','自定义']].map(([k, l]) =>
      '<button class="chip' + (range === k ? ' active' : '') + '" data-action="set-range" data-range="' + k + '">' + l + '</button>').join('') +
      (range === 'custom'
        ? '<div class="custom-range"><input type="date" id="range-start" class="date-input" max="' + TODAY + '" value="' + (ui.review.start || start) + '"> 至 ' +
          '<input type="date" id="range-end" class="date-input" max="' + TODAY + '" value="' + (ui.review.end || end) + '"></div>'
        : '');
  }

  function renderReview(){
    const allItems = liveItems().slice().sort(itemCmp);
    const items = allItems.filter(i => i.type !== 'money');
    if(items.length === 0){
      mainEl.innerHTML = '<div class="page">' + reviewHeaderHtml() +
        '<div class="empty-card">' + SPROUT + '<div>还没有可回顾的打卡 / 记数事项' +
          (allItems.some(i => i.type === 'money') ? '；账单回顾已移至「账单」页' : '，请先添加事项') + '</div>' +
          '<button class="btn btn-primary" data-action="go-add-item">去添加事项</button></div>' +
      '</div>';
      return;
    }
    if(!ui.review.itemId || !items.find(i => i.id === ui.review.itemId)){
      const f = items.find(i => i.active) || items[0];
      ui.review.itemId = f.id;
    }
    const item = items.find(i => i.id === ui.review.itemId);
    const [start, end] = getRange();

    const groups = ['check','number'].map(tp => {
      const g = items.filter(i => i.type === tp);
      if(!g.length) return '';
      return '<optgroup label="' + TYPES[tp].label + '">' +
        g.map(i => '<option value="' + i.id + '"' + (i.id === item.id ? ' selected' : '') + '>' +
          esc(itemLabel(i)) + (i.active ? '' : '（已停用）') + '</option>').join('') +
        '</optgroup>';
    }).join('');

    const body = item.type === 'check' ? reviewCheckBody(item, start, end) : reviewNumberBody(item, start, end);

    mainEl.innerHTML =
      '<div class="page">' +
        reviewHeaderHtml() +
        '<div class="review-toolbar">' +
          '<div class="chip-row">' + rangeChipsHtml() + '</div>' +
          '<div class="select-wrap"><select id="review-item">' + groups + '</select></div>' +
        '</div>' +
        body +
      '</div>';
  }

  function emptyCardHtml(text, mini){
    return '<div class="' + (mini ? 'empty-mini' : 'empty-card') + '">' + (mini ? '' : SPROUT) + '<div>' + text + '</div></div>';
  }

  function reviewCheckBody(item, start, end){
    const st = BoStats.checkStats(logsOf(item.id), TODAY, start, end);
    const inRange = new Set(st.dates);

    const stat = (label, val, unit, sub) =>
      '<div class="stat"><div class="s-label"><span class="s-dot sage"></span>' + label + '</div>' +
        '<div class="s-val">' + val + (unit ? '<span class="s-unit">' + unit + '</span>' : '') + '</div>' +
        (sub ? '<div class="s-sub">' + sub + '</div>' : '') + '</div>';

    let head;
    if(st.count === 0){
      head = emptyCardHtml('这段时间没有「' + esc(itemLabel(item)) + '」的记录', true);
    } else {
      head = '<div class="stat-grid">' +
        stat('打卡天数', st.count, '天', md(start) + ' – ' + md(end)) +
        stat('当前连续', st.current, '天', '截至今天') +
        stat('最长连续', st.longest, '天', '全部历史里最长的连击') +
      '</div>';
    }
    return head + '<div class="cal-wrap">' + calendarMonths(start, end, inRange) + '</div>';
  }

  function calendarMonths(start, end, inRange){
    const s = dstr(start), e = dstr(end);
    let y = s.getFullYear(), m = s.getMonth();
    let out = '';
    while(y < e.getFullYear() || (y === e.getFullYear() && m <= e.getMonth())){
      out += calMonthHtml(y, m, start, end, inRange);
      m++; if(m > 11){ m = 0; y++; }
    }
    return out;
  }

  function calMonthHtml(y, m, start, end, inRange){
    const first = new Date(y, m, 1);
    const startWk = (first.getDay() + 6) % 7;
    const days = new Date(y, m + 1, 0).getDate();
    let cells = '';
    ['一','二','三','四','五','六','日'].forEach(w => { cells += '<div class="cal-wk">' + w + '</div>'; });
    for(let i = 0; i < startWk; i++) cells += '<div></div>';
    for(let d = 1; d <= days; d++){
      const ds = fmtDate(new Date(y, m, d));
      const within = ds >= start && ds <= end && ds <= TODAY;
      const done = within && inRange.has(ds);
      const cls = 'cal-day ' + (done ? 'done' : within ? 'in' : 'out') + (ds === TODAY ? ' today' : '');
      const tip = md(ds) + (done ? ' · 已打卡' : within ? ' · 未打卡' : '');
      cells += '<div class="' + cls + '" title="' + tip + '">' + d + '</div>';
    }
    return '<div class="cal"><div class="cal-title">' + y + '年' + (m + 1) + '月</div><div class="cal-grid">' + cells + '</div></div>';
  }

  function reviewNumberBody(item, start, end){
    const st = BoStats.numberStats(state.logs.filter(l => l.itemId === item.id), start, end);
    if(st.count === 0) return emptyCardHtml('这段时间没有「' + esc(itemLabel(item)) + '」的记录');

    const pts = st.points;
    const unit = item.unit || '';
    const u = unit ? '<span class="s-unit">' + esc(unit) + '</span>' : '';
    const latest = st.latest || st.last;

    const stat = (label, valHtml, sub) =>
      '<div class="stat"><div class="s-label"><span class="s-dot blue"></span>' + label + '</div>' +
        '<div class="s-val">' + valHtml + '</div>' + (sub ? '<div class="s-sub">' + sub + '</div>' : '') + '</div>';

    let changeHtml, changeSub;
    if(st.change === null){
      changeHtml = '—';
      changeSub = '至少要 2 条记录';
    } else {
      const diff = st.change;
      const arrow = diff > 0 ? '↑' : diff < 0 ? '↓' : '→';
      const signed = (diff > 0 ? '+' : '') + fmtVal(diff);
      changeHtml = arrow + ' ' + signed + u;
      changeSub = '首 ' + fmtVal(st.first.value) + ' → 末 ' + fmtVal(st.last.value);
    }

    let body =
      '<div class="stat-grid">' +
        stat('最新', fmtVal(latest.value) + u, md(latest.date)) +
        stat('区间变化', changeHtml, changeSub) +
        stat('最高', fmtVal(st.max) + u, md(st.maxDate)) +
        stat('最低', fmtVal(st.min) + u, md(st.minDate)) +
        stat('平均', fmtVal(Math.round(st.avg * 100) / 100) + u, '共 ' + st.count + ' 条记录') +
      '</div>';

    if(pts.length < 2){
      body += '<div class="panel"><div class="chart-empty">记录满 2 条才有折线，现在只有 ' + pts.length + ' 条。</div></div>';
    } else {
      body += '<div class="panel">' +
        '<div class="panel-head"><h3>走势</h3><span class="panel-sub">' + md(start) + ' – ' + md(end) + ' · ' + pts.length + ' 条记录</span></div>' +
        buildLineChart(pts, start, end, unit) +
      '</div>';
    }
    return body;
  }

  function fmtTick(v){ return String(Math.round(v * 10) / 10); }

  function buildLineChart(pts, start, end, unit){
    const W = 760, H = 250, L = 46, R = 18, T = 18, B = 34;
    const vals = pts.map(p => p.value);
    let mn = Math.min.apply(null, vals), mx = Math.max.apply(null, vals);
    if(mn === mx){ mn -= 1; mx += 1; }
    const padV = (mx - mn) * 0.18;
    mn -= padV; mx += padV;
    const t0 = dstr(start).getTime(), t1 = dstr(end).getTime();
    const X = ds => L + ((dstr(ds).getTime() - t0) / ((t1 - t0) || 1)) * (W - L - R);
    const Y = v => T + (1 - (v - mn) / (mx - mn)) * (H - T - B);
    const bottom = H - B;

    let grid = '';
    const steps = 3;
    for(let i = 0; i <= steps; i++){
      const v = mn + (mx - mn) * i / steps;
      const y = Y(v).toFixed(1);
      grid += '<line x1="' + L + '" y1="' + y + '" x2="' + (W - R) + '" y2="' + y + '" stroke="#EDE9E0" stroke-width="1" stroke-dasharray="3 5"/>';
      grid += '<text x="' + (L - 10) + '" y="' + (Number(y) + 4) + '" text-anchor="end" font-size="11" fill="#A8A295">' + fmtTick(v) + '</text>';
    }
    let xticks = '';
    const ticks = 4;
    for(let i = 0; i < ticks; i++){
      const tt = t0 + (t1 - t0) * i / (ticks - 1);
      const dd = new Date(tt);
      const label = (dd.getMonth() + 1) + '/' + dd.getDate();
      const xx = L + (i / (ticks - 1)) * (W - L - R);
      const anchor = i === 0 ? 'start' : i === ticks - 1 ? 'end' : 'middle';
      xticks += '<text x="' + xx.toFixed(1) + '" y="' + (H - 8) + '" text-anchor="' + anchor + '" font-size="11" fill="#A8A295">' + label + '</text>';
    }
    const coords = pts.map(p => [X(p.date), Y(p.value)]);
    const line = coords.map((c, i) => (i ? 'L' : 'M') + c[0].toFixed(1) + ',' + c[1].toFixed(1)).join(' ');
    const area = line + ' L ' + coords[coords.length - 1][0].toFixed(1) + ',' + bottom + ' L ' + coords[0][0].toFixed(1) + ',' + bottom + ' Z';
    const dots = pts.map((p, i) =>
      '<circle cx="' + coords[i][0].toFixed(1) + '" cy="' + coords[i][1].toFixed(1) + '" r="3.6" fill="#fff" stroke="#7288D8" stroke-width="2.2" class="pt">' +
      '<title>' + md(p.date) + ' · ' + fmtVal(p.value) + (unit ? ' ' + esc(unit) : '') + '</title></circle>').join('');

    return '<svg class="line-chart" viewBox="0 0 ' + W + ' ' + H + '" preserveAspectRatio="xMidYMid meet" role="img" aria-label="折线图">' +
      '<defs><linearGradient id="areaBlue" x1="0" y1="0" x2="0" y2="1">' +
      '<stop offset="0" stop-color="#7288D8" stop-opacity=".22"/><stop offset="1" stop-color="#7288D8" stop-opacity="0"/></linearGradient></defs>' +
      grid + xticks +
      '<path d="' + area + '" fill="url(#areaBlue)"/>' +
      '<path d="' + line + '" fill="none" stroke="#7288D8" stroke-width="2.5" stroke-linecap="round" stroke-linejoin="round"/>' +
      dots +
    '</svg>';
  }

  function fmtAxisCents(c){
    const y = c / 100;
    if(y >= 10000) return '¥' + (y / 10000).toFixed(1) + '万';
    if(y >= 1000) return '¥' + (y / 1000).toFixed(1) + 'k';
    return '¥' + Math.round(y);
  }

  function buildSpendChart(points, grain){
    const W = 760, H = 220, L = 52, R = 14, T = 16, B = 34;
    const base = H - B;
    const plotW = W - L - R, plotH = base - T;
    const n = points.length || 1;
    const step = plotW / n;
    const barW = Math.min(34, Math.max(2, step * 0.62));
    const maxC = Math.max.apply(null, points.map(p => p.cents).concat([1]));
    let grid = '';
    const steps = 3;
    for(let i = 0; i <= steps; i++){
      const v = maxC * i / steps;
      const y = base - plotH * (v / maxC);
      grid += '<line x1="' + L + '" y1="' + y.toFixed(1) + '" x2="' + (W - R) + '" y2="' + y.toFixed(1) + '" stroke="#EDE9E0" stroke-width="1" stroke-dasharray="3 5"/>';
      grid += '<text x="' + (L - 9) + '" y="' + (y + 4).toFixed(1) + '" text-anchor="end" font-size="11" fill="#A8A295">' + fmtAxisCents(v) + '</text>';
    }
    let bars = '';
    points.forEach((p, i) => {
      const h = p.cents > 0 ? Math.max(2, plotH * (p.cents / maxC)) : 0;
      const x = L + step * i + (step - barW) / 2;
      const y = base - h;
      const rx = Math.min(4, barW / 2);
      const tip = '<title>' + esc(p.label) + ' · ' + money(p.cents / 100) + '</title>';
      if(h > 0){
        bars += '<rect x="' + x.toFixed(1) + '" y="' + y.toFixed(1) + '" width="' + barW.toFixed(1) + '" height="' + h.toFixed(1) + '" rx="' + rx.toFixed(1) + '" fill="#E9944F">' + tip + '</rect>';
      } else {
        bars += '<rect x="' + x.toFixed(1) + '" y="' + (base - 1) + '" width="' + barW.toFixed(1) + '" height="1" fill="#F3E3D3">' + tip + '</rect>';
      }
    });
    let idxs = [];
    if(n <= (grain === 'month' ? 12 : 8)){
      idxs = points.map((_, i) => i);
    } else {
      const count = 6;
      for(let k = 0; k < count; k++) idxs.push(Math.round(k * (n - 1) / (count - 1)));
      idxs = [...new Set(idxs)];
    }
    let xticks = '';
    idxs.forEach(i => {
      const p = points[i];
      if(!p) return;
      const x = L + step * (i + 0.5);
      xticks += '<text x="' + x.toFixed(1) + '" y="' + (H - 9) + '" text-anchor="middle" font-size="11" fill="#A8A295">' + esc(p.label) + '</text>';
    });
    return '<svg class="trend-chart" viewBox="0 0 ' + W + ' ' + H + '" preserveAspectRatio="xMidYMid meet" role="img" aria-label="支出趋势柱状图">' +
      grid +
      '<line x1="' + L + '" y1="' + base + '" x2="' + (W - R) + '" y2="' + base + '" stroke="#E7E1D6" stroke-width="1"/>' +
      bars + xticks +
    '</svg>';
  }

  function reviewMoneyBody(item, start, end){
    const itemLogs = state.logs.filter(l => l.itemId === item.id);
    const st = BoStats.moneyStats(itemLogs, start, end);
    if(st.count === 0) return emptyCardHtml('这段时间没有「' + esc(itemLabel(item)) + '」的记录');

    const stat = (dot, label, val, sub) =>
      '<div class="stat"><div class="s-label"><span class="s-dot ' + dot + '"></span>' + label + '</div>' +
        '<div class="s-val">' + val + '</div>' + (sub ? '<div class="s-sub">' + sub + '</div>' : '') + '</div>';

    const kind = ui.review.moneyKind || 'expense';
    const rows = st.rows[kind] || [];
    const totalC = kind === 'income' ? st.incomeC : st.expenseC;
    const palette = ['#E9944F','#5B9E86','#7288D8','#D98888','#C7A15C','#9488CC','#69A8B4','#B88CB4','#8FAF6B','#B0A79A'];

    const rowsHtml = rows.length
      ? rows.map((r, i) => {
          const pct = totalC > 0 ? r.cents / totalC : 0;
          const col = palette[i % palette.length];
          return '<div class="bd-row">' +
            '<div class="bd-name"><span class="bd-dot" style="background:' + col + '"></span>' + esc(catName(r.categoryId)) + '</div>' +
            '<div class="bd-track"><div class="bd-fill" style="width:' + (pct * 100).toFixed(1) + '%;background:' + col + '"></div></div>' +
            '<div class="bd-amt">' + money(r.cents / 100) + '</div>' +
            '<div class="bd-pct">' + (pct * 100).toFixed(1) + '%</div>' +
          '</div>';
        }).join('')
      : '<div class="chart-empty">这段时间没有' + (kind === 'expense' ? '支出' : '收入') + '记录' + (kind === 'expense' ? '，切到「收入」看看' : '，切到「支出」看看') + '</div>';

    const rangeDays = Math.round((dstr(end).getTime() - dstr(start).getTime()) / 86400000) + 1;
    const autoGrain = rangeDays > 62 ? 'month' : 'day';
    const grain = ui.review.moneyTrend || autoGrain;
    const trend = BoStats.spendTrend(itemLogs, start, end, grain);
    let trendMeta = '';
    if(trend.totalCents > 0){
      const peak = trend.points.reduce((a, b) => (b.cents > a.cents ? b : a), trend.points[0]);
      trendMeta = '<div class="trend-meta">合计 ' + money(trend.totalCents / 100) + ' · 最高 ' + esc(peak.label) + ' ' + money(peak.cents / 100) + '</div>';
    }
    const trendPanel = '<div class="panel trend-panel">' +
      '<div class="panel-head"><h3>支出趋势</h3>' +
        '<div class="seg">' +
          '<button class="' + (grain === 'day' ? 'active' : '') + '" data-action="review-trend" data-grain="day">按日</button>' +
          '<button class="' + (grain === 'month' ? 'active' : '') + '" data-action="review-trend" data-grain="month">按月</button>' +
        '</div>' +
      '</div>' + trendMeta +
      (trend.totalCents > 0
        ? buildSpendChart(trend.points, grain)
        : '<div class="chart-empty">这段时间没有支出记录</div>') +
    '</div>';

    return '<div class="stat-grid">' +
        stat('sage', '收入合计', signedMoney(st.incomeC / 100)) +
        stat('apricot', '支出合计', signedMoney(st.expenseC / 100)) +
        stat('ink', '结余', signedMoney(st.balanceC / 100)) +
      '</div>' +
      '<div class="panel">' +
        '<div class="panel-head"><h3>分类汇总</h3>' +
          '<div class="seg">' +
            '<button class="' + (kind === 'expense' ? 'active' : '') + '" data-action="review-mkind" data-kind="expense">支出</button>' +
            '<button class="' + (kind === 'income' ? 'active' : '') + '" data-action="review-mkind" data-kind="income">收入</button>' +
          '</div>' +
        '</div>' + rowsHtml +
      '</div>' + trendPanel;
  }

  /* ================= 明细（记录预览与清理） ================= */
  function bydayRangeText(start, end){
    return start === end ? md(start) + ' ' + wk(start) : md(start) + ' – ' + md(end);
  }

  function getBydayRange(){
    const b = ui.byday;
    if(b.mode !== 'range'){
      let d = b.date || TODAY;
      if(d > TODAY) d = TODAY;
      b.date = d;
      return [d, d];
    }
    let s = b.start || addDays(TODAY, -6);
    let e = b.end || TODAY;
    if(s > e){ const t = s; s = e; e = t; }
    if(s > TODAY) s = TODAY;
    if(e > TODAY) e = TODAY;
    b.start = s;
    b.end = e;
    return [s, e];
  }

  function bydayLog(l){
    const it = itemById(l.itemId);
    return !!it && !isDeleted(it);
  }

  function bydayItemSummary(it, logs){
    if(it.type === 'check'){
      const days = new Set(logs.map(l => l.date)).size;
      return '打卡 · ' + days + ' 天已完成';
    }
    if(it.type === 'number'){
      const sorted = logs.slice().sort((a, b) => a.date === b.date ? a.createdAt - b.createdAt : a.date.localeCompare(b.date));
      const last = sorted[sorted.length - 1];
      const avg = logs.reduce((s, l) => s + l.value, 0) / logs.length;
      const unit = it.unit ? ' ' + esc(it.unit) : '';
      return '记数 · ' + logs.length + ' 条 · 最新 ' + fmtVal(last.value) + unit + ' · 平均 ' + fmtVal(Math.round(avg * 100) / 100) + unit;
    }
    const expC = logs.filter(l => l.kind === 'expense').reduce((s, l) => s + Math.round(l.amount * 100), 0);
    const incC = logs.filter(l => l.kind === 'income').reduce((s, l) => s + Math.round(l.amount * 100), 0);
    return '记账 · ' + logs.length + ' 笔 · 支出 ' + money(expC / 100) + ' / 收入 ' + money(incC / 100);
  }

  function bydayRecHtml(it, l){
    let main, val = '';
    if(it.type === 'check'){
      main = '<span class="byday-rec-name">已完成</span>';
    } else if(it.type === 'number'){
      main = '<span class="byday-rec-name">' + fmtVal(l.value) + (it.unit ? ' ' + esc(it.unit) : '') + '</span>';
    } else {
      const isIn = l.kind === 'income';
      main = '<span class="byday-rec-name">' + esc(catName(l.categoryId)) + '</span>';
      val = '<span class="byday-rec-amt' + (isIn ? ' in' : '') + '">' + (isIn ? '+' : '-') + money(l.amount) + '</span>' +
        '<span class="byday-rec-kind">' + (isIn ? '收入' : '支出') + '</span>';
    }
    const note = l.note ? '<span class="byday-rec-note">' + esc(l.note) + '</span>' : '';
    return '<div class="byday-rec">' +
      '<div class="byday-rec-body">' + main + note + '</div>' + val +
      '<button class="mini-btn danger byday-rec-del" data-action="del-log" data-id="' + l.id + '">删除</button>' +
    '</div>';
  }

  function bydayDayCard(ds, logs, allowDayDelete){
    const groups = new Map();
    logs.forEach(l => {
      if(!groups.has(l.itemId)) groups.set(l.itemId, []);
      groups.get(l.itemId).push(l);
    });
    const dayItems = [...groups.keys()].map(id => itemById(id)).filter(Boolean).sort((a, b) => a.createdAt - b.createdAt);
    const groupsHtml = dayItems.map(it => {
      const arr = groups.get(it.id).slice().sort((a, b) => a.createdAt - b.createdAt);
      let sub = '';
      if(it.type === 'check') sub = '打卡 · 已完成';
      else if(it.type === 'number'){
        sub = '记数 · ' + arr.map(l => fmtVal(l.value)).join(' / ') + (it.unit ? ' ' + esc(it.unit) : '');
      } else {
        const expC = arr.filter(l => l.kind === 'expense').reduce((s, l) => s + Math.round(l.amount * 100), 0);
        const incC = arr.filter(l => l.kind === 'income').reduce((s, l) => s + Math.round(l.amount * 100), 0);
        sub = '记账 · ' + arr.length + ' 笔（支出 ' + money(expC / 100) + ' / 收入 ' + money(incC / 100) + '）';
      }
      return '<div class="byday-group">' +
        '<div class="byday-group-head">' +
          '<div class="byday-group-title">' +
            '<span class="rec-dot ' + typeColor(it.type) + '"></span>' +
            '<b>' + esc(itemLabel(it)) + '</b>' +
            '<span class="type-tag ' + typeColor(it.type) + '">' + TYPES[it.type].label + '</span>' +
            '<span class="byday-group-sub">' + sub + '</span>' +
          '</div>' +
          '<button class="mini-btn danger" data-action="byday-del-item-day" data-id="' + it.id + '" data-date="' + ds + '">删除该事项当天</button>' +
        '</div>' +
        '<div class="byday-recs">' + arr.map(l => bydayRecHtml(it, l)).join('') + '</div>' +
      '</div>';
    }).join('');
    return '<section class="panel byday-day">' +
      '<div class="byday-day-head">' +
        '<div class="byday-day-title"><b>' + md(ds) + '</b><span class="byday-week">' + wk(ds) + '</span>' +
          (ds === TODAY ? '<span class="badge byday-today-badge">今天</span>' : '') +
          '<span class="byday-day-count">' + logs.length + ' 条记录</span></div>' +
        (allowDayDelete
          ? '<button class="mini-btn danger" data-action="byday-del-day" data-date="' + ds + '">删除当天全部</button>'
          : '') +
      '</div>' + groupsHtml +
    '</section>';
  }

  function renderByday(){
    const b = ui.byday;
    const [start, end] = getBydayRange();
    const allLogs = state.logs.filter(l => l.date >= start && l.date <= end && bydayLog(l));

    const byDate = new Map();
    const byItem = new Map();
    allLogs.forEach(l => {
      if(!byDate.has(l.date)) byDate.set(l.date, []);
      byDate.get(l.date).push(l);
      if(!byItem.has(l.itemId)) byItem.set(l.itemId, []);
      byItem.get(l.itemId).push(l);
    });
    const dates = [...byDate.keys()].sort().reverse();
    const items = [...byItem.keys()].map(id => itemById(id)).filter(Boolean).sort((a, c) => a.createdAt - c.createdAt);

    const isRange = b.mode === 'range';
    const monthStart = (() => { const d = dstr(TODAY); return fmtDate(new Date(d.getFullYear(), d.getMonth(), 1)); })();
    const quickActive = k => {
      if(!isRange) return false;
      if(k === '7') return start === addDays(TODAY, -6) && end === TODAY;
      if(k === '30') return start === addDays(TODAY, -29) && end === TODAY;
      return start === monthStart && end === TODAY;
    };

    const controls = isRange
      ? '<input type="date" id="byday-start" class="date-input byday-date" max="' + TODAY + '" value="' + start + '">' +
        '<span class="byday-sep">至</span>' +
        '<input type="date" id="byday-end" class="date-input byday-date" max="' + TODAY + '" value="' + end + '">' +
        '<div class="byday-quick">' +
          '<button class="chip' + (quickActive('7') ? ' active' : '') + '" data-action="byday-quick" data-range="7">近 7 天</button>' +
          '<button class="chip' + (quickActive('30') ? ' active' : '') + '" data-action="byday-quick" data-range="30">近 30 天</button>' +
          '<button class="chip' + (quickActive('month') ? ' active' : '') + '" data-action="byday-quick" data-range="month">本月</button>' +
        '</div>'
      : '<button class="dn-btn byday-nav" data-action="byday-prev" title="前一天">‹</button>' +
        '<input type="date" id="byday-date" class="date-input byday-date" max="' + TODAY + '" value="' + start + '">' +
        '<button class="dn-btn byday-nav" data-action="byday-next" title="后一天"' + (start >= TODAY ? ' disabled' : '') + '>›</button>' +
        (start !== TODAY ? '<button class="btn-today" data-action="byday-today">回到今天</button>' : '');

    const bar = '<div class="panel byday-bar">' +
      '<div class="byday-bar-top">' +
        '<div class="seg" id="byday-mode">' +
          '<button class="' + (!isRange ? 'active' : '') + '" data-action="byday-mode" data-mode="day">单日</button>' +
          '<button class="' + (isRange ? 'active' : '') + '" data-action="byday-mode" data-mode="range">一段时间</button>' +
        '</div>' +
        '<div class="byday-controls">' + controls + '</div>' +
      '</div>' +
    '</div>';

    if(allLogs.length === 0){
      mainEl.innerHTML = '<div class="page">' +
        reviewHeaderHtml() +
        bar +
        '<div class="empty-card">' + SPROUT + '<div>' + bydayRangeText(start, end) + ' 没有记录</div>' +
          '<div class="byday-empty-sub">换个日期或范围看看；当前筛选只显示未删除事项的记录</div></div>' +
      '</div>';
      return;
    }

    const stat = (label, val, sub) =>
      '<div class="stat"><div class="s-label"><span class="s-dot ink"></span>' + label + '</div>' +
        '<div class="s-val">' + val + '</div>' + (sub ? '<div class="s-sub">' + sub + '</div>' : '') + '</div>';

    const stats = '<div class="stat-grid">' +
      stat('记录总数', allLogs.length + '<span class="s-unit">条</span>', bydayRangeText(start, end)) +
      stat('有记录天数', dates.length + '<span class="s-unit">天</span>', start === end ? '单日' : '共 ' + dates.length + ' 天有记录') +
      stat('涉及事项', items.length + '<span class="s-unit">个</span>', '只统计未删除事项') +
    '</div>';

    const bulkLabel = (isRange ? '删除范围内全部' : '删除当天全部') + '（' + allLogs.length + ' 条）';
    const overviewHead = '<div class="byday-overview-head">' +
      '<div><b>按事项清理</b><span class="byday-overview-sub">只删除 ' + bydayRangeText(start, end) + ' 内的记录，不会删除事项本身</span></div>' +
      '<button class="mini-btn danger byday-bulk-del" data-action="byday-del-range">' + bulkLabel + '</button>' +
    '</div>';

    const itemRows = items.map(it => {
      const arr = byItem.get(it.id);
      return '<div class="byday-item-row">' +
        '<div class="byday-item-id">' +
          '<span class="rec-dot ' + typeColor(it.type) + '"></span>' +
          '<span class="byday-item-name">' + esc(itemLabel(it)) + '</span>' +
          '<span class="type-tag ' + typeColor(it.type) + '">' + TYPES[it.type].label + '</span>' +
        '</div>' +
        '<div class="byday-item-sub">' + bydayItemSummary(it, arr) + '</div>' +
        '<button class="mini-btn danger byday-item-del" data-action="byday-del-item" data-id="' + it.id + '">删除该项</button>' +
      '</div>';
    }).join('');
    const overview = '<div class="panel byday-overview">' + overviewHead + '<div class="byday-item-list">' + itemRows + '</div></div>';

    const dayCards = dates.map(ds => bydayDayCard(ds, byDate.get(ds), isRange)).join('');

    mainEl.innerHTML = '<div class="page">' +
      reviewHeaderHtml() +
      bar + stats + overview + '<div class="byday-days">' + dayCards + '</div>' +
    '</div>';
  }

  function confirmDeleteLogs(title, text, removeFn){
    confirmDialog({
      title,
      text,
      okText: '删除记录',
      onOk: () => {
        const prev = state.logs;
        const kept = removeFn(prev);
        const keptIds = new Set(kept.map(l => l.id));
        const ts = nowTs();
        prev.forEach(l => { if(l && !keptIds.has(l.id)) rollbackBillForLog(l, ts); });
        state.logs = kept;
        const n = prev.length - kept.length;
        persist(); render();
        toast(n > 0 ? '已删除 ' + n + ' 条记录' : '没有可删除的记录');
      }
    });
  }

  function askDeleteBydayRange(start, end){
    const logs = state.logs.filter(l => l.date >= start && l.date <= end && bydayLog(l));
    if(!logs.length) return;
    const days = new Set(logs.map(l => l.date)).size;
    const scope = start === end ? md(start) + ' 当天' : bydayRangeText(start, end) + '（' + days + ' 天）';
    confirmDeleteLogs(
      '删除' + (start === end ? '当天全部记录？' : '范围内全部记录？'),
      '将删除 ' + scope + ' 的全部 <b>' + logs.length + ' 条</b>记录；涉及 ' + new Set(logs.map(l => l.itemId)).size + ' 个事项。' +
        '只删记录，不删事项本身；其他日期不受影响，删除后统计和回顾会同步变化。',
      ls => ls.filter(l => !(l.date >= start && l.date <= end && bydayLog(l)))
    );
  }

  function askDeleteBydayItemScope(itemId, start, end){
    const it = itemById(itemId);
    if(!it) return;
    const logs = state.logs.filter(l => l.itemId === itemId && l.date >= start && l.date <= end && bydayLog(l));
    if(!logs.length) return;
    const days = new Set(logs.map(l => l.date)).size;
    confirmDeleteLogs(
      '删除「' + esc(itemLabel(it)) + '」在' + (start === end ? '当天的记录？' : '所选范围的记录？'),
      '将删除 ' + bydayRangeText(start, end) + ' 内「' + esc(itemLabel(it)) + '」的 <b>' + logs.length + ' 条</b>记录（' + days + ' 天）。' +
        '不影响其他事项，也不影响该事项在其他日期的数据。',
      ls => ls.filter(l => !(l.itemId === itemId && l.date >= start && l.date <= end && bydayLog(l)))
    );
  }

  function askDeleteBydayItemDay(itemId, ds){
    const it = itemById(itemId);
    if(!it) return;
    const logs = state.logs.filter(l => l.itemId === itemId && l.date === ds && bydayLog(l));
    if(!logs.length) return;
    confirmDeleteLogs(
      '删除「' + esc(itemLabel(it)) + '」在 ' + md(ds) + ' 的记录？',
      '将删除该事项 ' + md(ds) + ' 的全部 <b>' + logs.length + ' 条</b>记录。不影响该事项其他日期，也不影响当天其他事项。',
      ls => ls.filter(l => !(l.itemId === itemId && l.date === ds && bydayLog(l)))
    );
  }

  function askDeleteBydayDay(ds){
    const logs = state.logs.filter(l => l.date === ds && bydayLog(l));
    if(!logs.length) return;
    confirmDeleteLogs(
      '删除 ' + md(ds) + ' 的全部记录？',
      '将删除 ' + md(ds) + ' 所有事项的 <b>' + logs.length + ' 条</b>记录。其他日期不受影响，删除后统计和回顾会同步变化。',
      ls => ls.filter(l => !(l.date === ds && bydayLog(l)))
    );
  }

  /* ================= 日子（重要日子，过去累计 / 未来倒数） ================= */
  function fmtFullDate(s){
    const d = dstr(s);
    return d.getFullYear() + '年' + (d.getMonth() + 1) + '月' + d.getDate() + '日';
  }

  function dateDiffDays(from, to){
    const a = dstr(from), b = dstr(to);
    const ua = Date.UTC(a.getFullYear(), a.getMonth(), a.getDate());
    const ub = Date.UTC(b.getFullYear(), b.getMonth(), b.getDate());
    return Math.round((ub - ua) / 86400000);
  }

  /** 不设方向：只按日期相对今天自动判断 —— 过去「已经过了 N 天」、未来「还有 N 天」、当天「就是今天」 */
  function dayView(a){
    const diff = dateDiffDays(a.date, TODAY); // 正数 = 日期在今天之前
    if(diff > 0) return {days: diff, phrase: '已经过了', cls: 'past'};
    if(diff === 0) return {days: 0, phrase: '就是今天', cls: 'today'};
    return {days: -diff, phrase: '还有', cls: 'future'};
  }

  function renderAnniversaries(){
    const list = (state.anniversaries || []).map(a => ({a, v: dayView(a)}))
      .sort((x, y) => (x.v.days - y.v.days) || (x.a.date === y.a.date ? x.a.createdAt - y.a.createdAt : (x.a.date < y.a.date ? -1 : 1)));

    let body;
    if(list.length === 0){
      body = '<div class="empty-card">' + SPROUT + '<div>暂无纪念日，请添加重要的日子</div>' +
        '<button class="btn btn-primary" data-action="new-anniv">＋ 新建日子</button></div>';
    } else {
      body = '<div class="ann-grid">' + list.map(({a, v}) => {
        const daysHtml = v.days === 0
          ? '<div class="ann-days"><span class="ann-today">就是今天</span></div>'
          : '<div class="ann-days"><span class="ann-phrase">' + v.phrase + '</span><span class="ann-num">' + v.days + '</span><span class="ann-unit">天</span></div>';
        return '<div class="ann-card ' + v.cls + '">' +
          '<div class="ann-head"><span class="ann-date">' + esc(fmtFullDate(a.date)) + ' · ' + wk(a.date) + '</span></div>' +
          '<div class="ann-name">' + esc(a.name) + '</div>' +
          daysHtml +
          '<div class="ann-foot">' +
            '<div class="ann-actions">' +
              '<button class="mini-btn" data-action="edit-anniv" data-id="' + a.id + '">编辑</button>' +
              '<button class="mini-btn danger" data-action="delete-anniv" data-id="' + a.id + '">删除</button>' +
            '</div>' +
          '</div>' +
        '</div>';
      }).join('') + '</div>';
    }

    mainEl.innerHTML = '<div class="page">' +
      '<header class="topbar"><div><h1>重要日子</h1><p class="sub">记下重要的日子 · 过去看已经过了多久，未来看还有多久</p></div>' +
        '<button class="btn btn-primary" data-action="new-anniv">＋ 新建日子</button></header>' +
      body +
    '</div>';
  }

  function openAnnivModal(id){
    const editing = id ? (state.anniversaries || []).find(a => a.id === id) : null;
    const m = editing ? {name: editing.name, date: editing.date} : {name: '', date: TODAY};
    const {overlay, close} = openOverlay(
      '<div class="overlay"><div class="modal" style="max-width:420px">' +
        '<div class="modal-head"><h3>' + (editing ? '编辑日子' : '新建日子') + '</h3><button class="x-btn" data-close>×</button></div>' +
        '<div class="field"><label>名称</label>' +
          '<input id="an-name" class="input" maxlength="16" autocomplete="off" placeholder="比如：生日、结婚纪念、旅行出发" value="' + esc(m.name) + '">' +
          '<div class="hint" id="an-name-hint">请填写纪念日名称</div></div>' +
        '<div class="field" style="margin-bottom:0"><label>日期</label>' +
          '<input id="an-date" type="date" class="input" value="' + esc(m.date) + '">' +
          '<div class="ann-date-hint">日期在今天之前，显示已经过了多少天；在今天之后，显示还有多少天</div></div>' +
        '<div class="modal-foot"><button class="btn btn-soft" data-close>取消</button>' +
          '<button class="btn btn-primary" id="an-save" disabled>' + (editing ? '保存' : '创建') + '</button></div>' +
      '</div></div>');
    const nameEl = overlay.querySelector('#an-name');
    const dateEl = overlay.querySelector('#an-date');
    const nameHint = overlay.querySelector('#an-name-hint');
    const saveBtn = overlay.querySelector('#an-save');

    function refresh(){
      const n = nameEl.value.trim();
      const d = dateEl.value;
      const ok = !!n && !!d;
      saveBtn.disabled = !ok;
      nameHint.classList.toggle('show', nameEl.value !== '' && !n);
    }
    nameEl.addEventListener('input', refresh);
    dateEl.addEventListener('change', refresh);
    function doSave(){
      if(saveBtn.disabled) return;
      const name = nameEl.value.trim().slice(0, 16);
      const date = dateEl.value;
      if(!name || !date) return;
      const ts = nowTs();
      if(editing){
        editing.name = name; editing.date = date; editing.updatedAt = ts;
      } else {
        if(!Array.isArray(state.anniversaries)) state.anniversaries = [];
        state.anniversaries.push({id: genId(), name, date, createdAt: ts, updatedAt: ts});
      }
      persist(); close(); render();
      toast(editing ? '已保存日子' : '已添加日子');
    }
    saveBtn.addEventListener('click', doSave);
    keyHandler = e => {
      if(e.key === 'Escape') close();
      if(e.key === 'Enter'){ e.preventDefault(); if(!saveBtn.disabled) doSave(); }
    };
    refresh();
    nameEl.focus();
  }

  function askDeleteAnniv(id){
    const a = (state.anniversaries || []).find(x => x.id === id);
    if(!a) return;
    confirmDialog({
      title: '删除日子「' + esc(a.name) + '」？',
      text: '删除后不可恢复，不影响其他数据和记录。',
      okText: '删除',
      onOk: () => {
        state.anniversaries = (state.anniversaries || []).filter(x => x.id !== id);
        persist(); render(); toast('已删除日子');
      }
    });
  }

  /* ================= 提醒（v1.4） ================= */
  function remindEventRowHtml(x){
    const r = x.r;
    const sub = whenLabel(r.date, r.time) + (r.note ? ' · ' + esc(r.note) : '');
    const actions =
      '<button class="mini-btn" data-action="remind-done" data-id="' + esc(r.id) + '">完成</button>' +
      (x.isPast ? '<button class="mini-btn" data-action="remind-snooze" data-id="' + esc(r.id) + '">顺延到明天</button>' : '') +
      '<button class="mini-btn" data-action="remind-edit" data-id="' + esc(r.id) + '">编辑</button>' +
      '<button class="mini-btn danger" data-action="remind-del" data-id="' + esc(r.id) + '">删除</button>';
    return '<div class="rem-row' + (x.inPeriod ? '' : ' dim') + '">' +
      '<span class="rem-dot sage"></span>' +
      '<div class="rem-main">' +
        '<div class="rem-title-line"><span class="rem-title">' + esc(r.title) + '</span>' +
          '<span class="rem-status ' + x.status.tone + '">' + x.status.text + '</span>' +
          (x.inPeriod ? '' : '<span class="rem-flag">未到提醒期</span>') +
        '</div>' +
        '<div class="rem-sub">' + sub + '</div>' +
      '</div>' +
      '<div class="rem-actions">' + actions + '</div>' +
    '</div>';
  }

  function remindDailyRowHtml(it, nowMin){
    const logged = R.hasLogOn(state, it.id, TODAY);
    const t = R.timeToMinutes(it.remindTime);
    let status, btn = '';
    if(logged){
      status = '<span class="rem-status done">今日已完成</span>';
    } else if(t !== null && nowMin >= t){
      status = '<span class="rem-status today">待记录</span>';
      btn = '<button class="mini-btn warm" data-action="daily-record" data-id="' + esc(it.id) + '">去记录</button>';
    } else {
      status = '<span class="rem-status future">今天 ' + esc(it.remindTime) + ' 提醒</span>';
    }
    return '<div class="rem-row">' +
      '<span class="rem-dot ' + (it.type === 'check' ? 'sage' : 'blue') + '"></span>' +
      '<div class="rem-main">' +
        '<div class="rem-title-line"><span class="rem-title">' + esc(it.name) + '</span>' +
          '<span class="type-tag ' + typeColor(it.type) + '">' + TYPES[it.type].label + '</span>' + status + '</div>' +
        '<div class="rem-sub">每日 ' + esc(it.remindTime) + ' 提醒' + (logged ? ' · 今天已记录' : '') + '</div>' +
      '</div>' +
      '<div class="rem-actions">' + btn +
        '<button class="mini-btn" data-action="edit-item" data-id="' + esc(it.id) + '">改提醒</button>' +
      '</div>' +
    '</div>';
  }

  function remindDoneRowHtml(r){
    return '<div class="rem-row done">' +
      '<span class="rem-dot off"></span>' +
      '<div class="rem-main">' +
        '<div class="rem-title-line"><span class="rem-title">' + esc(r.title) + '</span><span class="rem-status done">已完成</span></div>' +
        '<div class="rem-sub">' + whenLabel(r.date, r.time) + (r.doneAt ? ' · 完成于 ' + fmtDateTime(r.doneAt) : '') + (r.note ? ' · ' + esc(r.note) : '') + '</div>' +
      '</div>' +
      '<div class="rem-actions">' +
        '<button class="mini-btn" data-action="remind-undone" data-id="' + esc(r.id) + '">恢复待办</button>' +
        '<button class="mini-btn danger" data-action="remind-del" data-id="' + esc(r.id) + '">删除</button>' +
      '</div>' +
    '</div>';
  }

  function renderReminders(){
    const prefs = remindPrefs();
    const nowMin = nowMinutes();
    const nowMs = Date.now();
    const allReminders = state.reminders || [];
    const events = allReminders.filter(r => r && !r.done);
    const doneEvents = allReminders.filter(r => r && r.done).sort((a, b) => (b.doneAt || 0) - (a.doneAt || 0));
    const dailyAll = R.dailyItems(state).slice().sort((a, b) =>
      String(a.remindTime || '').localeCompare(String(b.remindTime || '')) ||
      String(a.name).localeCompare(String(b.name), 'zh-CN'));

    const todo = events.map(r => {
      const bd = R.effectiveBeforeDays(r.remindBeforeDays, prefs.eventDays);
      const isPast = R.toMs(r.date, r.time) < nowMs;
      return {r, date:r.date, time:r.time || '', isPast, status:R.statusOf(r.date, TODAY, r.time), inPeriod:R.isInReminderPeriod(r.date, bd, TODAY, r.time, nowMs)};
    }).sort((a, b) => {
      if(a.isPast !== b.isPast) return a.isPast ? -1 : 1;
      if(a.date !== b.date) return a.date < b.date ? -1 : 1;
      if(a.time !== b.time) return a.time < b.time ? -1 : 1;
      return String(a.r.title).localeCompare(String(b.r.title), 'zh-CN');
    });

    const isEmpty = !allReminders.length && !dailyAll.length;
    let body;
    if(isEmpty){
      body = '<div class="empty-card">' + SPROUT +
        '<div>暂无提醒。新建事件提醒后，将在设定时间提醒。</div>' +
        '<button class="btn btn-primary" data-action="new-remind-event">＋ 事件提醒</button>' +
        '<div class="rem-empty-tip">本页仅管理事项提醒（事件提醒与打卡、记数事项的每日提醒）。周期账单请在「账单 → 周期账单」中管理，其到期提醒可在「设置 → 提醒」中开启或关闭。</div>' +
      '</div>';
    } else {
      let html = '<section class="rem-sec">' +
        '<div class="section-head"><h2>待办 <span class="rem-count">' + todo.length + ' 项</span></h2></div>' +
        (todo.length
          ? '<div class="rem-list">' + todo.map(remindEventRowHtml).join('') + '</div>'
          : '<div class="empty-mini">暂无待办事项</div>') +
      '</section>';
      if(dailyAll.length){
        html += '<section class="rem-sec">' +
          '<div class="section-head"><h2>每日 <span class="rem-count">' + dailyAll.length + ' 项</span></h2></div>' +
          '<div class="rem-list">' + dailyAll.map(it => remindDailyRowHtml(it, nowMin)).join('') + '</div>' +
        '</section>';
      }
      if(doneEvents.length){
        html += '<section class="rem-sec">' +
          '<div class="section-head"><h2>已完成 <span class="rem-count">' + doneEvents.length + ' 项</span></h2>' +
            '<button class="mini-btn danger" data-action="remind-clear-done">清除已完成</button></div>' +
          '<div class="rem-list">' + doneEvents.map(remindDoneRowHtml).join('') + '</div>' +
        '</section>';
      }
      body = html;
    }
    if(!prefs.itemRemind){
      body = '<div class="rem-off-banner">事项提醒已在「设置 → 提醒」中关闭，到期将不再提醒或推送通知；下方待办与每日提醒仍可正常管理。</div>' + body;
    }

    mainEl.innerHTML = '<div class="page">' +
      '<header class="topbar"><div><h1>提醒</h1><p class="sub">事件提醒与每日提醒</p></div>' +
        '<div class="topbar-actions">' +
          '<button class="btn btn-primary btn-sm" data-action="new-remind-event">＋ 事件提醒</button>' +
        '</div></header>' + body +
    '</div>';
  }

  /* ================= 账单（收支回顾 + 周期账单） ================= */
  function billsHeaderHtml(){
    const tab = ui.bills.tab === 'recurring' ? 'recurring' : (ui.bills.tab === 'cats' ? 'cats' : 'review');
    return '<header class="topbar"><div><h1>账单</h1><p class="sub">收支回顾、周期账单与分类管理</p></div>' +
      '<div class="seg page-tabs" id="bills-tabs">' +
        '<button type="button" data-action="bills-tab" data-tab="review"' + (tab === 'review' ? ' class="active"' : '') + '>账单回顾</button>' +
        '<button type="button" data-action="bills-tab" data-tab="recurring"' + (tab === 'recurring' ? ' class="active"' : '') + '>周期账单</button>' +
        '<button type="button" data-action="bills-tab" data-tab="cats"' + (tab === 'cats' ? ' class="active"' : '') + '>分类管理</button>' +
      '</div></header>';
  }

  function renderBillsTab(){
    if(ui.bills.tab === 'recurring') renderRecurring();
    else if(ui.bills.tab === 'cats') renderBillsCats();
    else renderBillsReview();
  }

  function renderBillsCats(){
    mainEl.innerHTML = '<div class="page">' + billsHeaderHtml() +
      '<div class="set-grid">' +
        '<section class="set-card">' +
          '<h3>账单分类</h3>' +
          '<p class="desc">记账时使用的分类，可新增，也可隐藏不再使用的分类；隐藏不影响历史记录与统计。</p>' +
          '<div class="cat-cols">' + catColHtml('expense', '支出') + catColHtml('income', '收入') + '</div>' +
        '</section>' +
      '</div>' +
    '</div>';
    if(ui._focusCat){
      const kind = ui._focusCat;
      ui._focusCat = null;
      const inp = mainEl.querySelector('.cat-input[data-kind="' + kind + '"]');
      if(inp) inp.focus();
    }
  }

  function catColHtml(kind, title){
    const cats = state.categories.filter(c => c.kind === kind);
    return '<div class="cat-col">' +
      '<h4>' + title + '</h4>' +
      '<div class="cat-list">' +
        cats.map(c =>
          '<div class="cat-row' + (c.hidden ? ' hidden' : '') + '">' +
            '<span class="cname">' + esc(c.name) + '</span>' +
            '<button class="mini-btn" data-action="toggle-cat" data-cid="' + esc(c.id) + '">' + (c.hidden ? '恢复显示' : '隐藏') + '</button>' +
          '</div>').join('') +
      '</div>' +
      '<div class="cat-add">' +
        '<input class="input cat-input" data-kind="' + kind + '" maxlength="6" autocomplete="off" placeholder="新增' + (kind === 'expense' ? '支出' : '收入') + '分类">' +
        '<button class="btn btn-soft" data-action="add-cat" data-kind="' + kind + '">添加</button>' +
      '</div>' +
    '</div>';
  }


  function renderBillsReview(){
    const any = ledgerAny();
    const ledger = any && !isDeleted(any) ? any : null;
    if(!ledger){
      mainEl.innerHTML = '<div class="page">' + billsHeaderHtml() +
        '<div class="empty-card">' + SPROUT + '<div>暂无账单。请先在「今天」页添加账单，之后即可使用随手记并查看账单回顾。</div>' +
        '<button class="btn btn-primary" data-action="go-today">去今天页</button></div>' +
      '</div>';
      return;
    }
    const active = activeLedger();
    const [start, end] = getRange();
    const toolbar = '<div class="bill-review-bar">' +
      '<div class="chip-row">' + rangeChipsHtml() + '</div>' +
      (active
        ? '<button class="btn btn-primary btn-sm" data-action="quick-bill" data-id="' + esc(active.id) + '">＋ 随手记</button>'
        : '<span class="bill-inactive-note">账单已停用，启用后才能随手记</span>') +
    '</div>';
    mainEl.innerHTML = '<div class="page">' + billsHeaderHtml() + toolbar + reviewMoneyBody(ledger, start, end) + '</div>';
  }

  function billRowHtml(r){
    const status = r.enabled ? R.statusOf(r.nextDate, TODAY) : null;
    const lastPaid = lastPaidOf(r);
    const sub = R.billScheduleLabel(r) + ' · ' + money(r.amount) + ' · 下次付费 ' + md(r.nextDate) + ' ' + wk(r.nextDate) +
      (lastPaid ? ' · 上次已记 ' + md(lastPaid) : '') + (r.note ? ' · ' + esc(r.note) : '');
    return '<div class="rem-row' + (r.enabled ? '' : ' dim') + '">' +
      '<span class="rem-dot ' + (r.enabled ? 'apricot' : 'off') + '"></span>' +
      '<div class="rem-main">' +
        '<div class="rem-title-line"><span class="rem-title">' + esc(r.name) + '</span>' +
          (status ? '<span class="rem-status ' + status.tone + '">' + status.text + '</span>' : '<span class="rem-status off">已停用</span>') +
        '</div>' +
        '<div class="rem-sub">' + sub + '</div>' +
      '</div>' +
      '<div class="rem-actions">' +
        '<button class="mini-btn" data-action="edit-bill" data-id="' + esc(r.id) + '">编辑</button>' +
        '<button class="mini-btn" data-action="toggle-bill" data-id="' + esc(r.id) + '">' + (r.enabled ? '停用' : '启用') + '</button>' +
        '<button class="mini-btn danger" data-action="del-bill" data-id="' + esc(r.id) + '">删除</button>' +
      '</div>' +
    '</div>';
  }

  function renderRecurring(){
    const all = state.recurring || [];
    const active = all.filter(r => r && r.enabled).sort((a, b) =>
      String(a.nextDate).localeCompare(String(b.nextDate)) ||
      String(a.name).localeCompare(String(b.name), 'zh-CN'));
    const off = all.filter(r => r && !r.enabled).sort((a, b) => String(a.name).localeCompare(String(b.name), 'zh-CN'));
    const eq = R.monthlyEquivalent(all);
    let body;
    if(!all.length){
      body = '<div class="empty-card">' + SPROUT +
        '<div>还没有周期账单。可在此定义每月或每年的固定支出，到期前将按提醒设置提示。</div>' +
        '<button class="btn btn-primary" data-action="new-bill">＋ 新建周期账单</button>' +
        '<div class="rem-empty-tip">续费后在「今天」页使用「周期记」记录；完成本期续费后，下一期到期前将不再重复提醒。</div>' +
      '</div>';
    } else {
      let html = '<div class="bill-review-bar">' +
        '<div class="bill-summary">折合每月约 <b>' + money(eq).replace(/\.00$/, '') + '</b> <span>（仅参考，不计入账单流水）</span></div>' +
        '<button class="btn btn-primary btn-sm" data-action="new-bill">＋ 新建周期账单</button>' +
      '</div>';
      if(!remindPrefs().billRemind){
        html += '<div class="rem-off-banner">周期账单提醒已在「设置 → 提醒」中关闭，到期将不再提醒或推送通知；周期账单不受影响，可正常启用与周期记。</div>';
      }
      if(active.length){
        html += '<section class="rem-sec">' +
          '<div class="section-head"><h2>启用中 <span class="rem-count">' + active.length + ' 项</span></h2></div>' +
          '<div class="rem-list">' + active.map(billRowHtml).join('') + '</div>' +
        '</section>';
      }
      if(off.length){
        html += '<section class="rem-sec">' +
          '<div class="section-head"><h2>已停用 <span class="rem-count">' + off.length + ' 项</span></h2></div>' +
          '<div class="rem-list">' + off.map(billRowHtml).join('') + '</div>' +
        '</section>';
      }
      body = html;
    }
    mainEl.innerHTML = '<div class="page">' + billsHeaderHtml() + body + '</div>';
  }

  function parseBeforeDaysInput(el){
    const raw = (el && el.value || '').trim();
    if(raw === '') return {ok:true, value:null};
    if(!/^\d{1,3}$/.test(raw)) return {ok:false, value:null};
    const n = parseInt(raw, 10);
    if(!(n >= 0 && n <= 365)) return {ok:false, value:null};
    return {ok:true, value:n};
  }

  function openReminderModal(id){
    const editing = id ? (state.reminders || []).find(r => r.id === id) : null;
    if(id && !editing) return;
    const defEvent = remindPrefs().eventDays;
    const nowD = new Date();
    const nowHHMM = pad(nowD.getHours()) + ':' + pad(nowD.getMinutes());
    const initTime = editing ? (editing.time || '00:00') : nowHHMM;
    const {overlay, close} = openOverlay(
      '<div class="overlay"><div class="modal" style="max-width:446px">' +
        '<div class="modal-head"><h3>' + (editing ? '编辑事件提醒' : '新建事件提醒') + '</h3><button class="x-btn" data-close>×</button></div>' +
        '<div class="field"><label>要办的事</label>' +
          '<input id="rm-title" class="input" maxlength="30" autocomplete="off" placeholder="比如：交房租、还信用卡、取体检报告" value="' + esc(editing ? editing.title : '') + '">' +
          '<div class="hint" id="rm-title-hint">写一句要办的事</div></div>' +
        '<div class="field"><label>目标日期与时间</label>' +
          '<div class="dt-row">' +
            '<input id="rm-date" type="date" class="input" value="' + attrDate(editing ? editing.date : TODAY) + '">' +
            '<input id="rm-time" type="time" class="input time-input" step="60" value="' + esc(initTime) + '" title="点击选择时间（精确到时分）">' +
          '</div>' +
          '<div class="hint-line">时间精确到时分，点击时间框即可选择（默认当前时间）</div></div>' +
        '<div class="field"><label>提前几天提醒（可选）</label>' +
          '<div class="rem-days-input"><input id="rm-before" class="input" type="number" min="0" max="365" step="1" inputmode="numeric" placeholder="留空用默认（提前 ' + defEvent + ' 天）" value="' + (editing && typeof editing.remindBeforeDays === 'number' ? editing.remindBeforeDays : '') + '"><span class="keep-unit">天</span></div>' +
          '<div class="hint" id="rm-before-hint">提前天数需为 0–365 的整数</div></div>' +
        '<div class="field"><label>备注（可选）</label>' +
          '<input id="rm-note" class="input" maxlength="30" autocomplete="off" placeholder="写点补充…" value="' + esc(editing && editing.note ? editing.note : '') + '"></div>' +
        '<div class="m-date-note" id="rm-when"></div>' +
        '<div class="modal-foot"><button class="btn btn-soft" data-close>取消</button>' +
          '<button class="btn btn-primary" id="rm-save" disabled>' + (editing ? '保存' : '创建') + '</button></div>' +
      '</div></div>');
    const titleEl = overlay.querySelector('#rm-title');
    const dateEl = overlay.querySelector('#rm-date');
    const timeEl = overlay.querySelector('#rm-time');
    const beforeEl = overlay.querySelector('#rm-before');
    const noteEl = overlay.querySelector('#rm-note');
    const titleHint = overlay.querySelector('#rm-title-hint');
    const beforeHint = overlay.querySelector('#rm-before-hint');
    const whenEl = overlay.querySelector('#rm-when');
    const saveBtn = overlay.querySelector('#rm-save');
    function refresh(){
      const t = titleEl.value.trim();
      const d = /^\d{4}-\d{2}-\d{2}$/.test(dateEl.value);
      const rawT = timeEl.value.trim();
      const timeVal = rawT === '' ? '00:00' : R.normTime(rawT);
      const okT = !!timeVal;
      const b = parseBeforeDaysInput(beforeEl);
      titleHint.classList.toggle('show', titleEl.value !== '' && !t);
      beforeHint.classList.toggle('show', !b.ok);
      if(d && okT && b.ok){
        const bd = b.value === null ? defEvent : b.value;
        const start = R.addDays(dateEl.value, -bd);
        whenEl.textContent = '提醒开始：' + md(start) + ' ' + timeVal + '（提前 ' + bd + ' 天）';
      } else {
        whenEl.textContent = '';
      }
      saveBtn.disabled = !(t && d && okT && b.ok);
    }
    titleEl.addEventListener('input', refresh);
    dateEl.addEventListener('change', refresh);
    timeEl.addEventListener('input', refresh);
    timeEl.addEventListener('change', refresh);
    beforeEl.addEventListener('input', refresh);
    refresh();
    titleEl.focus();
    function doSave(){
      if(saveBtn.disabled) return;
      const ts = nowTs();
      const title = titleEl.value.trim().slice(0, 30);
      const date = dateEl.value;
      const rawT = timeEl.value.trim();
      const timeVal = rawT === '' ? '00:00' : R.normTime(rawT);
      const b = parseBeforeDaysInput(beforeEl);
      if(!title || !/^\d{4}-\d{2}-\d{2}$/.test(date) || !timeVal || !b.ok) return;
      const note = noteEl.value.trim().slice(0, 30);
      if(editing){
        const prevBefore = (typeof editing.remindBeforeDays === 'number') ? editing.remindBeforeDays : null;
        const prevTime = editing.time || '00:00';
        const changed = editing.date !== date || prevTime !== timeVal || prevBefore !== b.value;
        editing.title = title;
        editing.date = date;
        editing.time = timeVal;
        editing.note = note;
        if(b.value === null) delete editing.remindBeforeDays; else editing.remindBeforeDays = b.value;
        if(changed) delete editing.lastNotifiedDate;
        editing.updatedAt = ts;
      } else {
        if(!Array.isArray(state.reminders)) state.reminders = [];
        const r = {id: genId(), title, date, time: timeVal, note, done: false, repeat: 'none', createdAt: ts, updatedAt: ts};
        if(b.value !== null) r.remindBeforeDays = b.value;
        state.reminders.push(r);
      }
      persist(); close(); render();
      toast(editing ? '已保存提醒' : '已创建提醒');
    }
    saveBtn.addEventListener('click', doSave);
    keyHandler = e => {
      if(e.key === 'Escape') close();
      if(e.key === 'Enter' && !(e.target && e.target.closest && e.target.closest('#datepicker'))){ e.preventDefault(); if(!saveBtn.disabled) doSave(); }
    };
  }

  function openBillModal(id){
    const editing = id ? (state.recurring || []).find(r => r.id === id) : null;
    if(id && !editing) return;
    const defBill = remindPrefs().billDays;
    const kind = editing ? (editing.kind || 'expense') : 'expense';
    let categoryId = editing ? editing.categoryId : '';
    if(!categoryId || !catById(categoryId)){
      const first = state.categories.find(c => c.kind === kind && !c.hidden);
      categoryId = first ? first.id : '';
    }
    const tp = TODAY.split('-').map(Number);
    let cycle = (editing && editing.cycle === 'yearly') ? 'yearly' : 'monthly';
    let day = (editing && typeof editing.day === 'number') ? editing.day
      : (editing && editing.nextDate ? Number(editing.nextDate.slice(8, 10)) : tp[2]);
    let month = (editing && typeof editing.month === 'number') ? editing.month
      : (editing && editing.nextDate ? Number(editing.nextDate.slice(5, 7)) : tp[1]);
    let enabled = editing ? !!editing.enabled : true;

    const dayOpts = sel => Array.from({length:31}, (_, i) => i + 1)
      .map(d => '<option value="' + d + '"' + (d === sel ? ' selected' : '') + '>' + d + '</option>').join('');
    const monthOpts = Array.from({length:12}, (_, i) => i + 1)
      .map(m => '<option value="' + m + '"' + (m === month ? ' selected' : '') + '>' + m + '</option>').join('');

    const {overlay, close} = openOverlay(
      '<div class="overlay"><div class="modal" style="max-width:446px">' +
        '<div class="modal-head"><h3>' + (editing ? '编辑周期账单' : '新建周期账单') + '</h3><button class="x-btn" data-close>×</button></div>' +
        '<div class="field"><label>账单名称</label>' +
          '<input id="rb-name" class="input" maxlength="16" autocomplete="off" placeholder="比如：物业费、视频会员、房租" value="' + esc(editing ? editing.name : '') + '">' +
          '<div class="hint" id="rb-name-hint">请填写账单名称</div></div>' +
        '<div class="amount-row"><span class="yen">¥</span><input id="rb-amount" class="amount-input" inputmode="decimal" autocomplete="off" placeholder="0.00" value="' + (editing ? esc(editing.amount) : '') + '"></div>' +
        '<div class="field"><label>分类</label><div class="chips" id="rb-cats"></div>' +
          '<div class="hint" id="rb-cat-hint">请选择分类</div></div>' +
        '<div class="field"><label>付费周期</label>' +
          '<div class="seg seg-lg" id="rb-cycle">' +
            ['monthly','yearly'].map(c => '<button type="button" data-cycle="' + c + '"' + (c === cycle ? ' class="active"' : '') + '>' + R.cycleLabel(c) + '</button>').join('') +
          '</div></div>' +
        '<div class="field"><label>付费日期</label>' +
          '<div class="freq-row" id="rb-freq-row">' +
            '<span id="rb-freq-monthly"' + (cycle === 'monthly' ? '' : ' style="display:none"') + '>每月 <select id="rb-day-m" class="freq-sel">' + dayOpts(day) + '</select> 号付费</span>' +
            '<span id="rb-freq-yearly"' + (cycle === 'yearly' ? '' : ' style="display:none"') + '>每年 <select id="rb-month" class="freq-sel">' + monthOpts + '</select> 月 <select id="rb-day-y" class="freq-sel">' + dayOpts(day) + '</select> 号付费</span>' +
          '</div>' +
          '<div class="hint-line">提前天数在开启「设置 → 提醒 → 周期账单提醒」后生效；续费后在「今天」页使用「周期记」记录</div>' +
          '<div class="m-date-note" id="rb-next-note"></div></div>' +
        '<div class="field"><label>提前几天提醒（可选）</label>' +
          '<div class="rem-days-input"><input id="rb-before" class="input" type="number" min="0" max="365" step="1" inputmode="numeric" placeholder="留空用默认（提前 ' + defBill + ' 天）" value="' + (editing && typeof editing.remindBeforeDays === 'number' ? editing.remindBeforeDays : '') + '"><span class="keep-unit">天</span></div>' +
          '<div class="hint" id="rb-before-hint">提前天数需为 0–365 的整数</div></div>' +
        '<div class="field' + (editing ? '' : '" style="margin-bottom:0') + '"><label>备注（可选）</label>' +
          '<input id="rb-note" class="input" maxlength="30" autocomplete="off" placeholder="写点补充…" value="' + esc(editing && editing.note ? editing.note : '') + '"></div>' +
        (editing
          ? '<div class="field" style="margin-bottom:0"><label>账单状态</label>' +
              '<div class="seg seg-lg" id="rb-enabled">' +
                '<button type="button" data-on="1"' + (enabled ? ' class="active"' : '') + '>启用</button>' +
                '<button type="button" data-on="0"' + (!enabled ? ' class="active"' : '') + '>停用</button>' +
              '</div>' +
              '<div class="rem-empty-tip" style="margin-top:6px">此项控制周期账单本身是否启用：停用后不计入折合每月，也无法周期记；到期提醒请在「设置 → 提醒」中统一开启或关闭。</div></div>'
          : '') +
        '<div class="modal-foot"><button class="btn btn-soft" data-close>取消</button>' +
          '<button class="btn btn-primary" id="rb-save" disabled>' + (editing ? '保存' : '创建') + '</button></div>' +
      '</div></div>');
    const nameEl = overlay.querySelector('#rb-name');
    const nameHint = overlay.querySelector('#rb-name-hint');
    const amountEl = overlay.querySelector('#rb-amount');
    const catsEl = overlay.querySelector('#rb-cats');
    const catHint = overlay.querySelector('#rb-cat-hint');
    const cycleEl = overlay.querySelector('#rb-cycle');
    const wrapM = overlay.querySelector('#rb-freq-monthly');
    const wrapY = overlay.querySelector('#rb-freq-yearly');
    const daySelM = overlay.querySelector('#rb-day-m');
    const daySelY = overlay.querySelector('#rb-day-y');
    const monthSel = overlay.querySelector('#rb-month');
    const nextNote = overlay.querySelector('#rb-next-note');
    const beforeEl = overlay.querySelector('#rb-before');
    const beforeHint = overlay.querySelector('#rb-before-hint');
    const noteEl = overlay.querySelector('#rb-note');
    const enabledEl = overlay.querySelector('#rb-enabled');
    const saveBtn = overlay.querySelector('#rb-save');

    function drawCats(){
      const cats = state.categories.filter(c => c.kind === kind && (!c.hidden || c.id === categoryId));
      catsEl.innerHTML = cats.map(c => '<button type="button" class="cat-chip' + (c.id === categoryId ? ' active' : '') + '" data-cat="' + esc(c.id) + '">' + esc(c.name) + '</button>').join('');
    }
    function scheduleChanged(){
      if(!editing) return true;
      if(editing.cycle !== cycle) return true;
      if(Number(editing.day) !== day) return true;
      if(cycle === 'yearly' && Number(editing.month) !== month) return true;
      return false;
    }
    function computedNext(){
      if(editing && !scheduleChanged()) return editing.nextDate;
      return R.nextBillDate({cycle, month, day}, TODAY);
    }
    function refresh(){
      const n = nameEl.value.trim();
      const amt = amountEl.value.trim();
      const amtOk = /^\d+(\.\d{1,2})?$/.test(amt) && parseFloat(amt) > 0 && parseFloat(amt) <= 1e9;
      const okSched = day >= 1 && day <= 31 && (cycle !== 'yearly' || (month >= 1 && month <= 12));
      const b = parseBeforeDaysInput(beforeEl);
      nameHint.classList.toggle('show', nameEl.value !== '' && !n);
      catHint.classList.toggle('show', !!n && !categoryId);
      beforeHint.classList.toggle('show', !b.ok);
      if(nextNote){
        if(!okSched){
          nextNote.textContent = '';
        } else {
          const nd = computedNext();
          const st = R.statusOf(nd, TODAY);
          const bd = b.ok ? (b.value === null ? defBill : b.value) : defBill;
          nextNote.textContent = '下次付费：' + md(nd) + ' ' + wk(nd) + '（' + st.text + '）· 提前 ' + bd + ' 天提醒' +
            (editing && scheduleChanged() ? '；改排期后会重新计算下次付费日' : '');
        }
      }
      saveBtn.disabled = !(n && amtOk && categoryId && okSched && b.ok);
    }
    catsEl.addEventListener('click', e => {
      const b = e.target.closest('[data-cat]');
      if(!b) return;
      categoryId = b.dataset.cat;
      catsEl.querySelectorAll('.cat-chip').forEach(c => c.classList.toggle('active', c.dataset.cat === categoryId));
      refresh();
    });
    cycleEl.addEventListener('click', e => {
      const b = e.target.closest('button[data-cycle]');
      if(!b) return;
      cycle = b.dataset.cycle;
      cycleEl.querySelectorAll('button').forEach(x => x.classList.toggle('active', x.dataset.cycle === cycle));
      wrapM.style.display = cycle === 'monthly' ? '' : 'none';
      wrapY.style.display = cycle === 'yearly' ? '' : 'none';
      refresh();
    });
    [daySelM, daySelY].forEach(sel => {
      if(!sel) return;
      sel.addEventListener('change', () => {
        day = Number(sel.value);
        if(daySelM) daySelM.value = String(day);
        if(daySelY) daySelY.value = String(day);
        refresh();
      });
    });
    if(monthSel){
      monthSel.addEventListener('change', () => { month = Number(monthSel.value); refresh(); });
    }
    if(enabledEl){
      enabledEl.addEventListener('click', e => {
        const b = e.target.closest('button[data-on]');
        if(!b) return;
        enabled = b.dataset.on === '1';
        enabledEl.querySelectorAll('button').forEach(x => x.classList.toggle('active', (x.dataset.on === '1') === enabled));
      });
    }
    amountEl.addEventListener('input', () => {
      const v = amountEl.value;
      if(/[^\d.]/.test(v) || (v.match(/\./g) || []).length > 1){
        amountEl.value = v.replace(/[^\d.]/g, '').replace(/^(\d*\.\d*).*$/, '$1');
      }
      refresh();
    });
    nameEl.addEventListener('input', refresh);
    beforeEl.addEventListener('input', refresh);
    drawCats(); refresh();
    nameEl.focus();

    function doSave(){
      if(saveBtn.disabled) return;
      const n = nameEl.value.trim().slice(0, 16);
      const amt = Math.round(parseFloat(amountEl.value) * 100) / 100;
      const b = parseBeforeDaysInput(beforeEl);
      if(!n || !categoryId || !(day >= 1 && day <= 31) || (cycle === 'yearly' && !(month >= 1 && month <= 12)) || !b.ok) return;
      const nextDate = computedNext();
      const note = noteEl.value.trim().slice(0, 30);
      const ts = nowTs();
      if(editing){
        const prevNext = editing.nextDate;
        const prevBefore = (typeof editing.remindBeforeDays === 'number') ? editing.remindBeforeDays : null;
        const prevEnabled = !!editing.enabled;
        const schedChanged = scheduleChanged();
        Object.assign(editing, {name: n, amount: amt, categoryId, cycle, day, nextDate, note, enabled, updatedAt: ts});
        if(cycle === 'yearly') editing.month = month; else delete editing.month;
        if(b.value === null) delete editing.remindBeforeDays; else editing.remindBeforeDays = b.value;
        if(prevNext !== nextDate || prevBefore !== b.value || schedChanged || (!prevEnabled && enabled)) delete editing.lastNotifiedDate;
      } else {
        if(!Array.isArray(state.recurring)) state.recurring = [];
        const r = {id: genId(), name: n, kind: 'expense', amount: amt, categoryId, cycle, day, nextDate, note, enabled: true, createdAt: ts, updatedAt: ts};
        if(cycle === 'yearly') r.month = month;
        if(b.value !== null) r.remindBeforeDays = b.value;
        state.recurring.push(r);
      }
      persist(); close(); render();
      toast(editing ? '已保存周期账单' : '已创建周期账单，下次 ' + md(nextDate) + ' 付费');
    }
    saveBtn.addEventListener('click', doSave);
    keyHandler = e => {
      if(e.key === 'Escape') close();
      if(e.key === 'Enter' && !(e.target && e.target.closest && e.target.closest('#datepicker'))){ e.preventDefault(); if(!saveBtn.disabled) doSave(); }
    };
  }

  function openCycleRecordPicker(){
    const all = state.recurring || [];
    const bills = all.filter(r => r && r.enabled).sort((a, b) =>
      String(a.nextDate).localeCompare(String(b.nextDate)) ||
      String(a.name).localeCompare(String(b.name), 'zh-CN'));
    if(!bills.length){
      const hasAny = all.length > 0;
      const {overlay, close} = openOverlay(
        '<div class="overlay"><div class="modal" style="max-width:400px">' +
          '<div class="modal-head"><h3>周期记</h3><button class="x-btn" data-close>×</button></div>' +
          '<p class="dialog-text">' + (hasAny
            ? '所有周期账单均已停用，请先在「周期账单」中启用后再进行记录。'
            : '暂无周期账单。请先在「周期账单」中定义按月或按年的固定支出，续费时可在此记录。') + '</p>' +
          '<div class="modal-foot"><button class="btn btn-soft" data-close>取消</button>' +
            '<button class="btn btn-primary" id="cy-go">' + (hasAny ? '去启用' : '去新建') + '</button></div>' +
        '</div></div>');
      const go = overlay.querySelector('#cy-go');
      if(go) go.addEventListener('click', () => {
        close();
        ui.page = 'bills';
        ui.bills.tab = 'recurring';
        render();
        if(!hasAny) openBillModal(null);
      });
      return;
    }
    const {overlay, close} = openOverlay(
      '<div class="overlay"><div class="modal" style="max-width:430px">' +
        '<div class="modal-head"><h3>周期记 · 选择账单</h3><button class="x-btn" data-close>×</button></div>' +
        '<div class="pick-list">' + bills.map(r => {
          const st = R.statusOf(r.nextDate, TODAY);
          return '<button type="button" class="pick-row" data-id="' + esc(r.id) + '">' +
            '<span class="pick-dot"></span>' +
            '<span class="pick-main"><span class="pick-title">' + esc(r.name) + '</span>' +
              '<span class="pick-sub">' + esc(R.billScheduleLabel(r)) + ' · 下次付费 ' + md(r.nextDate) + ' ' + wk(r.nextDate) + ' · ' + money(r.amount) + '</span></span>' +
            '<span class="rem-status ' + st.tone + '">' + st.text + '</span>' +
          '</button>';
        }).join('') + '</div>' +
        '<div class="m-date-note">选择后会带出账单的金额、分类，确认后记为今天续费，并把下次付费日顺延一个周期。</div>' +
        '<div class="modal-foot"><button class="btn btn-soft" data-close>取消</button></div>' +
      '</div></div>');
    overlay.addEventListener('click', e => {
      const p = e.target.closest('.pick-row');
      if(!p) return;
      const id = p.dataset.id;
      close();
      openCycleRecordModal(id);
    });
  }

  function openCycleRecordModal(billId){
    const bill = (state.recurring || []).find(r => r.id === billId);
    if(!bill) return;
    if(!bill.enabled){ toast('「' + bill.name + '」已停用，请先在「周期账单」中启用'); return; }
    let ledger = activeLedger();
    if(!ledger){
      const any = ledgerAny();
      if(any && !isDeleted(any) && !any.active){
        any.active = true;
        any.updatedAt = nowTs();
        ledger = any;
        persist();
      }
    }
    if(!ledger){
      infoDialog('记录周期账前需先创建账单，请先在「今天」页添加账单。');
      return;
    }
    const kind = bill.kind === 'income' ? 'income' : 'expense';
    let categoryId = (bill.categoryId && catById(bill.categoryId) && catById(bill.categoryId).kind === kind) ? bill.categoryId : '';
    if(!categoryId){
      const first = state.categories.find(c => c.kind === kind && !c.hidden);
      categoryId = first ? first.id : '';
    }
    const dupLogs = cycleLogsOf(bill, TODAY);
    const dup = dupLogs.length > 0;
    const lastDup = dupLogs.reduce((a, l) => (l.date || '') > a ? l.date : a, '');
    const dueStatus = R.statusOf(bill.nextDate, TODAY);
    const nextAfter = R.nextBillDateAfterPay(bill, TODAY);
    const periodWord = bill.cycle === 'yearly' ? '今年' : '本月';

    const {overlay, close} = openOverlay(
      '<div class="overlay"><div class="modal" style="max-width:446px">' +
        '<div class="modal-head"><h3>周期记 · ' + esc(bill.name) + '</h3><button class="x-btn" data-close>×</button></div>' +
        '<div class="bill-pay-info">' +
          '<div><span>付费周期</span><b>' + esc(R.billScheduleLabel(bill)) + '</b></div>' +
          '<div><span>本次应付日</span><b>' + md(bill.nextDate) + ' ' + wk(bill.nextDate) + ' · ' + dueStatus.text + '</b></div>' +
          '<div><span>续费后下次</span><b>' + md(nextAfter) + ' ' + wk(nextAfter) + '</b></div>' +
        '</div>' +
        (dup ? '<div class="dup-warn" id="cy-warn">' + periodWord + '已经记过 ' + dupLogs.length + ' 笔续费' +
          (lastDup ? '（最近 ' + md(lastDup) + '）' : '') + '。理论上每个周期只需续费一次；如确实要多次记录，保存时还会再确认一次。</div>' : '') +
        '<div class="amount-row"><span class="yen">¥</span><input id="cy-amount" class="amount-input" inputmode="decimal" autocomplete="off" placeholder="0.00" value="' + esc(bill.amount) + '"></div>' +
        '<div class="field"><label>分类</label><div class="chips" id="cy-cats"></div>' +
          '<div class="hint" id="cy-cat-hint">请选择分类</div></div>' +
        '<div class="field"><label>备注（可选）</label><input id="cy-note" class="input" maxlength="30" autocomplete="off" placeholder="写点补充…" value="' + esc(bill.name) + '"></div>' +
        '<div class="m-date-note">续费日期：今天 ' + md(TODAY) + ' ' + wk(TODAY) + '；保存后记为今天续费，下次付费日顺延到 ' + md(nextAfter) + ' ' + wk(nextAfter) + '，本期不再提醒。删除这条续费记录后，下次付费日将恢复为本次应付日。</div>' +
        '<div class="modal-foot"><button class="btn btn-soft" data-close>取消</button>' +
          '<button class="btn btn-primary" id="cy-save" disabled>' + '保存' + '</button></div>' +
      '</div></div>');

    const amountEl = overlay.querySelector('#cy-amount');
    const catsEl = overlay.querySelector('#cy-cats');
    const catHint = overlay.querySelector('#cy-cat-hint');
    const noteEl = overlay.querySelector('#cy-note');
    const warnEl = overlay.querySelector('#cy-warn');
    const saveBtn = overlay.querySelector('#cy-save');
    let armed = false;

    function drawCats(){
      const cats = state.categories.filter(c => c.kind === kind && (!c.hidden || c.id === categoryId));
      catsEl.innerHTML = cats.map(c => '<button type="button" class="cat-chip' + (c.id === categoryId ? ' active' : '') + '" data-cat="' + esc(c.id) + '">' + esc(c.name) + '</button>').join('');
    }
    const validAmount = () => /^\d+(\.\d{1,2})?$/.test(amountEl.value.trim()) && parseFloat(amountEl.value) > 0 && parseFloat(amountEl.value) <= 1e9;
    function refresh(){
      const okAmt = validAmount();
      saveBtn.disabled = !(okAmt && !!categoryId);
      catHint.classList.toggle('show', okAmt && !categoryId);
    }
    catsEl.addEventListener('click', e => {
      const b = e.target.closest('[data-cat]');
      if(!b) return;
      categoryId = b.dataset.cat;
      catsEl.querySelectorAll('.cat-chip').forEach(c => c.classList.toggle('active', c.dataset.cat === categoryId));
      refresh();
    });
    amountEl.addEventListener('input', () => {
      const v = amountEl.value;
      if(/[^\d.]/.test(v) || (v.match(/\./g) || []).length > 1){
        amountEl.value = v.replace(/[^\d.]/g, '').replace(/^(\d*\.\d*).*$/, '$1');
      }
      refresh();
    });
    drawCats(); refresh();
    amountEl.focus();

    function doSave(){
      if(saveBtn.disabled) return;
      if(dup && !armed){
        armed = true;
        if(warnEl){
          warnEl.classList.add('armed');
          warnEl.textContent = periodWord + '已续费过，再记一笔会记为重复续费，并把下次付费日再顺延到 ' + md(nextAfter) + ' ' + wk(nextAfter) + '。确定要继续记录吗？';
          try { warnEl.scrollIntoView({block: 'nearest'}); } catch(_){}
        }
        saveBtn.textContent = '确认继续记录';
        return;
      }
      const amt = Math.round(parseFloat(amountEl.value) * 100) / 100;
      const note = noteEl.value.trim().slice(0, 30);
      const ts = nowTs();
      state.logs.push({id: genId(), itemId: ledger.id, date: TODAY, kind, categoryId, amount: amt, note, recurringId: bill.id, recurringDue: bill.nextDate, createdAt: ts, updatedAt: ts});
      bill.nextDate = nextAfter;
      delete bill.lastNotifiedDate;
      bill.updatedAt = ts;
      persist(); close(); render();
      toast('已记录「' + bill.name + '」续费，下次 ' + md(nextAfter));
    }
    saveBtn.addEventListener('click', doSave);
    keyHandler = e => {
      if(e.key === 'Escape') close();
      if(e.key === 'Enter' && !(e.target && e.target.closest && e.target.closest('#datepicker'))){ e.preventDefault(); if(!saveBtn.disabled) doSave(); }
    };
  }

  function completeReminder(id){
    const r = (state.reminders || []).find(x => x.id === id);
    if(!r || r.done) return;
    const ts = nowTs();
    r.done = true;
    r.doneAt = ts;
    r.updatedAt = ts;
    persist(); render();
    toast('已完成「' + r.title + '」');
  }

  function undoTodoReminder(id){
    const r = (state.reminders || []).find(x => x.id === id);
    if(!r || !r.done) return;
    r.done = false;
    delete r.doneAt;
    r.updatedAt = nowTs();
    persist(); render();
    toast('已恢复「' + r.title + '」到待办');
  }

  function snoozeReminder(id){
    const r = (state.reminders || []).find(x => x.id === id);
    if(!r || r.done) return;
    r.date = R.addDays(TODAY, 1);
    r.lastNotifiedDate = TODAY;
    r.updatedAt = nowTs();
    persist(); render();
    toast('已顺延「' + r.title + '」到明天');
  }

  function askDeleteReminder(id){
    const r = (state.reminders || []).find(x => x.id === id);
    if(!r) return;
    confirmDialog({
      title: '删除提醒「' + esc(r.title) + '」？',
      text: r.done ? '删除后不可恢复，不影响其他数据和记录。' : '删除后不可恢复，也不会再提醒；不影响其他数据和记录。',
      okText: '删除',
      onOk: () => {
        state.reminders = (state.reminders || []).filter(x => x.id !== id);
        persist(); render(); toast('已删除提醒');
      }
    });
  }

  function clearDoneReminders(){
    const done = (state.reminders || []).filter(r => r && r.done);
    if(!done.length) return;
    confirmDialog({
      title: '清除已完成的提醒？',
      text: '将永久删除 ' + done.length + ' 条已完成的事件提醒，无法恢复；不影响待办中的提醒和其他数据。',
      okText: '清除',
      onOk: () => {
        state.reminders = (state.reminders || []).filter(r => !(r && r.done));
        persist(); render(); toast('已清除 ' + done.length + ' 条已完成提醒');
      }
    });
  }

  function toggleBill(id){
    const r = (state.recurring || []).find(x => x.id === id);
    if(!r) return;
    r.enabled = !r.enabled;
    r.updatedAt = nowTs();
    if(r.enabled) delete r.lastNotifiedDate;
    persist(); render();
    toast(r.enabled ? '已启用「' + r.name + '」' : '已停用「' + r.name + '」');
  }

  function askDeleteBill(id){
    const r = (state.recurring || []).find(x => x.id === id);
    if(!r) return;
    confirmDialog({
      title: '删除周期账单「' + esc(r.name) + '」？',
      text: '删除后不再提醒；已经记过的真实流水不受影响。',
      okText: '删除',
      onOk: () => {
        state.recurring = (state.recurring || []).filter(x => x.id !== id);
        persist(); render(); toast('已删除周期账单');
      }
    });
  }

  function dailyRecord(itemId){
    const it = itemById(itemId);
    if(!it || isDeleted(it) || it.type === 'money') return;
    ui.page = 'today';
    ui.viewDate = TODAY;
    render();
    if(it.type === 'check'){
      if(!checkLog(itemId, TODAY)) toggleCheck(itemId);
      const el = mainEl.querySelector('[data-key="' + itemId + '|' + TODAY + '"]');
      if(el) el.scrollIntoView({block:'center', behavior:'smooth'});
      updateNavBadge();
    } else {
      openNumberModal(itemId);
    }
  }

  /* ---------- 每日刷新 + 自绘桌面气泡触发 ---------- */
  let lastNearSig = '';
  let popupCheckBusy = false;
  function nearSignature(){
    if(!state) return '';
    const prefs = remindPrefs();
    const nm = nowMinutes();
    const near = R.collectNearby(state, prefs, TODAY, nm, Date.now()).map(x =>
      x.kind + ':' + x.id + ':' + (x.kind === 'daily' ? x.time : (x.time || '') + ':' + x.status.days + ':' + x.status.text)).join('|');
    const daily = R.dailyItems(state).map(it => it.id + (R.hasLogOn(state, it.id, TODAY) ? ':1' : ':0')).join(',');
    return near + '#' + daily;
  }
  function reminderTick(){
    if(!state || !ui) return;
    refreshToday();
    if(!state || !ui) return;
    const sig = nearSignature();
    if(sig !== lastNearSig){
      lastNearSig = sig;
      if(ui.page === 'today') renderToday();
      else if(ui.page === 'reminders') renderReminders();
      updateNavBadge();
    }
    checkReminderPopup();
  }
  function markPopupNotified(due){
    const ts = nowTs();
    due.forEach(d => {
      if(d.kind === 'event'){
        const r = (state.reminders || []).find(x => x.id === d.id);
        if(r){ r.lastNotifiedDate = TODAY; r.updatedAt = ts; }
      } else if(d.kind === 'bill'){
        const r = (state.recurring || []).find(x => x.id === d.id);
        if(r){ r.lastNotifiedDate = TODAY; r.updatedAt = ts; }
      } else if(d.kind === 'daily'){
        const it = itemById(d.id);
        if(it){ it.remindLastDate = TODAY; it.updatedAt = ts; }
      }
    });
    persist();
  }
  function checkReminderPopup(){
    if(!state || !ui || !api || typeof api.showReminderPopup !== 'function' || popupCheckBusy) return;
    const prefs = remindPrefs();
    if(prefs.popupDisabled) return;
    const due = R.collectPopupDue(state, prefs, TODAY, nowMinutes(), Date.now());
    if(!due.length) return;
    const body = R.buildPopupBody(due);
    if(!body) return;
    popupCheckBusy = true;
    Promise.resolve()
      .then(() => api.showReminderPopup({title: 'BoLog 提醒', body}))
      .then(res => { if(res && res.shown) markPopupNotified(due); })
      .catch(() => {})
      .then(() => { popupCheckBusy = false; });
  }
  window.__bologOpenReminders = function(){
    if(!state || !ui) return;
    const root = document.getElementById('overlay-root');
    if(root && root.children.length){ root.innerHTML = ''; keyHandler = null; }
    ui.page = 'reminders';
    render();
  };

  /* ================= 我的事项 ================= */
  function renderItems(){
    const items = liveItems().slice().sort(itemCmp);
    const deleted = state.items.filter(i => isDeleted(i) && deleteRemainDays(i) > 0).sort((a,b) => b.deletedAt - a.deletedAt);
    let body;
    if(items.length === 0){
      body = '<div class="empty-card">' + SPROUT + '<div>暂无事项，请点击「新建事项」创建</div>' +
        '<button class="btn btn-primary" data-action="new-item">＋ 新建事项</button></div>';
    } else {
      body = '<div class="list-card">' +
        '<div class="ir-head"><div>名称</div><div>类型</div><div>单位</div><div>状态</div><div style="text-align:right">操作</div></div>' +
        items.map((it, idx) =>
          '<div class="item-row' + (it.active ? '' : ' inactive') + '">' +
            '<div class="ir-name">' + esc(itemLabel(it)) + '</div>' +
            '<div><span class="type-tag ' + typeColor(it.type) + '">' + TYPES[it.type].label + '</span></div>' +
            '<div class="ir-unit">' + (it.type === 'number' && it.unit ? esc(it.unit) : '—') + '</div>' +
            '<div class="ir-status' + (it.active ? '' : ' off') + '"><span class="status-dot"></span>' + (it.active ? '启用中' : '已停用') + '</div>' +
            '<div class="ir-actions">' +
              '<button class="mini-btn reorder-btn" data-action="move-item-up" data-id="' + it.id + '" title="上移"' + (idx === 0 ? ' disabled' : '') + '>↑</button>' +
              '<button class="mini-btn reorder-btn" data-action="move-item-down" data-id="' + it.id + '" title="下移"' + (idx === items.length - 1 ? ' disabled' : '') + '>↓</button>' +
              (it.type === 'money' ? '' : '<button class="mini-btn" data-action="edit-item" data-id="' + it.id + '">编辑</button>') +
              '<button class="mini-btn" data-action="toggle-item" data-id="' + it.id + '">' + (it.active ? '停用' : '启用') + '</button>' +
              '<button class="mini-btn danger" data-action="delete-item" data-id="' + it.id + '">删除</button>' +
            '</div>' +
          '</div>').join('') +
      '</div>';
    }
    const trash = deleted.length
      ? '<section class="trash-section">' +
          '<div class="section-head"><h2>最近删除</h2><span class="trash-sub">30 天内可恢复，过期自动彻底清除</span></div>' +
          '<div class="list-card">' +
            deleted.map(it =>
              '<div class="trash-row">' +
                '<div class="trash-name">' + esc(itemLabel(it)) + '</div>' +
                '<div><span class="type-tag ' + typeColor(it.type) + '">' + TYPES[it.type].label + '</span></div>' +
                '<div class="trash-days">还剩 ' + deleteRemainDays(it) + ' 天</div>' +
                '<div class="trash-actions">' +
                  '<button class="btn btn-soft btn-sm" data-action="restore-item" data-id="' + it.id + '">恢复</button>' +
                  '<button class="mini-btn danger trash-purge" data-action="purge-item" data-id="' + it.id + '">彻底删除</button>' +
                '</div>' +
              '</div>').join('') +
          '</div>' +
        '</section>'
      : '';
    mainEl.innerHTML =
      '<div class="page">' +
        '<header class="topbar">' +
          '<div><h1>我的事项</h1><p class="sub">你关心的那些事，都在这里</p></div>' +
          '<button class="btn btn-primary" data-action="new-item">＋ 新建事项</button>' +
        '</header>' + body + trash +
      '</div>';
  }

  /* ================= 设置 ================= */
  function fmtDateTime(ms){
    const d = new Date(ms);
    if(isNaN(d.getTime())) return '—';
    return (d.getMonth() + 1) + '月' + d.getDate() + '日 ' + pad(d.getHours()) + ':' + pad(d.getMinutes());
  }

  async function savePrefsPatch(patch, okMsg){
    let res = null;
    try { res = await api.savePrefs(patch); }
    catch(e){ res = {ok:false, error:String(e && e.message || e)}; }
    if(!res || !res.ok){
      infoDialog('保存设置失败：' + ((res && res.error) || '未知错误'));
      renderSettings();
      return false;
    }
    appPrefs = res;
    lastNearSig = '';
    updateNavBadge();
    renderSettings();
    if(window.__bologPushSyncSettings) window.__bologPushSyncSettings();
    if(okMsg) toast(okMsg);
    return true;
  }

  async function toggleAutoBackup(){
    const cur = !!(appPrefs && appPrefs.prefs && appPrefs.prefs.autoBackup && appPrefs.prefs.autoBackup.enabled);
    await savePrefsPatch({autoBackup:{enabled: !cur}}, !cur ? '已开启自动备份' : '已关闭自动备份');
  }

  function remDaysRowHtml(which, title, desc, cur){
    const quick = [0, 1, 3, 7];
    const chips = quick.map(d =>
      '<button class="chip chip-sm' + (cur === d ? ' active' : '') + '" data-action="set-remind-days" data-which="' + which + '" data-days="' + d + '">' +
        (d === 0 ? '当天' : d + ' 天') + '</button>').join('');
    return '<div class="set-row rem-set-row">' +
      '<div><div class="sr-t">' + title + '</div><div class="sr-d">' + desc + '<div class="rem-quick">' + chips + '</div></div></div>' +
      '<div class="keep-wrap"><input id="rem-' + which + '-days" class="input keep-input" type="number" min="0" max="365" step="1" value="' + cur + '"><span class="keep-unit">天</span></div>' +
    '</div>';
  }

  function remToggleRowHtml(kind, title, desc, on){
    return '<div class="set-row"><div><div class="sr-t">' + title + '</div><div class="sr-d">' + desc + '</div></div>' +
      '<div class="seg"><button class="' + (on ? 'active' : '') + '" data-action="toggle-remind-kind" data-kind="' + kind + '" data-on="1">开启</button>' +
      '<button class="' + (!on ? 'active' : '') + '" data-action="toggle-remind-kind" data-kind="' + kind + '" data-on="0">关闭</button></div></div>';
  }

  async function saveRemindDays(which, days){
    if(!(typeof days === 'number' && isFinite(days) && days >= 0 && days <= 365 && Math.floor(days) === days)){
      toast('提前天数需为 0–365 的整数');
      renderSettings();
      return;
    }
    const cur = remindPrefs();
    const key = which === 'bill' ? 'billDays' : 'eventDays';
    if(cur[key] === days){ renderSettings(); return; }
    const patch = {remind: which === 'bill' ? {billDays: days} : {eventDays: days}};
    await savePrefsPatch(patch, (which === 'bill' ? '账单' : '事件') + '默认提前 ' + (days === 0 ? '当天' : days + ' 天') + '已设置');
  }

  async function pickBackupDir(){
    let res = null;
    try { res = await api.pickBackupDir(); }
    catch(e){ res = {ok:false, error:String(e && e.message || e)}; }
    if(!res || !res.ok){ infoDialog('选择文件夹失败：' + ((res && res.error) || '未知错误')); return; }
    if(res.canceled || !res.dir) return;
    await savePrefsPatch({autoBackup:{dir: res.dir}}, '备份文件夹已更新');
  }

  async function backupNow(){
    let res = null;
    try { res = await api.backupNow(); }
    catch(e){ res = {ok:false, error:String(e && e.message || e)}; }
    if(!res || !res.ok){ infoDialog('备份失败：' + ((res && res.error) || '未知错误')); return; }
    try { const r = await api.getPrefs(); if(r && r.ok) appPrefs = r; } catch(e){ /* */ }
    renderSettings();
    const name = String(res.path || '').split(/[\\/]/).pop();
    toast(name ? '已备份：' + name : '已备份');
  }

  function renderSettings(){
    if(WEB){ renderSettingsWeb(); return; }
    const pr = appPrefs || {};
    const pref = pr.prefs || {};
    const ab = pref.autoBackup || {enabled:false, dir:'', keep:7, lastAt:0};
    const trayDisabled = !!pref.trayDisabled;
    const autoStart = !!pr.autoStart;
    const abDir = ab.dir || pr.defaultBackupDir || '';
    const abKeep = ab.keep || 7;
    const lastBackup = ab.lastAt ? fmtDateTime(ab.lastAt) : '尚未备份';
    const rp = remindPrefs();
    const u = authUser();
    const aboutDesc = loggedIn()
      ? '账号：' + esc(u.username || '') + ' · 已开启云同步，离线也能记录；云端明文存储，请保管好账号密码。'
      : '未登录 · 记录只保存在本机；登录后自动同步到云端（离线也能继续记）。账号与同步相关设置请点左下角头像。';

    mainEl.innerHTML =
      '<div class="page">' +
        '<header class="topbar"><div><h1>设置</h1><p class="sub">数据备份、提醒、桌面与关于</p></div>' +
          '<div class="topbar-actions">' + (loggedIn() ? '<button class="btn btn-soft btn-sm" data-action="open-profile">个人信息</button>' : '<button class="btn btn-soft btn-sm" data-action="open-login">登录 / 注册</button>') + '</div></header>' +
        '<div class="set-grid">' +
          '<section class="set-card">' +
            '<h3>数据</h3>' +
            '<div class="set-row"><div><div class="sr-t">导出备份</div><div class="sr-d">把当前空间的事项、记录、分类、日子、周期账单和提醒导出为 JSON 文件</div></div>' +
              '<button class="btn btn-soft btn-sm" data-action="export-backup">导出备份</button></div>' +
            '<div class="set-row"><div><div class="sr-t">导入恢复</div><div class="sr-d">从备份文件恢复，会先校验并确认再覆盖当前数据</div></div>' +
              '<button class="btn btn-soft btn-sm" data-action="import-backup">选择备份文件</button></div>' +
            '<div class="set-row"><div><div class="sr-t">数据位置</div><div class="sr-d" title="' + esc(appInfo ? appInfo.dataFile : '') + '">' + esc(appInfo ? appInfo.dataDir : '—') + '</div></div>' +
              '<button class="btn btn-soft btn-sm" data-action="open-data-dir">打开文件夹</button></div>' +
            '<div class="set-row"><div><div class="sr-t">重置数据</div><div class="sr-d">' + (loggedIn() ? '清空当前账号的全部记录（会同步清空云端）；可选同时清空事项、提醒、周期账单和分类' : '清空本机的全部记录；可选同时清空事项、提醒、周期账单和分类') + '</div></div>' +
              '<button class="btn btn-soft btn-sm danger" data-action="reset-data">重置数据</button></div>' +
          '</section>' +
          '<section class="set-card">' +
            '<h3>自动备份</h3>' +
            '<p class="desc">每天自动备份一次，退出时也会备份；备份文件与手动导出格式一致，可直接用「导入恢复」读回，只保留最近 N 份。</p>' +
            '<div class="set-row"><div><div class="sr-t">自动备份</div><div class="sr-d">上次备份：' + esc(lastBackup) + '</div></div>' +
              '<button class="btn btn-sm ' + (ab.enabled ? 'btn-primary' : 'btn-soft') + '" data-action="toggle-auto-backup">' + (ab.enabled ? '已开启' : '已关闭') + '</button></div>' +
            '<div class="set-row ab-dir-row"><div class="ab-dir-box"><div class="sr-t">备份文件夹</div>' +
              '<input id="ab-dir" class="input ab-input" autocomplete="off" value="' + esc(abDir) + '" placeholder="备份文件保存在哪里"></div>' +
              '<div class="ab-actions"><button class="btn btn-soft btn-sm" data-action="pick-backup-dir">选择文件夹</button>' +
              '<button class="btn btn-soft btn-sm" data-action="backup-now">立即备份</button></div></div>' +
            '<div class="set-row"><div><div class="sr-t">保留份数</div><div class="sr-d">只保留最近 N 份自动备份（1–50），更早的自动清理</div></div>' +
              '<div class="keep-wrap"><input id="ab-keep" class="input keep-input" type="number" min="1" max="50" step="1" value="' + abKeep + '"><span class="keep-unit">份</span></div></div>' +
          '</section>' +
          '<section class="set-card">' +
            '<h3>提醒</h3>' +
            '<p class="desc">可分别开启或关闭「事项提醒」与「周期账单提醒」，并设置默认提前天数；单条提醒可在新建或编辑时单独设置提前天数，修改后立即生效。</p>' +
            remToggleRowHtml('item', '事项提醒', '统一控制事件提醒与打卡、记数事项的每日提醒。关闭后到期不再提醒或推送系统通知，提醒角标隐藏；已创建的事件与提醒设置仍会保留。', rp.itemRemind) +
            remToggleRowHtml('bill', '周期账单提醒', '统一控制周期账单的到期提醒。关闭后到期不再提醒或推送系统通知；周期账单不受影响，可正常启用与周期记。', rp.billRemind) +
            remDaysRowHtml('bill', '账单提醒默认提前', '周期账单默认提前多少天进入提醒期', rp.billDays) +
            remDaysRowHtml('event', '事件提醒默认提前', '没有单独设提前天数的事件提醒用这个值', rp.eventDays) +
            '<div class="set-row"><div><div class="sr-t">桌面气泡提醒</div><div class="sr-d">主窗口缩到托盘时，新提醒会在桌面右下角弹出 BoLog 自绘气泡，不自动收起：点 × 关闭，点卡片打开 BoLog 查看全部。</div></div>' +
              '<div class="seg"><button class="' + (!rp.popupDisabled ? 'active' : '') + '" data-action="toggle-remind-popup" data-disable="0">开启</button>' +
                '<button class="' + (rp.popupDisabled ? 'active' : '') + '" data-action="toggle-remind-popup" data-disable="1">关闭</button></div></div>' +
            '<p class="rem-note">彻底退出（托盘右键「退出」）后没有后台进程，无法弹出提醒；让 BoLog 保持托盘常驻（关闭窗口不退出）才能收到桌面气泡。</p>' +
          '</section>' +
          '<section class="set-card">' +
            '<h3>桌面与启动</h3>' +
            '<div class="set-row"><div><div class="sr-t">关闭窗口时留在托盘</div><div class="sr-d">点右上角 × 不退出；在托盘图标右键菜单里选「退出 BoLog」才真正关闭并退出</div></div>' +
              '<div class="seg"><button class="' + (!trayDisabled ? 'active' : '') + '" data-action="toggle-tray" data-disable="0">开启</button>' +
                '<button class="' + (trayDisabled ? 'active' : '') + '" data-action="toggle-tray" data-disable="1">关闭</button></div></div>' +
            '<div class="set-row"><div><div class="sr-t">开机自启</div><div class="sr-d">登录 Windows 后自动打开 BoLog（当前用户启动项，不需要管理员）</div></div>' +
              '<div class="seg"><button class="' + (autoStart ? 'active' : '') + '" data-action="toggle-autostart" data-on="1">开启</button>' +
                '<button class="' + (!autoStart ? 'active' : '') + '" data-action="toggle-autostart" data-on="0">关闭</button></div></div>' +
          '</section>' +
          '<section class="set-card">' +
            '<h3>关于</h3>' +
            '<div class="about-line"><img class="about-logo" src="logo.png" alt="BoLog 图标"><b>BoLog</b><span>v' + esc(appVer()) + ' · 本地优先的每日日志</span></div>' +
            '<p class="desc" style="margin-top:6px">' + aboutDesc + '</p>' +
            updateRowHtml() +
          '</section>' +
        '</div>' +
      '</div>';
  }

  function renderSettingsWeb(){
    const rp = remindPrefs();
    const u = authUser();
    const aboutDesc = '账号：' + esc(u.username || '') + ' · 数据保存在云端，每次修改都会自动保存；同一账号可在手机与电脑端使用。';
    mainEl.innerHTML =
      '<div class="page">' +
        '<header class="topbar"><div><h1>设置</h1><p class="sub">数据备份、提醒与关于</p></div>' +
          '<div class="topbar-actions"><button class="btn btn-soft btn-sm" data-action="open-profile">个人信息</button></div></header>' +
        '<div class="set-grid">' +
          '<section class="set-card">' +
            '<h3>数据</h3>' +
            '<div class="set-row"><div><div class="sr-t">导出备份</div><div class="sr-d">把云端数据导出为 JSON 文件，保存到「文件」</div></div>' +
              '<button class="btn btn-soft btn-sm" data-action="export-backup">导出备份</button></div>' +
            '<div class="set-row"><div><div class="sr-t">导入恢复</div><div class="sr-d">从备份文件恢复，会先校验并确认再覆盖云端数据</div></div>' +
              '<button class="btn btn-soft btn-sm" data-action="import-backup">选择备份文件</button></div>' +
            '<div class="set-row"><div><div class="sr-t">重置数据</div><div class="sr-d">清空当前账号的全部记录（会同步清空云端）；可选同时清空事项、提醒、周期账单和分类</div></div>' +
              '<button class="btn btn-soft btn-sm danger" data-action="reset-data">重置数据</button></div>' +
          '</section>' +
          '<section class="set-card">' +
            '<h3>提醒</h3>' +
            '<p class="desc">可分别开启或关闭「事项提醒」与「周期账单提醒」，并设置默认提前天数；单条提醒可在新建或编辑时单独设置提前天数，修改后立即生效。</p>' +
            remToggleRowHtml('item', '事项提醒', '统一控制事件提醒与打卡、记数事项的每日提醒。关闭后到期不再提醒或推送系统通知，提醒角标隐藏；已创建的事件与提醒设置仍会保留。', rp.itemRemind) +
            remToggleRowHtml('bill', '周期账单提醒', '统一控制周期账单的到期提醒。关闭后到期不再提醒或推送系统通知；周期账单不受影响，可正常启用与周期记。', rp.billRemind) +
            remDaysRowHtml('bill', '账单提醒默认提前', '周期账单默认提前多少天进入提醒期', rp.billDays) +
            remDaysRowHtml('event', '事件提醒默认提前', '没有单独设提前天数的事件提醒用这个值', rp.eventDays) +
            '<p class="rem-note">开启下方「系统通知」后，应用关闭时到期提醒仍会通过系统通知送达；提示音与横幅样式遵循系统通知设置。</p>' +
          '</section>' +
          '<section class="set-card" id="push-card">' +
            '<h3>系统通知</h3>' +
            '<p class="desc">到期提醒通过系统通知送达（应用处于后台或关闭时接收；应用在前台时不显示通知横幅）。提示音与横幅样式遵循系统通知设置。</p>' +
            '<div class="set-row">' +
              '<div><div class="sr-t" id="push-state-title">检查中…</div><div class="sr-d" id="push-state-desc">正在检查通知状态</div></div>' +
              '<div id="push-actions" style="display:flex;gap:6px;flex-wrap:wrap"></div>' +
            '</div>' +
          '</section>' +
          '<section class="set-card">' +
            '<h3>声音</h3>' +
            '<div class="set-row">' +
              '<div><div class="sr-t">应用内音效</div><div class="sr-d">打卡、保存记录、记账时播放提示音（设备处于静音模式时不播放）</div></div>' +
              '<div style="display:flex;gap:6px;align-items:center;flex-wrap:wrap;justify-content:flex-end">' +
                '<button class="btn btn-soft btn-sm" data-sfx-test="1">试听</button>' +
                '<div class="seg" id="sfx-seg"><button data-sfx="1">开启</button><button data-sfx="0">关闭</button></div>' +
              '</div>' +
            '</div>' +
          '</section>' +
          '<section class="set-card">' +
            '<h3>关于</h3>' +
            '<div class="about-line"><img class="about-logo" src="logo.png" alt="BoLog 图标"><b>BoLog</b><span>v' + esc(appVer()) + ' · 手机网页版（临时版）</span></div>' +
            '<p class="desc" style="margin-top:6px">' + aboutDesc + '</p>' +
          '</section>' +
        '</div>' +
      '</div>';
    if(window.__bologPushRefresh) setTimeout(function(){ window.__bologPushRefresh(); }, 30);
    if(window.__bologSfxRefresh) setTimeout(function(){ window.__bologSfxRefresh(); }, 30);
  }

  function addCategory(kind){
    const input = mainEl.querySelector('.cat-input[data-kind="' + kind + '"]');
    if(!input) return;
    const raw = input.value.trim();
    if(!raw){ input.focus(); return; }
    if(raw.length > 6){ toast('分类名最多 6 个字'); return; }
    if(state.categories.some(c => c.kind === kind && c.name === raw)){ toast('这个分类已经有了'); return; }
    state.categories.push({id: genId(), name: raw, kind, hidden: false, builtin: false, createdAt: nowTs()});
    persist();
    ui._focusCat = kind;
    render();
    toast('已添加分类「' + raw + '」');
  }

  function toggleCategory(cid){
    const c = state.categories.find(x => x.id === cid);
    if(!c) return;
    if(!c.hidden){
      const visible = state.categories.filter(x => x.kind === c.kind && !x.hidden).length;
      if(visible <= 1){ toast('「' + (c.kind === 'expense' ? '支出' : '收入') + '」至少要保留一个可见分类'); return; }
    }
    c.hidden = !c.hidden;
    persist(); render();
    toast(c.hidden ? '已隐藏「' + c.name + '」' : '已恢复「' + c.name + '」');
  }

  /* ---------- backup ---------- */
  async function openDataDir(){
    let res = null;
    try { res = await api.openDataDir(); }
    catch(e){ res = {ok:false, error:String(e && e.message || e)}; }
    if(res && !res.ok) infoDialog('打开数据文件夹失败：' + (res.error || '未知错误'));
  }

  async function exportBackup(){
    let res = null;
    try { res = await api.exportBackup(JSON.parse(JSON.stringify(state))); }
    catch(e){ res = {ok:false, error:String(e && e.message || e)}; }
    if(!res || !res.ok){ infoDialog('导出失败：' + ((res && res.error) || '未知错误')); return; }
    if(res.canceled) return;
    toast('已导出备份');
  }

  async function importBackup(){
    let res = null;
    try { res = await api.importBackup(); }
    catch(e){ res = {ok:false, error:String(e && e.message || e)}; }
    if(!res || !res.ok){ infoDialog('导入失败：' + ((res && res.error) || '未知错误')); return; }
    if(res.canceled) return;
    const p = res.preview || {items:0, logs:0, categories:0, anniversaries:0, recurring:0, reminders:0, exportedAt:''};
    let when = '';
    if(p.exportedAt){
      const d = new Date(p.exportedAt);
      if(!isNaN(d.getTime())) when = '（导出于 ' + d.toLocaleString('zh-CN') + '）';
    }
    confirmDialog({
      title: '用备份覆盖当前数据？',
      text: '备份里有 ' + p.items + ' 个事项、' + p.logs + ' 条记录、' + p.categories + ' 个分类、' + (p.anniversaries || 0) + ' 个日子、' +
        (p.recurring || 0) + ' 个周期账单、' + (p.reminders || 0) + ' 条事件提醒' + esc(when) + '。将覆盖当前全部数据，建议先导出当前数据。',
      okText: '覆盖导入',
      onOk: async () => {
        let rep = null;
        try { rep = await api.replaceData(res.data); }
        catch(e){ rep = {ok:false, error:String(e && e.message || e)}; }
        if(!rep || !rep.ok){ infoDialog('导入失败：' + ((rep && rep.error) || '未知错误')); return; }
        state = rep.data || res.data;
        ensureStateShape();
        if(healStaleBillState()) persist();
        ui.review.itemId = null;
        lastNearSig = '';
        render();
        toast('导入成功');
      }
    });
  }

  /* ---------- 重置数据 ---------- */
  function openResetModal(){
    const logsN = (state.logs || []).length;
    const annN = (state.anniversaries || []).length;
    const itemsN = (state.items || []).filter(it => it && !isDeleted(it)).length;
    const remN = (state.reminders || []).length;
    const recN = (state.recurring || []).length;
    const catN = (state.categories || []).length;
    const optHtml = (key, title, desc) =>
      '<label class="reset-opt"><input type="checkbox" data-reset-opt="' + key + '">' +
        '<span class="ro-main"><b>' + title + '</b><em>' + desc + '</em></span></label>';
    const {overlay, close} = openOverlay(
      '<div class="overlay"><div class="modal reset-modal" style="max-width:468px">' +
        '<div class="modal-head"><h3>重置数据</h3><button class="x-btn" data-close>×</button></div>' +
        '<div class="reset-warn"><b>将清空全部记录</b>：打卡、记数、收支流水 ' + logsN + ' 条，日子 ' + annN + ' 个。清空后无法恢复，建议先「导出备份」。</div>' +
        '<div class="field" style="margin-bottom:0"><label>同时清空以下提前设置（可选）</label>' +
          '<div class="reset-opts">' +
            optHtml('items', '事项', '打卡 / 记数 / 账单及每日提醒（' + itemsN + ' 个）；清空后只留默认「账单」') +
            optHtml('reminders', '事件提醒', '事件提醒与提前天数（' + remN + ' 条）') +
            optHtml('recurring', '周期账单', '已设定的周期账单（' + recN + ' 个）') +
            optHtml('categories', '账单分类', '自定义与隐藏状态（' + catN + ' 个）；清空后恢复默认分类') +
          '</div>' +
          '<div class="reset-summary" id="reset-summary"></div>' +
        '</div>' +
        '<div class="modal-foot"><button class="btn btn-soft" data-close>取消</button>' +
          '<button class="btn btn-danger" id="reset-ok">清空数据</button></div>' +
      '</div></div>');
    const boxes = () => Array.from(overlay.querySelectorAll('[data-reset-opt]'));
    const optNames = { items:'事项', reminders:'事件提醒', recurring:'周期账单', categories:'账单分类' };
    function refresh(){
      const list = boxes();
      const all = list.every(x => x.checked);
      const kept = list.filter(x => !x.checked).map(x => optNames[x.dataset.resetOpt]);
      const sum = overlay.querySelector('#reset-summary');
      if(all){
        sum.textContent = '全部勾选：将恢复为初始状态（等同于首次打开 BoLog，只保留默认「账单」与默认分类）';
        sum.classList.add('all');
      } else {
        sum.classList.remove('all');
        sum.textContent = kept.length
          ? '记录与日子会清空；保留：' + kept.join('、')
          : '记录与日子会清空，不保留任何提前设置';
      }
    }
    boxes().forEach(x => x.addEventListener('change', refresh));
    refresh();
    const okBtn = overlay.querySelector('#reset-ok');
    okBtn.addEventListener('click', async () => {
      if(okBtn.disabled) return;
      const opts = {};
      boxes().forEach(x => { opts[x.dataset.resetOpt] = x.checked; });
      okBtn.disabled = true;
      okBtn.textContent = '清空中…';
      let r = null;
      try { r = await api.resetData(opts); }
      catch(e){ r = { ok:false, error:String(e && e.message || e) }; }
      if(!r || !r.ok){
        okBtn.disabled = false;
        okBtn.textContent = '清空数据';
        infoDialog('重置失败：' + ((r && r.error) || '未知错误'));
        return;
      }
      close();
      state = r.data;
      ensureStateShape();
      ui = freshUi();
      lastNearSig = '';
      try { if(api.hideReminderPopup) api.hideReminderPopup(); } catch(_){}
      render();
      const all = !!(opts.items && opts.reminders && opts.recurring && opts.categories);
      toast(all ? '已恢复为初始状态' : '数据已清空');
    });
    keyHandler = e => { if(e.key === 'Escape') close(); };
  }

  /* ================= main click delegation ================= */
  mainEl.addEventListener('click', e => {
    const t = e.target.closest('[data-action]');
    if(!t) return;
    const a = t.dataset.action;
    const id = t.dataset.id;
    switch(a){
      case 'date-prev': ui.viewDate = addDays(ui.viewDate, -1); renderToday(); break;
      case 'date-next': if(ui.viewDate < TODAY){ ui.viewDate = addDays(ui.viewDate, 1); renderToday(); } break;
      case 'go-today': ui.page = 'today'; ui.viewDate = TODAY; render(); break;
      case 'open-calendar': openCalendarModal(); break;
      case 'toggle-check': toggleCheck(id); break;
      case 'open-number': openNumberModal(id); break;
      case 'open-money': openMoneyModal(id, null); break;
      case 'edit-log': {
        const log = state.logs.find(l => l.id === id);
        if(!log) break;
        const it = itemById(log.itemId);
        if(!it) break;
        if(it.type === 'number') openNumberModal(it.id);
        else if(it.type === 'money') openMoneyModal(it.id, log);
        break;
      }
      case 'del-log': askDeleteLog(id); break;
      case 'edit-check-note': openCheckNoteModal(id); break;
      case 'open-add': openAddModal(true); break;
      case 'quick-add': quickAddItem(t.dataset.name, t.dataset.type, t.dataset.unit || ''); break;
      case 'new-item': openAddModal(false); break;
      case 'new-anniv': openAnnivModal(null); break;
      case 'edit-anniv': openAnnivModal(id); break;
      case 'delete-anniv': askDeleteAnniv(id); break;
      /* ---- 提醒（v1.4） ---- */
      case 'go-reminders': ui.page = 'reminders'; render(); break;
      case 'go-recurring': ui.page = 'bills'; ui.bills.tab = 'recurring'; render(); break;
      case 'new-remind-event': openReminderModal(null); break;
      case 'remind-edit': openReminderModal(id); break;
      case 'remind-done': completeReminder(id); break;
      case 'remind-undone': undoTodoReminder(id); break;
      case 'remind-snooze': snoozeReminder(id); break;
      case 'remind-del': askDeleteReminder(id); break;
      case 'remind-clear-done': clearDoneReminders(); break;
      /* ---- 周期账单 ---- */
      case 'new-bill': openBillModal(null); break;
      case 'edit-bill': openBillModal(id); break;
      case 'toggle-bill': toggleBill(id); break;
      case 'del-bill': askDeleteBill(id); break;
      case 'cycle-record': if(id) openCycleRecordModal(id); else openCycleRecordPicker(); break;
      case 'daily-record': dailyRecord(id); break;
      case 'edit-item': openEditItemModal(id); break;
      case 'toggle-item': toggleItem(id); break;
      case 'move-item-up': moveItem(id, -1); break;
      case 'move-item-down': moveItem(id, 1); break;
      case 'delete-item': askDeleteItem(id); break;
      case 'restore-item': restoreItem(id); break;
      case 'purge-item': purgeItemForever(id); break;
      case 'review-tab': ui.review.tab = t.dataset.tab === 'detail' ? 'detail' : 'overview'; renderReviewTab(); break;
      case 'bills-tab': ui.bills.tab = t.dataset.tab === 'recurring' ? 'recurring' : (t.dataset.tab === 'cats' ? 'cats' : 'review'); renderBillsTab(); break;
      case 'quick-bill': ui.viewDate = TODAY; openMoneyModal(id, null); break;
      case 'set-range':
        ui.review.range = t.dataset.range;
        if(ui.review.range === 'custom'){
          if(!ui.review.start) ui.review.start = addDays(TODAY, -13);
          if(!ui.review.end) ui.review.end = TODAY;
        }
        if(ui.page === 'bills') renderBillsTab(); else renderReviewTab();
        break;
      case 'review-mkind': ui.review.moneyKind = t.dataset.kind; renderBillsTab(); break;
      case 'review-trend': ui.review.moneyTrend = t.dataset.grain; renderBillsTab(); break;
      case 'byday-mode': {
        const mode = t.dataset.mode;
        if(ui.byday.mode !== mode){
          ui.byday.mode = mode;
          if(mode === 'range'){
            if(!ui.byday.start || !ui.byday.end){ ui.byday.start = addDays(TODAY, -6); ui.byday.end = TODAY; }
          } else if(!ui.byday.date){
            ui.byday.date = TODAY;
          }
          renderByday();
        }
        break;
      }
      case 'byday-prev': { const [s] = getBydayRange(); ui.byday.date = addDays(s, -1); renderByday(); break; }
      case 'byday-next': { const [s] = getBydayRange(); if(s < TODAY){ ui.byday.date = addDays(s, 1); renderByday(); } break; }
      case 'byday-today': ui.byday.date = TODAY; renderByday(); break;
      case 'byday-quick': {
        const k = t.dataset.range;
        ui.byday.mode = 'range';
        ui.byday.end = TODAY;
        if(k === '7') ui.byday.start = addDays(TODAY, -6);
        else if(k === '30') ui.byday.start = addDays(TODAY, -29);
        else { const d = dstr(TODAY); ui.byday.start = fmtDate(new Date(d.getFullYear(), d.getMonth(), 1)); }
        renderByday();
        break;
      }
      case 'byday-del-range': { const [s, e] = getBydayRange(); askDeleteBydayRange(s, e); break; }
      case 'byday-del-item': { const [s, e] = getBydayRange(); askDeleteBydayItemScope(id, s, e); break; }
      case 'byday-del-item-day': askDeleteBydayItemDay(id, t.dataset.date); break;
      case 'byday-del-day': askDeleteBydayDay(t.dataset.date); break;
      case 'go-add-item':
        ui.page = 'today'; ui.viewDate = TODAY; render();
        openAddModal(true);
        break;
      case 'export-backup': exportBackup(); break;
      case 'import-backup': importBackup(); break;
      case 'sync-now': manualSync(); break;
      case 'logout': openLogoutDialog(); break;
      case 'delete-account': openDeleteAccountDialog(); break;
      case 'toggle-user-menu': toggleUserMenu(); break;
      case 'open-profile': closeUserMenu(); ui.page = 'profile'; render(); break;
      case 'open-settings': closeUserMenu(); ui.page = 'settings'; render(); break;
      case 'open-login': closeUserMenu(); openAuthGate('login', {}); break;
      case 'open-relogin': closeUserMenu(); openReloginGate(); break;
      case 'change-avatar': { const fi = document.getElementById('avatar-file'); if(fi){ fi.value = ''; fi.click(); } break; }
      case 'reset-avatar': resetAvatar(); break;
      case 'edit-username': openUsernameDialog(); break;
      case 'edit-email': openEmailDialog(1, ''); break;
      case 'change-password': openPasswordDialog(); break;
      case 'copy-uid': copyUid(); break;
      case 'revoke-device': revokeDevice(id); break;
      case 'open-privacy': api.openExternal({url:'https://bobobo.cyou/privacy.html'}); break;
      case 'open-terms': api.openExternal({url:'https://bobobo.cyou/terms.html'}); break;
      case 'check-update': checkUpdate(true); break;
      case 'show-update': if(updateState.status === 'available' && updateState.latest) showUpdateDialog(updateState); else checkUpdate(true); break;
      case 'reset-data': openResetModal(); break;
      case 'open-data-dir': openDataDir(); break;
      case 'toggle-cat': toggleCategory(t.dataset.cid); break;
      case 'add-cat': addCategory(t.dataset.kind); break;
      case 'toggle-auto-backup': toggleAutoBackup(); break;
      case 'pick-backup-dir': pickBackupDir(); break;
      case 'backup-now': backupNow(); break;
      case 'toggle-tray': savePrefsPatch({trayDisabled: t.dataset.disable === '1'}, t.dataset.disable === '1' ? '关闭窗口将直接退出' : '关闭窗口将留在托盘'); break;
      case 'toggle-autostart': savePrefsPatch({autoStart: t.dataset.on === '1'}, t.dataset.on === '1' ? '已开启开机自启' : '已关闭开机自启'); break;
      case 'set-remind-days': saveRemindDays(t.dataset.which === 'event' ? 'event' : 'bill', parseInt(t.dataset.days, 10)); break;
      case 'toggle-remind-popup': {
        const off = t.dataset.disable === '1';
        savePrefsPatch({remind:{popupDisabled: off}}, off ? '已关闭桌面气泡提醒' : '已开启桌面气泡提醒');
        break;
      }
      case 'toggle-remind-kind': {
        const kind = t.dataset.kind === 'bill' ? 'bill' : 'item';
        const on = t.dataset.on === '1';
        savePrefsPatch({remind: kind === 'bill' ? {billRemind: on} : {itemRemind: on}},
          kind === 'bill' ? (on ? '已开启周期账单提醒' : '已关闭周期账单提醒') : (on ? '已开启事项提醒' : '已关闭事项提醒'));
        break;
      }
    }
  });

  mainEl.addEventListener('change', e => {
    if(e.target.id === 'review-item'){ ui.review.itemId = e.target.value; renderReview(); }
    else if(e.target.id === 'range-start' || e.target.id === 'range-end'){
      if(e.target.id === 'range-start') ui.review.start = e.target.value; else ui.review.end = e.target.value;
      if(ui.page === 'bills') renderBillsTab(); else renderReviewTab();
    }
    else if(e.target.id === 'byday-date'){ ui.byday.date = e.target.value || TODAY; renderByday(); }
    else if(e.target.id === 'byday-start'){ ui.byday.start = e.target.value; renderByday(); }
    else if(e.target.id === 'byday-end'){ ui.byday.end = e.target.value; renderByday(); }
    else if(e.target.id === 'ab-dir'){
      const v = e.target.value.trim();
      if(!v){ toast('备份文件夹不能为空'); renderSettings(); return; }
      savePrefsPatch({autoBackup:{dir: v}}, '备份文件夹已更新');
    }
    else if(e.target.id === 'ab-keep'){
      const v = parseInt(e.target.value, 10);
      if(!(v >= 1 && v <= 50)){ toast('保留份数需为 1–50 的整数'); renderSettings(); return; }
      savePrefsPatch({autoBackup:{keep: v}}, '保留份数已更新');
    }
    else if(e.target.id === 'rem-bill-days' || e.target.id === 'rem-event-days'){
      const raw = e.target.value.trim();
      const v = /^\d{1,3}$/.test(raw) ? parseInt(raw, 10) : NaN;
      if(!(v >= 0 && v <= 365)){
        toast('提前天数需为 0–365 的整数');
        renderSettings();
        return;
      }
      saveRemindDays(e.target.id === 'rem-bill-days' ? 'bill' : 'event', v);
    }
  });

  mainEl.addEventListener('keydown', e => {
    if(e.key === 'Enter' && e.target.classList.contains('cat-input')){
      e.preventDefault();
      addCategory(e.target.dataset.kind);
    }
  });

  /* ================= 日期选择面板（B 布局 + C 配色：白底、青绿选中） ================= */
  const DP_WK = ['一','二','三','四','五','六','日'];
  const DP_ARROW_L = '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M14.5 6l-6 6 6 6"/></svg>';
  const DP_ARROW_R = '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M9.5 6l6 6-6 6"/></svg>';
  const isDateKey = v => /^\d{4}-\d{2}-\d{2}$/.test(v || '');
  let dpEl = null;
  let dpMask = null;
  let dpInput = null;
  let dpView = null;
  let dpSel = '';
  let dpMin = '';
  let dpMax = '';

  function dpDisabled(key){ return (!!dpMin && key < dpMin) || (!!dpMax && key > dpMax); }

  function dpEnsure(){
    if(dpEl) return dpEl;
    dpEl = document.createElement('div');
    dpEl.className = 'dp';
    dpEl.id = 'datepicker';
    dpEl.hidden = true;
    dpMask = document.createElement('div');
    dpMask.className = 'dp-mask';
    dpMask.hidden = true;
    document.body.appendChild(dpMask);
    dpEl.addEventListener('click', e => {
      const nav = e.target.closest('[data-dp-nav]');
      if(nav && dpView){
        const d = new Date(dpView.y, dpView.m + Number(nav.dataset.dpNav), 1);
        dpView = { y: d.getFullYear(), m: d.getMonth() };
        dpDraw();
        return;
      }
      const day = e.target.closest('[data-dp-day]');
      if(day){
        if(!day.disabled) dpPick(day.dataset.dpDay);
        return;
      }
      if(e.target.closest('[data-dp-today]')){
        if(!dpDisabled(TODAY)) dpPick(TODAY);
      }
    });
    document.body.appendChild(dpEl);
    return dpEl;
  }

  function dpDraw(){
    if(!dpEl || !dpView) return;
    const y = dpView.y, m = dpView.m;
    const first = new Date(y, m, 1);
    const offset = (first.getDay() + 6) % 7; // 周一开头
    let cells = '';
    for(let i = 0; i < 42; i++){
      const d = new Date(y, m, 1 - offset + i);
      const key = fmtDate(d);
      const wd = (d.getDay() + 6) % 7;
      const cls = ['dp-day'];
      if(d.getMonth() !== m) cls.push('other');
      if(wd >= 5) cls.push('weekend');
      if(key === TODAY) cls.push('today');
      if(key === dpSel) cls.push('sel');
      const dis = dpDisabled(key);
      cells += '<button type="button" class="' + cls.join(' ') + '" data-dp-day="' + key + '"' + (dis ? ' disabled' : '') + '>' + d.getDate() + '</button>';
    }
    const note = dpSel ? md(dpSel) + ' · ' + wk(dpSel) : '未选择日期';
    dpEl.innerHTML =
      '<div class="dp-head">' +
        '<div class="dp-title-box"><span class="dp-title-big">' + (m + 1) + '月</span><span class="dp-title-yr">' + y + '</span></div>' +
        '<div class="dp-navs">' +
          '<button type="button" class="dp-nav" data-dp-nav="-1" aria-label="上个月">' + DP_ARROW_L + '</button>' +
          '<button type="button" class="dp-nav" data-dp-nav="1" aria-label="下个月">' + DP_ARROW_R + '</button>' +
        '</div>' +
      '</div>' +
      '<div class="dp-wk">' + DP_WK.map(w => '<span>' + w + '</span>').join('') + '</div>' +
      '<div class="dp-grid">' + cells + '</div>' +
      '<div class="dp-foot"><button type="button" class="dp-today" data-dp-today' + (dpDisabled(TODAY) ? ' disabled' : '') + '>回到今天</button>' +
        '<span class="dp-note">' + note + '</span></div>';
  }

  function dpClose(){
    if(dpEl){ dpEl.hidden = true; dpEl.classList.remove('dp-center'); }
    if(dpMask) dpMask.hidden = true;
    dpInput = null;
    dpView = null;
    dpSel = '';
    dpMin = '';
    dpMax = '';
  }

  function dpOpen(input){
    if(dpInput === input){ dpClose(); return; }
    dpEnsure();
    dpInput = input;
    dpMin = isDateKey(input.min) ? input.min : '';
    dpMax = isDateKey(input.max) ? input.max : '';
    const cur = isDateKey(input.value) ? input.value : TODAY;
    dpSel = isDateKey(input.value) ? input.value : '';
    const d = dstr(cur);
    dpView = { y: d.getFullYear(), m: d.getMonth() };
    dpDraw();
    // 先显示再量尺寸；默认按输入框下方 / 上方就近定位；上下都放不下（窗口较矮）时改为居中浮层 + 轻遮罩
    dpEl.hidden = false;
    dpEl.classList.remove('dp-center');
    dpEl.style.left = '0px';
    dpEl.style.top = '0px';
    if(dpMask) dpMask.hidden = true;
    const r = input.getBoundingClientRect();
    const w = dpEl.offsetWidth || 300, h = dpEl.offsetHeight || 360;
    const gapBelow = window.innerHeight - r.bottom - 8 - 10;
    const gapAbove = r.top - 8 - 10;
    if(gapBelow >= h || gapAbove >= h){
      let left = r.left;
      if(left + w > window.innerWidth - 10) left = r.right - w;
      left = Math.max(10, Math.min(left, window.innerWidth - w - 10));
      const top = gapBelow >= h ? r.bottom + 8 : r.top - h - 8;
      dpEl.style.left = Math.round(left) + 'px';
      dpEl.style.top = Math.round(Math.round(top)) + 'px';
    } else {
      dpEl.classList.add('dp-center');
      dpEl.style.left = '';
      dpEl.style.top = '';
      if(dpMask) dpMask.hidden = false;
    }
  }

  function dpPick(key){
    const input = dpInput;
    if(!input || dpDisabled(key)) return;
    dpClose();
    if(input.value !== key){
      input.value = key;
      input.dispatchEvent(new Event('input', { bubbles: true }));
      input.dispatchEvent(new Event('change', { bubbles: true }));
    }
    try { input.focus(); } catch(err) { /* ignore */ }
  }

  // 触屏设备（iPhone / Android）用系统原生日期、时间选择器，不再叠加自绘面板（否则 iOS 会弹两次）
  function isTouchNativePicker(){
    try {
      if(window.matchMedia && window.matchMedia('(pointer: coarse)').matches) return true;
    } catch(err) { /* ignore */ }
    const ua = navigator.userAgent || '';
    if(/iPhone|iPad|iPod|Android/i.test(ua)) return true;
    // iPadOS 13+ 桌面模式 UA 伪装成 Mac，但有多点触控
    return (navigator.maxTouchPoints || 0) > 1 && /Macintosh/i.test(ua);
  }
  // 点击任意日期输入框：弹出面板（不用右侧图标、不用系统原生选择器）
  document.addEventListener('click', e => {
    if(isTouchNativePicker()) return;
    if(e.target && e.target.closest && e.target.closest('#datepicker')) return;
    const input = e.target && e.target.closest ? e.target.closest('input[type="date"]') : null;
    if(!input){
      if(dpInput) dpClose();
      return;
    }
    if(input.disabled || input.readOnly) return;
    e.preventDefault();
    input.focus();
    dpOpen(input);
  }, true);
  // 滚轮 / 滚动 / 窗口变化时收起面板，避免错位
  document.addEventListener('scroll', e => {
    if(dpEl && !dpEl.hidden && e.target !== dpEl) dpClose();
  }, true);
  window.addEventListener('resize', () => { if(dpEl && !dpEl.hidden) dpClose(); });
  // Esc 先关面板，不触发弹窗关闭
  document.addEventListener('keydown', e => {
    if(dpEl && !dpEl.hidden && e.key === 'Escape'){
      e.preventDefault();
      e.stopImmediatePropagation();
      dpClose();
    }
  }, true);

  /* ================= 时间选择面板（时 / 分两列，选完分钟自动收起） ================= */
  let tpEl = null;
  let tpInput = null;
  let tpHour = 0;
  let tpMin = 0;

  function tpEnsure(){
    if(tpEl) return tpEl;
    tpEl = document.createElement('div');
    tpEl.className = 'tp';
    tpEl.id = 'timepicker';
    tpEl.hidden = true;
    tpEl.addEventListener('click', e => {
      const hb = e.target.closest('[data-tp-h]');
      if(hb){
        tpHour = Number(hb.dataset.tpH);
        tpApply(false);
        return;
      }
      const mb = e.target.closest('[data-tp-m]');
      if(mb){
        tpMin = Number(mb.dataset.tpM);
        tpApply(true);
      }
    });
    document.body.appendChild(tpEl);
    return tpEl;
  }

  function tpRender(){
    const hours = Array.from({length:24}, (_, i) => i)
      .map(h => '<button type="button" class="tp-item" data-tp-h="' + h + '">' + pad(h) + '</button>').join('');
    const mins = Array.from({length:60}, (_, i) => i)
      .map(m => '<button type="button" class="tp-item" data-tp-m="' + m + '">' + pad(m) + '</button>').join('');
    tpEl.innerHTML =
      '<div class="tp-cols">' +
        '<div class="tp-col" data-col="h"><div class="tp-col-head">时</div>' + hours + '</div>' +
        '<div class="tp-col" data-col="m"><div class="tp-col-head">分</div>' + mins + '</div>' +
      '</div>' +
      '<div class="tp-foot"><span class="tp-preview">' + pad(tpHour) + ':' + pad(tpMin) + '</span><span class="tp-tip">选完分钟收起</span></div>';
  }

  function tpMark(){
    if(!tpEl) return;
    tpEl.querySelectorAll('[data-tp-h]').forEach(b => b.classList.toggle('sel', Number(b.dataset.tpH) === tpHour));
    tpEl.querySelectorAll('[data-tp-m]').forEach(b => b.classList.toggle('sel', Number(b.dataset.tpM) === tpMin));
    const pv = tpEl.querySelector('.tp-preview');
    if(pv) pv.textContent = pad(tpHour) + ':' + pad(tpMin);
  }

  function tpScroll(){
    if(!tpEl) return;
    ['h','m'].forEach(k => {
      const col = tpEl.querySelector('.tp-col[data-col="' + k + '"]');
      if(!col) return;
      const sel = col.querySelector('.tp-item.sel');
      if(sel) col.scrollTop = Math.max(0, sel.offsetTop - col.clientHeight / 2 + sel.offsetHeight / 2);
    });
  }

  function tpClose(){
    if(tpEl) tpEl.hidden = true;
    tpInput = null;
  }

  function tpOpen(input){
    if(tpInput === input){ tpClose(); return; }
    tpEnsure();
    tpInput = input;
    const m = /^(\d{2}):(\d{2})/.exec(input.value || '');
    tpHour = m ? Math.min(23, Number(m[1])) : 0;
    tpMin = m ? Math.min(59, Number(m[2])) : 0;
    tpRender();
    tpEl.hidden = false;
    tpEl.style.left = '0px';
    tpEl.style.top = '0px';
    tpMark();
    const r = input.getBoundingClientRect();
    const w = tpEl.offsetWidth || 180, h = tpEl.offsetHeight || 280;
    let left = r.left;
    if(left + w > window.innerWidth - 10) left = r.right - w;
    left = Math.max(10, Math.min(left, window.innerWidth - w - 10));
    let top = r.bottom + 6;
    if(top + h > window.innerHeight - 10) top = r.top - h - 6;
    top = Math.max(10, top);
    tpEl.style.left = Math.round(left) + 'px';
    tpEl.style.top = Math.round(top) + 'px';
    tpScroll();
  }

  function tpApply(closeAfter){
    const input = tpInput;
    if(!input) return;
    const val = pad(tpHour) + ':' + pad(tpMin);
    const changed = input.value !== val;
    if(changed){
      input.value = val;
      input.dispatchEvent(new Event('input', { bubbles: true }));
      input.dispatchEvent(new Event('change', { bubbles: true }));
    }
    if(closeAfter){
      tpClose();
      return;
    }
    tpMark();
  }

  // 点击时间输入框任意位置弹出面板（隐藏原生图标与原生选择器）；触屏设备交给系统原生选择器
  document.addEventListener('click', e => {
    if(isTouchNativePicker()) return;
    if(e.target && e.target.closest && e.target.closest('#timepicker')) return;
    const input = e.target && e.target.closest ? e.target.closest('input[type="time"]') : null;
    if(!input){
      if(tpInput) tpClose();
      return;
    }
    if(input.disabled || input.readOnly) return;
    e.preventDefault();
    tpOpen(input);
  }, true);
  document.addEventListener('scroll', e => {
    if(tpEl && !tpEl.hidden && e.target !== tpEl && !(e.target && e.target.closest && e.target.closest('#timepicker'))) tpClose();
  }, true);
  window.addEventListener('resize', () => { if(tpEl && !tpEl.hidden) tpClose(); });
  document.addEventListener('keydown', e => {
    if(tpEl && !tpEl.hidden && (e.key === 'Escape' || e.key === 'Enter')){
      e.preventDefault();
      e.stopImmediatePropagation();
      tpClose();
    }
  }, true);

  /* ================= v2.0：账号 / 登录页 / 侧栏用户 / 个人信息 ================= */
  const A = window.BoAccount;
  const authGateEl = document.getElementById('auth-gate');
  const sideUserEl = document.getElementById('side-user');
  const userMenuEl = document.getElementById('user-menu');
  const sideUpdateEl = document.getElementById('side-update');
  let authUI = null;
  let syncBusy = false;
  let lastSyncSeq = -1;
  let conflictDialogOpen = false;
  let userMenuOpen = false;
  let profileDevices = null;
  let devicesLoading = false;
  let authCooldownTimer = null;

  function cloudOn(){ return !!(appInfo ? appInfo.cloudEnabled !== false : true); }
  function appVer(){ return (appInfo && appInfo.version) || '2.0.0'; }
  function loggedIn(){ return !!(authInfo && authInfo.loggedIn); }
  function authUser(){ return (authInfo && authInfo.user) || {}; }
  function planLabel(plan){ return (plan === 'vip' || plan === 'plus') ? '会员用户' : '普通用户'; }

  function avatarHtml(u, cls){
    u = u || {};
    if(cls && cls.indexOf('guest') >= 0){
      return '<span class="avatar ' + cls + ' guest"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="12" cy="8.5" r="3.6"/><path d="M5 20c.8-3.4 3.4-5.2 7-5.2s6.2 1.8 7 5.2"/></svg></span>';
    }
    const img = u.avatarUrl ? '<img src="' + esc(u.avatarUrl) + '" alt="">' : '';
    return '<span class="avatar ' + (cls || '') + ' tone' + A.avatarTone(u.username || '') + '"><i>' + esc(A.initials(u.username || '')) + '</i>' + img + '</span>';
  }
  // 头像图片加载失败（离线首次、地址失效）时隐藏图片，露出首字占位
  document.addEventListener('error', e => {
    const t = e.target;
    if(t && t.tagName === 'IMG' && t.parentElement && t.parentElement.classList && t.parentElement.classList.contains('avatar')) t.style.display = 'none';
  }, true);

  /* ---------- 左下角用户区 + 弹出菜单 ---------- */
  function renderSideUser(){
    if(!sideUserEl) return;
    const st = appSync || (authInfo ? { loggedIn: authInfo.loggedIn, needLogin: authInfo.needLogin, status: authInfo.sessionValid ? 'synced' : (authInfo.needLogin ? 'needLogin' : 'pending'), dirty: !!authInfo.needLogin, lastSyncAt: authInfo.lastSyncAt } : { loggedIn: false });
    const badge = A.syncBadge(st);
    const isLogged = loggedIn();
    const u = authUser();
    const name = isLogged ? (u.username || '账号') : '未登录';
    const statusText = isLogged ? badge.text : '仅保存在本机';
    const dotCls = badge.dot === 'ok' ? ' ok' : (badge.dot === 'warn' ? ' warn' : '');
    sideUserEl.innerHTML =
      '<button type="button" class="side-user-btn' + (userMenuOpen ? ' open' : '') + '" id="side-user-btn" data-action="toggle-user-menu" aria-haspopup="menu" aria-expanded="' + (userMenuOpen ? 'true' : 'false') + '" title="' + esc(loggedIn() ? (badge.sub || '') : '未登录 · 数据仅保存在本机；登录后自动同步到云端') + '">' +
        avatarHtml(isLogged ? u : {}, isLogged ? 'su-avatar' : 'su-avatar guest') +
        '<span class="su-meta"><span class="su-name">' + esc(name) + '</span>' +
        '<span class="su-status"><span class="su-dot' + dotCls + '"></span><span class="su-status-text">' + esc(statusText) + '</span></span></span>' +
        '<svg class="su-caret" width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="m6 15 6-6 6 6"/></svg>' +
      '</button>';
  }
  function renderUserMenu(){
    if(!userMenuEl) return;
    if(!userMenuOpen){ userMenuEl.hidden = true; userMenuEl.innerHTML = ''; return; }
    const isLogged = loggedIn();
    let html = '';
    if(isLogged){
      const u = authUser();
      html += '<div class="um-head"><b>' + esc(u.username || '账号') + '</b><span>' + esc(u.email || '') + '</span></div>';
      if(authInfo && authInfo.needLogin) html += '<button type="button" class="um-item warn" data-action="open-relogin">重新登录（同步已暂停）</button>';
      html += '<button type="button" class="um-item' + (ui && ui.page === 'profile' ? ' active' : '') + '" data-action="open-profile">个人信息</button>';
      html += '<button type="button" class="um-item' + (ui && ui.page === 'settings' ? ' active' : '') + '" data-action="open-settings">设置</button>';
      html += '<div class="um-sep"></div>';
      html += '<button type="button" class="um-item danger" data-action="logout">退出登录</button>';
    } else {
      html += '<button type="button" class="um-item primary" data-action="open-login">登录 / 注册</button>';
      html += '<button type="button" class="um-item' + (ui && ui.page === 'settings' ? ' active' : '') + '" data-action="open-settings">设置</button>';
    }
    userMenuEl.innerHTML = html;
    userMenuEl.hidden = false;
  }
  function toggleUserMenu(){ userMenuOpen = !userMenuOpen; renderSideUser(); renderUserMenu(); }
  function closeUserMenu(){ if(!userMenuOpen) return; userMenuOpen = false; renderSideUser(); renderUserMenu(); }
  document.addEventListener('click', e => {
    if(!userMenuOpen) return;
    if(e.target && e.target.closest && (e.target.closest('#side-user') || e.target.closest('#user-menu'))) return;
    closeUserMenu();
  });
  document.addEventListener('keydown', e => { if(e.key === 'Escape' && userMenuOpen) closeUserMenu(); });
  // 侧栏左下角用户区与弹出菜单（不在 mainEl 内，单独处理）
  document.addEventListener('click', e => {
    const t = e.target;
    if(!t || !t.closest) return;
    if(t.closest('#side-user-btn')){ toggleUserMenu(); return; }
    const mi = t.closest('#user-menu [data-action]');
    if(!mi) return;
    const act = mi.dataset.action;
    if(act === 'open-profile'){ closeUserMenu(); ui.page = 'profile'; render(); }
    else if(act === 'open-settings'){ closeUserMenu(); ui.page = 'settings'; render(); }
    else if(act === 'open-login'){ closeUserMenu(); openAuthGate('login', {}); }
    else if(act === 'open-relogin'){ closeUserMenu(); openReloginGate(); }
    else if(act === 'logout'){ closeUserMenu(); openLogoutDialog(); }
  });

  function applyChrome(){
    const verEl = document.getElementById('brand-version');
    if(verEl) verEl.textContent = 'v' + appVer();
    if(sideUpdateEl){
      if(updateState && updateState.status === 'available' && updateState.latest){
        sideUpdateEl.hidden = false;
        sideUpdateEl.innerHTML = '<button type="button" class="side-update-btn" data-foot-update="1" title="查看新版本"><span class="su-new">发现新版本</span><b>v' + esc(updateState.latest) + '</b><span class="su-go">查看 →</span></button>';
      } else { sideUpdateEl.hidden = true; sideUpdateEl.innerHTML = ''; }
    }
    renderSideUser();
    renderUserMenu();
  }
  if(sideUpdateEl){
    sideUpdateEl.addEventListener('click', e => {
      if(!e.target.closest('[data-foot-update]')) return;
      if(updateState.status === 'available' && updateState.latest) showUpdateDialog(updateState);
      else checkUpdate(true);
    });
  }

  /* ---------- 同步状态轮询 ---------- */
  async function reloadDataFromDisk(){
    let res = null;
    try { res = await api.load(); } catch(e){ res = null; }
    if(!res || !res.ok) return;
    state = res.data; ensureStateShape(); lastNearSig = ''; if(healStaleBillState()) persist();
    if(ui){
      if(ui.review && ui.review.itemId && !state.items.some(i => i.id === ui.review.itemId)) ui.review.itemId = null;
      render();
    }
  }
  async function refreshSyncState(){
    if(!api.syncState) return;
    let s = null;
    try { s = await api.syncState(); } catch(e){ s = null; }
    if(!s || !s.ok) return;
    appSync = s;
    authInfo = Object.assign({}, authInfo || {}, {
      ok: true, loggedIn: !!s.loggedIn, sessionValid: !!s.sessionValid, needLogin: !!s.needLogin,
      cloudEnabled: s.cloudEnabled !== false, user: s.user, revision: s.revision, lastSyncAt: s.lastSyncAt
    });
    if(typeof s.dataSeq === 'number'){
      if(lastSyncSeq >= 0 && s.dataSeq !== lastSyncSeq){ lastSyncSeq = s.dataSeq; await reloadDataFromDisk(); toast('已获取云端最新数据'); }
      else lastSyncSeq = s.dataSeq;
    }
    renderSideUser(); renderUserMenu();
    updateProfileSyncLine();
    if(s.status === 'conflict') handleSyncConflict();
  }
  function updateProfileSyncLine(){
    const el = document.getElementById('pf-sync-text');
    if(!el) return;
    const badge = A.syncBadge(appSync || {});
    el.textContent = badge.text + (badge.sub ? ' · ' + badge.sub : '');
    const dot = document.getElementById('pf-sync-dot');
    if(dot) dot.className = 'su-dot' + (badge.dot === 'ok' ? ' ok' : (badge.dot === 'warn' ? ' warn' : ''));
  }
  async function triggerSync(silent){
    if(!loggedIn() || !authInfo || !authInfo.sessionValid){
      if(!silent) infoDialog('当前未登录，或登录已过期，请重新登录后再同步');
      return null;
    }
    if(syncBusy){ if(!silent) toast('正在同步中…'); return null; }
    syncBusy = true;
    let r = null;
    try { r = await api.syncNow(); } catch(e){ r = { ok: false, code: 'NETWORK', error: String(e && e.message || e) }; }
    syncBusy = false;
    await refreshSyncState();
    if(r && r.ok){
      if(r.changed && r.data){ state = r.data; ensureStateShape(); lastNearSig = ''; if(healStaleBillState()) persist(); if(ui) render(); }
      if(r.conflicts && r.conflicts.length && !silent) toast('已自动合并：' + r.conflicts[0] + (r.conflicts.length > 1 ? '（共 ' + r.conflicts.length + ' 处）' : ''));
      if(!silent){ if(r.changed || r.merged) toast(r.merged ? '已与云端合并' : (r.changed ? '已同步' : '已是最新')); else toast('已是最新'); }
    } else if(r && r.code === 'FIRST_SYNC_CONFLICT'){
      handleSyncConflict();
    } else if(!silent){
      if(r && (r.code === 'OFFLINE' || r.code === 'NETWORK')) toast('当前网络不可用，联网后会自动同步');
      else if(r && (r.code === 'RELOGIN' || r.code === 'NO_AUTH')) openReloginGate();
      else infoDialog('同步失败：' + ((r && r.error) || '未知错误'));
    }
    return r;
  }
  function manualSync(){ triggerSync(false); }

  function handleSyncConflict(){
    if(conflictDialogOpen) return;
    conflictDialogOpen = true;
    const root = document.getElementById('overlay-root');
    let settled = false;
    const finish = () => {
      if(settled) return; settled = true; conflictDialogOpen = false;
      if(root.querySelector('.sync-conflict-modal')){ root.innerHTML = ''; keyHandler = null; }
    };
    root.innerHTML =
      '<div class="overlay"><div class="modal sync-conflict-modal" style="max-width:430px">' +
        '<div class="modal-head"><h3>云端数据与本机不一致</h3><button class="x-btn" id="sc-x">×</button></div>' +
        '<p class="dialog-text">无法自动合并这份数据：可能是本机记录的云端版本比服务器新，或云端历史版本已过期。请选择保留哪一边：</p>' +
        '<div class="modal-foot sc-foot">' +
          '<button class="btn btn-soft" id="sc-cloud">使用云端数据</button>' +
          '<button class="btn btn-primary" id="sc-local">使用本机数据</button>' +
        '</div>' +
        '<p class="hint-line">使用云端：用云端覆盖本机（本机会先留一份 data.bak.json 备份）。使用本机：用本机覆盖云端（云端仍保留最近历史版本）。</p>' +
      '</div></div>';
    const ov = root.firstElementChild;
    const run = async mode => {
      finish();
      let r = null;
      try { r = await api.syncResolve({mode}); } catch(e){ r = { ok:false, error:String(e && e.message || e) }; }
      if(r && r.ok){
        toast(mode === 'cloud' ? '已使用云端数据' : '已用本机数据覆盖云端');
        if(mode === 'cloud') await reloadDataFromDisk();
        await refreshSyncState();
      } else infoDialog('同步失败：' + ((r && r.error) || '未知错误'));
    };
    ov.querySelector('#sc-x').addEventListener('click', finish);
    ov.querySelector('#sc-cloud').addEventListener('click', () => run('cloud'));
    ov.querySelector('#sc-local').addEventListener('click', () => run('local'));
    keyHandler = e => { if(e.key === 'Escape'){ e.preventDefault(); finish(); } };
  }

  /* ---------- 登录 / 注册 / 找回密码 全屏页 ---------- */
  const AUTH_BTN = { login: ['登录', '登录中…'], register: ['注册并登录', '注册中…'], forgot: ['发送重置验证码', '发送中…'], reset: ['重置密码', '重置中…'] };

  function freshAuthUI(patch){
    return Object.assign({
      mode: 'login', identifier: '', username: '', email: '', code: '', agree: false,
      busy: false, banner: '', bannerKind: 'info', errors: {}, touched: {}, relogin: false, emailSent: false
    }, patch || {});
  }
  function authVal(id){ const el = authGateEl.querySelector('#' + id); return el ? el.value : ''; }
  function pwChecks(pw){
    pw = pw || '';
    return [
      { key: 'len', ok: pw.length >= 8, text: '至少 8 位' },
      { key: 'letter', ok: /[A-Za-z]/.test(pw), text: '包含字母' },
      { key: 'digit', ok: /[0-9]/.test(pw), text: '包含数字' }
    ];
  }
  function pwRulesHtml(){
    const items = pwChecks('').map(c => '<li data-rule="' + c.key + '"><i></i>' + c.text + '</li>').join('');
    return '<ul class="pw-rules" id="pw-rules">' + items + '</ul>';
  }
  function authUpdateRules(pw){
    const ul = authGateEl.querySelector('#pw-rules');
    if(!ul) return;
    pwChecks(pw).forEach(c => { const li = ul.querySelector('[data-rule="' + c.key + '"]'); if(li) li.classList.toggle('ok', c.ok); });
  }
  function authSetErr(field, msg){
    if(!authUI) return;
    authUI.errors = authUI.errors || {};
    authUI.errors[field] = msg || '';
    const el = authGateEl.querySelector('.auth-err[data-err="' + field + '"]');
    if(el){ el.textContent = msg || ''; el.classList.toggle('show', !!msg); }
    const inp = authGateEl.querySelector('[data-field="' + field + '"]');
    if(inp && inp.type !== 'checkbox') inp.classList.toggle('invalid', !!msg);
  }
  function authBanner(msg, kind){
    if(!authUI) return;
    authUI.banner = msg || ''; authUI.bannerKind = kind || 'info';
    const el = authGateEl.querySelector('#auth-msg');
    if(el){ el.className = 'auth-msg' + (msg ? ' ' + authUI.bannerKind : ''); el.textContent = msg || ''; }
  }
  function authSetBusy(busy){
    if(!authUI) return;
    authUI.busy = !!busy;
    const btn = authGateEl.querySelector('#auth-submit');
    const pair = AUTH_BTN[authUI.mode] || ['提交', '提交中…'];
    if(btn){ btn.disabled = !!busy; btn.textContent = busy ? pair[1] : pair[0]; }
  }
  function authField(field, label, inner, extra){
    const e = (authUI.errors && authUI.errors[field]) || '';
    return '<div class="auth-field"><label>' + label + '</label>' + inner +
      '<div class="auth-err' + (e ? ' show' : '') + '" data-err="' + field + '">' + esc(e) + '</div>' + (extra || '') + '</div>';
  }
  function authInput(field, id, type, ph, ac, extra){
    const e = (authUI.errors && authUI.errors[field]) || '';
    return '<input id="' + id + '" data-field="' + field + '" class="input' + (e ? ' invalid' : '') + '" type="' + type + '"' +
      (ac ? ' autocomplete="' + ac + '"' : '') + ' placeholder="' + ph + '"' + (extra || '') + '>';
  }
  function stopAuthCooldown(){
    if(authCooldownTimer){ clearInterval(authCooldownTimer); authCooldownTimer = null; }
  }
  function startAuthCooldown(btn, seconds){
    if(!btn) return;
    stopAuthCooldown();
    const orig = btn.dataset.label || btn.textContent;
    btn.dataset.label = orig;
    let left = seconds;
    btn.disabled = true;
    btn.textContent = orig + '（' + left + 's）';
    authCooldownTimer = setInterval(() => {
      left--;
      if(left <= 0 || !document.body.contains(btn)){
        stopAuthCooldown();
        if(document.body.contains(btn)){ btn.disabled = false; btn.textContent = orig; }
        return;
      }
      btn.textContent = orig + '（' + left + 's）';
    }, 1000);
  }

  function renderAuthGate(){
    const m = authUI;
    if(!m) return;
    const errors = m.errors || {};
    const banner = '<div class="auth-msg' + (m.banner ? ' ' + (m.bannerKind || 'info') : '') + '" id="auth-msg">' + esc(m.banner || '') + '</div>';
    const bt = AUTH_BTN[m.mode] || ['提交', '提交中…'];
    const submitBtn = '<button class="btn btn-primary auth-submit" id="auth-submit" type="submit"' + (m.busy ? ' disabled' : '') + '>' + (m.busy ? bt[1] : bt[0]) + '</button>';
    let body = '';
    let title = '';
    let sub = '';

    if(m.mode === 'login'){
      title = m.relogin ? '重新登录' : '登录 BoLog';
      sub = m.relogin ? '输入密码重新登录，登录后即可继续使用。' : '登录后即可开始记录，每次修改都会自动保存到云端，可与电脑端同步。';
      body =
        '<form id="auth-form" autocomplete="off">' +
          authField('identifier', '用户名或邮箱', authInput('identifier', 'auth-identifier', 'text', '用户名或邮箱', 'username', ' value="' + esc(m.identifier || '') + '"')) +
          authField('password', '密码', authInput('password', 'auth-password', 'password', '输入密码', 'current-password', ' maxlength="128"')) +
          submitBtn +
        '</form>' +
        '<div class="auth-row"><button type="button" class="auth-link" data-auth-go="register">还没有账号？注册</button><button type="button" class="auth-link muted" data-auth-go="forgot">忘记密码？</button></div>';
    } else if(m.mode === 'register'){
      title = '注册 BoLog';
      sub = '填写用户名、密码和邮箱，验证邮箱后即可用「用户名 + 密码」或「邮箱 + 密码」登录。';
      const agreeErr = errors.agree || '';
      const agreeRow =
        '<div class="auth-agree"><input type="checkbox" id="auth-agree" data-field="agree"' + (m.agree ? ' checked' : '') + '>' +
        '<label for="auth-agree">我已阅读并同意</label>' +
        '<button type="button" class="auth-link" data-external="https://bobobo.cyou/terms.html">《用户协议》</button>与' +
        '<button type="button" class="auth-link" data-external="https://bobobo.cyou/privacy.html">《隐私政策》</button></div>' +
        '<div class="auth-err auth-err-agree' + (agreeErr ? ' show' : '') + '" data-err="agree">' + esc(agreeErr) + '</div>';
      body =
        '<form id="auth-form" autocomplete="off">' +
          authField('username', '用户名', authInput('username', 'auth-username', 'text', '3–20 位字母、数字或下划线', 'username', ' maxlength="20" value="' + esc(m.username || '') + '"')) +
          authField('email', '邮箱', authInput('email', 'auth-email', 'email', 'name@example.com', 'email', ' maxlength="254" value="' + esc(m.email || '') + '"')) +
          authField('code', '邮箱验证码',
            '<div class="auth-code-row">' + authInput('code', 'auth-code', 'text', '6 位数字', 'one-time-code', ' inputmode="numeric" maxlength="6"') +
            '<button type="button" class="btn btn-soft auth-send-btn" id="auth-send-code" data-auth-action="send-register-code">发送验证码</button></div>') +
          authField('password', '密码', authInput('password', 'auth-password', 'password', '至少 8 位，含字母和数字', 'new-password', ' maxlength="128"'), pwRulesHtml()) +
          authField('password2', '确认密码', authInput('password2', 'auth-password2', 'password', '再输入一次密码', 'new-password', ' maxlength="128"')) +
          agreeRow +
          submitBtn +
        '</form>' +
        '<div class="auth-row"><button type="button" class="auth-link" data-auth-go="login">已有账号？去登录</button></div>';
    } else if(m.mode === 'forgot'){
      title = '找回密码';
      sub = '输入注册邮箱，我们将发送 6 位重置验证码（如未收到，请检查垃圾箱）。';
      body =
        '<form id="auth-form" autocomplete="off">' +
          authField('email', '注册邮箱', authInput('email', 'auth-email', 'email', 'name@example.com', 'email', ' maxlength="254" value="' + esc(m.email || '') + '"')) +
          submitBtn +
        '</form>' +
        '<div class="auth-row"><button type="button" class="auth-link muted" data-auth-go="login">返回登录</button></div>';
    } else if(m.mode === 'reset'){
      title = '重置密码';
      sub = '验证码已发送到 <b>' + esc(m.email || '') + '</b>，请输入验证码并设置新密码。';
      body =
        '<form id="auth-form" autocomplete="off">' +
          authField('code', '6 位验证码', '<div class="auth-code-row">' + authInput('code', 'auth-code', 'text', '6 位数字', 'one-time-code', ' inputmode="numeric" maxlength="6"') +
            '<button type="button" class="btn btn-soft auth-send-btn" id="auth-resend-reset" data-auth-action="resend-reset">重新发送</button></div>') +
          authField('password', '新密码', authInput('password', 'auth-password', 'password', '至少 8 位，含字母和数字', 'new-password', ' maxlength="128"'), pwRulesHtml()) +
          authField('password2', '确认新密码', authInput('password2', 'auth-password2', 'password', '再输入一次新密码', 'new-password', ' maxlength="128"')) +
          submitBtn +
        '</form>' +
        '<div class="auth-row"><button type="button" class="auth-link muted" data-auth-go="forgot">更换邮箱</button><button type="button" class="auth-link muted" data-auth-go="login">返回登录</button></div>';
    }

    const closeLink = '';
    authGateEl.innerHTML =
      '<div class="auth-card">' +
        '<div class="auth-brand"><div class="brand-mark"><img src="logo.png" alt="BoLog 图标"></div><div><div class="brand-name">BoLog</div><div class="brand-sub">v' + esc(appVer()) + '</div></div></div>' +
        '<div class="auth-title">' + esc(title) + '</div><div class="auth-sub">' + sub + '</div>' + banner +
        body +
        (closeLink ? '<div class="auth-row auth-row-center">' + closeLink + '</div>' : '') +
        '<div class="auth-foot"><span>数据保存在云端 · 多设备同步</span><span class="auth-links"><button type="button" class="auth-link muted" data-external="https://bobobo.cyou/privacy.html">隐私政策</button><button type="button" class="auth-link muted" data-external="https://bobobo.cyou/terms.html">用户协议</button></span></div>' +
      '</div>';
    if(!m.busy){
      setTimeout(() => {
        try {
          let el = null;
          if(m.mode === 'register') el = authGateEl.querySelector(m.username ? '#auth-code' : '#auth-username');
          else if(m.mode === 'login') el = m.identifier ? authGateEl.querySelector('#auth-password') : authGateEl.querySelector('#auth-identifier');
          else if(m.mode === 'reset') el = authGateEl.querySelector('#auth-code');
          else el = authGateEl.querySelector('#auth-email');
          if(el) el.focus();
        } catch(e){}
      }, 50);
    }
  }

  function openAuthGate(mode, patch){
    stopAuthCooldown();
    const base = freshAuthUI(patch || {});
    base.mode = mode || 'login';
    authUI = base;
    document.body.classList.add('auth-locked');
    authGateEl.hidden = false;
    renderAuthGate();
  }
  function openReloginGate(){
    openAuthGate('login', { relogin: true, identifier: (authUser() && authUser().email) || '', banner: authInfo && authInfo.needLogin ? '登录已过期，请重新登录后继续使用' : '', bannerKind: 'info' });
  }
  function closeAuthGate(){
    stopAuthCooldown();
    authGateEl.hidden = true;
    authGateEl.innerHTML = '';
    document.body.classList.remove('auth-locked');
    authUI = null;
    renderSideUser(); renderUserMenu();
    refreshSyncState();
  }

  function authErrorText(r){
    const code = r && r.code;
    const map = {
      NETWORK: '网络连接失败，请检查网络后重试',
      RATE_LIMIT: '操作过于频繁，请稍后再试',
      CODE_COOLDOWN: '验证码已发送，请 60 秒后再试',
      MAIL_FAILED: '验证邮件发送失败，请稍后重试',
      SERVER_ERROR: '服务暂时不可用，请稍后重试',
      DB_ERROR: '服务暂时不可用，请稍后重试',
      BAD_REQUEST: '请求参数有误，请再试一次',
      IO_ERROR: '本机文件写入失败，请检查磁盘空间或权限'
    };
    if(r && r.error) return r.error;
    return map[code] || '操作失败，请稍后再试';
  }
  async function authCall(fn){
    try { return await fn(); }
    catch(e){ return { ok: false, code: 'NETWORK', error: '网络连接失败，请检查网络后重试' }; }
  }

  function authValidateField(field, force){
    const m = authUI; if(!m) return true;
    if(m.mode === 'login'){
      if(field === 'identifier'){ const v = authVal('auth-identifier').trim(); authSetErr('identifier', (!v && force) ? '请输入用户名或邮箱' : ''); }
      else if(field === 'password'){ const v = authVal('auth-password'); authSetErr('password', (!v && force) ? '请输入密码' : ''); }
    } else if(m.mode === 'register'){
      if(field === 'username'){ const v = authVal('auth-username').trim(); authSetErr('username', (!v && !force) ? '' : A.usernameError(v)); }
      else if(field === 'email'){ const v = authVal('auth-email').trim(); authSetErr('email', (!v && !force) ? '' : A.emailError(v)); }
      else if(field === 'code'){ const c = authVal('auth-code').replace(/\D/g, ''); authSetErr('code', (!c && !force) ? '' : A.codeError(c)); }
      else if(field === 'password'){ const v = authVal('auth-password'); authUpdateRules(v); authSetErr('password', (!v && !force) ? '' : A.passwordError(v)); }
      else if(field === 'password2'){ const pw = authVal('auth-password'), p2 = authVal('auth-password2'); if(!p2 && !force){ authSetErr('password2', ''); return true; } authSetErr('password2', !p2 ? '请再次输入密码' : (p2 !== pw ? '两次输入的密码不一致' : '')); }
      else if(field === 'agree'){ const el = authGateEl.querySelector('#auth-agree'); if(el && el.checked) authSetErr('agree', ''); }
    } else if(m.mode === 'forgot'){
      if(field === 'email'){ const v = authVal('auth-email').trim(); authSetErr('email', (!v && !force) ? '' : A.emailError(v)); }
    } else if(m.mode === 'reset'){
      if(field === 'code'){ const c = authVal('auth-code').replace(/\D/g, ''); authSetErr('code', (!c && !force) ? '' : A.codeError(c)); }
      else if(field === 'password'){ const v = authVal('auth-password'); authUpdateRules(v); authSetErr('password', (!v && !force) ? '' : A.passwordError(v)); }
      else if(field === 'password2'){ const pw = authVal('auth-password'), p2 = authVal('auth-password2'); if(!p2 && !force){ authSetErr('password2', ''); return true; } authSetErr('password2', !p2 ? '请再次输入密码' : (p2 !== pw ? '两次输入的密码不一致' : '')); }
    }
    return !((authUI.errors || {})[field]);
  }
  function authValidateAll(){
    const m = authUI; if(!m) return false;
    const fields = m.mode === 'login' ? ['identifier', 'password']
      : m.mode === 'register' ? ['username', 'email', 'code', 'password', 'password2', 'agree']
      : m.mode === 'forgot' ? ['email']
      : ['code', 'password', 'password2'];
    let ok = true, first = '';
    fields.forEach(f => {
      authUI.touched[f] = true;
      if(f === 'agree'){
        const el = authGateEl.querySelector('#auth-agree');
        authUI.agree = !!(el && el.checked);
        authSetErr('agree', authUI.agree ? '' : '请先阅读并同意《用户协议》和《隐私政策》');
      } else if(f === 'identifier' || f === 'email' || f === 'username' || f === 'password' || f === 'password2' || f === 'code'){
        authValidateField(f, true);
        if((f === 'username' || f === 'email' || f === 'password' || f === 'code') && !authVal('auth-' + f).trim()) authSetErr(f, authUI.errors[f] || '请填写该项');
      }
      if((authUI.errors || {})[f]){ ok = false; if(!first) first = f; }
    });
    if(first){
      const idMap = { identifier: 'auth-identifier', username: 'auth-username', email: 'auth-email', password: 'auth-password', password2: 'auth-password2', code: 'auth-code', agree: 'auth-agree' };
      const el = authGateEl.querySelector('#' + idMap[first]);
      if(el) setTimeout(() => { try { el.focus(); } catch(e){} }, 20);
    }
    return ok;
  }

  async function handleAuthResult(r){
    if(r && r.ok){
      let note = '';
      if(r.mode === 'uploadedLocal') note = '已将本机数据同步到新账号';
      else if(r.mode === 'merged') note = '已合并本机与云端数据' + (r.conflicts && r.conflicts.length ? '（' + r.conflicts[0] + '）' : '');
      else if(r.mode === 'overwroteCloud') note = '已用本机数据更新云端';
      else if(r.mode === 'usedCloud') note = '已载入云端数据';
      if(note){ try { sessionStorage.setItem('bolog-flash', note); } catch(e){} }
      location.reload();
      return;
    }
    if(!authUI) openAuthGate('login', {});
    const m = authUI.mode, code = r && r.code;
    if(m === 'login'){
      if(code === 'INVALID_CREDENTIALS'){ authSetErr('password', (r && r.error) || '账号或密码不正确'); return; }
      authBanner(authErrorText(r), 'err'); return;
    }
    if(m === 'register'){
      if(code === 'USERNAME_TAKEN' || code === 'USERNAME_INVALID'){ authSetErr('username', (r && r.error) || '用户名不可用'); return; }
      if(code === 'EMAIL_TAKEN' || code === 'INVALID_EMAIL'){ authSetErr('email', (r && r.error) || '邮箱不可用'); return; }
      if(code === 'WEAK_PASSWORD'){ authSetErr('password', (r && r.error) || '密码不符合要求'); return; }
      if(code === 'CODE_INVALID'){ authSetErr('code', (r && r.error) || '验证码不正确或已过期，请重新获取'); return; }
      if(code === 'AGREE_REQUIRED'){ authSetErr('agree', (r && r.error) || '请先同意协议'); return; }
      authBanner(authErrorText(r), 'err'); return;
    }
    authBanner(authErrorText(r), 'err');
  }

  function askMergeDialog(localS, remoteS){
    localS = localS || {}; remoteS = remoteS || {};
    const desc = s => '有 ' + (s.items || 0) + ' 个事项、' + (s.logs || 0) + ' 条记录' +
      ((s.anniversaries || 0) ? '、' + s.anniversaries + ' 个日子' : '') +
      ((s.recurring || 0) ? '、' + s.recurring + ' 个周期账单' : '') +
      ((s.reminders || 0) ? '、' + s.reminders + ' 条提醒' : '');
    return new Promise(resolve => {
      const root = document.getElementById('overlay-root');
      let settled = false;
      const done = v => { if(settled) return; settled = true; root.innerHTML = ''; keyHandler = null; resolve(v); };
      root.innerHTML =
        '<div class="overlay"><div class="modal merge-modal" style="max-width:450px">' +
          '<div class="modal-head"><h3>本机与云端都有数据</h3><button class="x-btn" id="mg-x">×</button></div>' +
          '<p class="dialog-text">登录成功，但这台电脑上还有未登录时记的数据，账号云端也已有数据。请选择怎么处理：</p>' +
          '<div class="merge-info">' +
            '<div><b>本机数据</b><span>' + esc(desc(localS)) + '</span></div>' +
            '<div><b>云端数据</b><span>' + esc(desc(remoteS)) + '</span></div>' +
          '</div>' +
          '<div class="merge-actions">' +
            '<button type="button" class="btn btn-primary merge-main" id="mg-merge"><b>合并两边数据（推荐）</b><span>两边内容都保留；同一条两边都改过时保留较新的版本</span></button>' +
            '<div class="merge-split"><button type="button" class="btn btn-soft" id="mg-cloud">只用云端数据</button><button type="button" class="btn btn-soft" id="mg-local">只用本机数据</button></div>' +
          '</div>' +
          '<p class="hint-line">确认前不会改动任何数据；本机未登录空间的数据始终原样保留，不受影响。</p>' +
          '<div class="modal-foot"><button type="button" class="btn btn-soft" id="mg-cancel">取消登录</button></div>' +
        '</div></div>';
      const ov = root.firstElementChild;
      ov.addEventListener('mousedown', e => { if(e.target === ov) done(null); });
      ov.querySelector('#mg-x').addEventListener('click', () => done(null));
      ov.querySelector('#mg-cancel').addEventListener('click', () => done(null));
      ov.querySelector('#mg-merge').addEventListener('click', () => done('merge'));
      ov.querySelector('#mg-cloud').addEventListener('click', () => done('cloud'));
      ov.querySelector('#mg-local').addEventListener('click', () => done('local'));
      keyHandler = e => { if(e.key === 'Escape') done(null); };
    });
  }

  async function authSubmitLogin(identifier, password){
    authSetBusy(true);
    const relogin = !!(authUI && authUI.relogin);
    let r = await authCall(() => relogin ? api.authRelogin({identifier, password}) : api.authLogin({identifier, password, mode: ''}));
    if(authUI) authSetBusy(false);
    if(r && r.code === 'MERGE_REQUIRED'){
      const choice = await askMergeDialog(r.localSummary, r.remoteSummary);
      if(!choice){ if(authUI) authBanner('已取消登录，本机数据未改动', 'info'); return; }
      if(authUI) authSetBusy(true);
      r = await authCall(() => api.authLogin({identifier, password, mode: choice}));
      if(authUI) authSetBusy(false);
    }
    await handleAuthResult(r);
  }

  async function authSubmit(){
    if(!authUI || authUI.busy) return;
    authBanner('');
    if(!authValidateAll()) return;
    const mode = authUI.mode;
    if(mode === 'login'){
      const identifier = authVal('auth-identifier').trim(), password = authVal('auth-password');
      authUI.identifier = identifier;
      await authSubmitLogin(identifier, password);
      return;
    }
    if(mode === 'register'){
      const username = authVal('auth-username').trim(), email = A.normEmail(authVal('auth-email'));
      const password = authVal('auth-password'), code = authVal('auth-code').replace(/\D/g, '');
      authUI.username = username; authUI.email = email;
      authSetBusy(true);
      let r = await authCall(() => api.authRegister({ username, password, email, code, agree: true, mode: '' }));
      if(authUI) authSetBusy(false);
      await handleAuthResult(r);
      return;
    }
    if(mode === 'forgot'){
      const email = A.normEmail(authVal('auth-email'));
      authSetBusy(true);
      const r = await authCall(() => api.authForgot({ email }));
      if(authUI) authSetBusy(false);
      if(r && r.ok){
        openAuthGate('reset', { email, banner: r.message || '如果该邮箱已注册，重置验证码已发送，请查收邮箱', bannerKind: 'ok' });
        const btn = authGateEl.querySelector('#auth-resend-reset');
        if(btn) startAuthCooldown(btn, 60);
        return;
      }
      if(r && r.code === 'INVALID_EMAIL'){ authSetErr('email', r.error || '邮箱格式不正确'); return; }
      authBanner(authErrorText(r), 'err');
      return;
    }
    if(mode === 'reset'){
      const email = A.normEmail(authUI.email || ''), code = authVal('auth-code').replace(/\D/g, ''), password = authVal('auth-password');
      authSetBusy(true);
      const r = await authCall(() => api.authReset({ email, code, newPassword: password }));
      if(authUI) authSetBusy(false);
      if(r && r.ok){ openAuthGate('login', { identifier: email, banner: '密码已重置，请用新密码登录', bannerKind: 'ok' }); return; }
      if(r && r.code === 'WEAK_PASSWORD'){ authSetErr('password', r.error || '密码不符合要求'); return; }
      if(r && r.code === 'CODE_INVALID'){ authSetErr('code', r.error || '验证码不正确或已过期，请重新获取'); return; }
      authBanner(authErrorText(r), 'err');
      return;
    }
  }

  async function sendRegisterCode(btn){
    if(!authUI || authUI.busy) return;
    authBanner('');
    // 发送验证码只校验邮箱：用户名、密码可以稍后再填，提交注册时再统一校验
    authUI.touched.email = true;
    if(!authValidateField('email', true)) return;
    const email = A.normEmail(authVal('auth-email'));
    authUI.email = email;
    authSetBusy(true);
    if(btn) btn.disabled = true;
    const r = await authCall(() => api.registerCode({ email }));
    if(authUI) authSetBusy(false);
    if(r && r.ok){
      authBanner(r.message || '验证码已发送，请查收邮箱', 'ok');
      startAuthCooldown(btn, r.cooldown || 60);
      const codeEl = authGateEl.querySelector('#auth-code');
      if(codeEl) setTimeout(() => { try { codeEl.focus(); } catch(e){} }, 30);
      return;
    }
    const code = r && r.code;
    if(code === 'CODE_COOLDOWN'){
      authBanner((r && r.error) || '验证码已发送，请 60 秒后再试', 'info');
      startAuthCooldown(btn, 60);
      return;
    }
    if(btn) btn.disabled = false;
    if(code === 'EMAIL_TAKEN' || code === 'INVALID_EMAIL') authSetErr('email', (r && r.error) || '邮箱不可用');
    else authBanner(authErrorText(r), 'err');
  }

  async function resendResetCode(btn){
    if(!authUI || authUI.busy) return;
    const email = A.normEmail(authUI.email || '');
    if(!email){ authBanner('请返回重新填写邮箱', 'err'); return; }
    authSetBusy(true);
    const r = await authCall(() => api.authForgot({ email }));
    if(authUI) authSetBusy(false);
    if(r && r.ok){
      authBanner(r.message || '如果该邮箱已注册，重置验证码已发送，请查收邮箱', 'ok');
      startAuthCooldown(btn, 60);
      return;
    }
    if(r && r.code === 'CODE_COOLDOWN'){ authBanner((r && r.error) || '验证码已发送，请 60 秒后再试', 'info'); startAuthCooldown(btn, 60); return; }
    authBanner(authErrorText(r), 'err');
  }

  authGateEl.addEventListener('click', e => {
    const ext = e.target.closest('[data-external]');
    if(ext){ api.openExternal({ url: ext.dataset.external }); return; }
    if(e.target.closest('[data-auth-close]')){ closeAuthGate(); return; }
    const go = e.target.closest('[data-auth-go]');
    if(go){
      const target = go.dataset.authGo;
      const keep = {};
      if(authUI){
        keep.identifier = authUI.identifier || (authVal('auth-identifier') || '').trim();
        keep.username = (authVal('auth-username') || '').trim();
        keep.email = (authVal('auth-email') || '').trim() || authUI.email || '';
      }
      openAuthGate(target, keep);
      return;
    }
    const act = e.target.closest('[data-auth-action]');
    if(act){
      if(act.dataset.authAction === 'send-register-code') sendRegisterCode(act);
      else if(act.dataset.authAction === 'resend-reset') resendResetCode(act);
    }
  });
  authGateEl.addEventListener('submit', e => {
    if(e.target && e.target.id === 'auth-form'){ e.preventDefault(); authSubmit(); }
  });
  authGateEl.addEventListener('input', e => {
    const t = e.target; if(!t || !t.dataset) return;
    if(t.id === 'auth-code'){ t.value = t.value.replace(/\D/g, '').slice(0, 6); }
    const f = t.dataset.field; if(!f) return;
    if(f === 'identifier') authUI.identifier = t.value;
    if(f === 'username') authUI.username = t.value;
    if(f === 'email') authUI.email = t.value;
    if(f === 'password') authUpdateRules(t.value);
    if(authUI.touched[f] || (authUI.errors && authUI.errors[f])) authValidateField(f, false);
    if(f === 'password' && authUI.touched.password2 && authVal('auth-password2')) authValidateField('password2', false);
  });
  authGateEl.addEventListener('change', e => {
    const t = e.target; if(!t || !t.dataset) return;
    if(t.id === 'auth-agree'){ authUI.agree = !!t.checked; authUI.touched.agree = true; authValidateField('agree', true); }
    else if(t.dataset.field === 'password' || t.dataset.field === 'password2' || t.dataset.field === 'code'){ authUI.touched[t.dataset.field] = true; authValidateField(t.dataset.field, false); }
  });
  authGateEl.addEventListener('focusout', e => {
    const t = e.target; if(!t || !t.dataset || !t.dataset.field) return;
    const f = t.dataset.field;
    if(f === 'agree') return;
    authUI.touched[f] = true;
    // 失焦时只校验已填写内容的格式；留空的必填项在提交时统一提示
    authValidateField(f, false);
  });


  // 头像文件选择（只注册一次；元素随个人信息页重绘时通过事件委托生效）
  document.addEventListener('change', e => {
    const t = e.target;
    if(t && t.id === 'avatar-file' && t.files && t.files[0]) uploadAvatarFromFile(t.files[0]);
  });

  /* ---------- 退出登录 / 注销账号 ---------- */
  async function openLogoutDialog(){
    if(!loggedIn()) return;
    if(syncBusy){ toast('正在同步，请稍候再试'); return; }
    let r = null;
    try { r = await api.authLogout({ force: false }); } catch(e){ r = { ok:false, code:'NETWORK', error:String(e && e.message || e) }; }
    if(r && r.ok){ finishLogout(); return; }
    if(r && r.code === 'PENDING_SYNC'){
      confirmDialog({
        title: '还有改动没有保存到云端',
        text: '当前网络不可用，最近的改动还没有保存成功。现在退出，这些未保存的改动会丢失。',
        okText: '仍然退出', cancelText: '先不退出', danger: true,
        onOk: async () => {
          let r2 = null;
          try { r2 = await api.authLogout({ force: true }); } catch(e){ r2 = { ok:false, error:String(e && e.message || e) }; }
          if(r2 && r2.ok) finishLogout(); else infoDialog('退出失败：' + authErrorText(r2));
        }
      });
      return;
    }
    infoDialog('退出登录失败：' + authErrorText(r));
  }
  function finishLogout(){
    try { sessionStorage.setItem('bolog-flash', '已退出登录'); } catch(e){}
    location.reload();
  }

  function openDeleteAccountDialog(){
    if(!loggedIn()) return;
    const { overlay, close } = openOverlay(
      '<div class="overlay"><div class="modal" style="max-width:420px">' +
        '<div class="modal-head"><h3>注销账号</h3><button class="x-btn" data-close>×</button></div>' +
        '<p class="dialog-text">将<b>永久删除</b>云端数据、登录设备与账号，无法恢复。<br>请输入登录密码确认：</p>' +
        '<div class="field" style="margin-bottom:0"><label>登录密码</label><input id="da-password" class="input" type="password" autocomplete="current-password" placeholder="输入登录密码"></div>' +
        '<div class="auth-err" id="da-err"></div>' +
        '<div class="modal-foot"><button class="btn btn-soft" data-close>取消</button><button class="btn btn-danger" id="da-ok">确认注销</button></div>' +
      '</div></div>');
    const btn = overlay.querySelector('#da-ok');
    const inp = overlay.querySelector('#da-password');
    const errEl = overlay.querySelector('#da-err');
    keyHandler = e => { if(e.key === 'Escape') close(); };
    inp.focus();
    btn.addEventListener('click', async () => {
      const pw = inp.value;
      if(!pw){ errEl.textContent = '请输入登录密码'; errEl.classList.add('show'); inp.classList.add('invalid'); return; }
      btn.disabled = true; btn.textContent = '注销中…';
      let r = null;
      try { r = await api.accountDelete({ password: pw }); } catch(e){ r = { ok:false, code:'NETWORK', error:String(e && e.message || e) }; }
      btn.disabled = false; btn.textContent = '确认注销';
      if(r && r.ok){
        close();
        try { sessionStorage.setItem('bolog-flash', '账号已注销'); } catch(e){}
        location.reload();
        return;
      }
      errEl.textContent = authErrorText(r); errEl.classList.add('show'); inp.classList.add('invalid');
    });
    inp.addEventListener('keydown', e => { if(e.key === 'Enter'){ e.preventDefault(); btn.click(); } });
  }

  /* ---------- 个人信息页 ---------- */
  function renderProfile(){
    const u = authUser();
    const st = appSync || {};
    const badge = A.syncBadge(st);
    const joined = u.createdAt ? fmtDate(new Date(u.createdAt)) : '';
    mainEl.innerHTML =
      '<div class="page">' +
        '<header class="topbar"><div><h1>个人信息</h1><p class="sub">账号资料、安全与登录设备</p></div>' +
          '<div class="topbar-actions"><button class="btn btn-soft btn-sm" data-action="open-settings">设置</button></div></header>' +
        '<div class="set-grid">' +
          '<section class="set-card">' +
            '<h3>个人资料</h3>' +
            '<div class="profile-head">' +
              avatarHtml(u, 'pf-avatar') +
              '<div class="profile-id">' +
                '<div class="pf-name">' + esc(u.username || '') + '</div>' +
                '<div class="pf-tags"><span class="plan-badge">' + esc(planLabel(u.plan)) + '</span>' +
                  (joined ? '<span class="pf-joined">' + esc(joined) + ' 加入</span>' : '') + '</div>' +
              '</div>' +
              '<div class="profile-actions">' +
                '<button class="btn btn-soft btn-sm" data-action="change-avatar">更换头像</button>' +
                (u.avatarUrl ? '<button class="btn btn-soft btn-sm" data-action="reset-avatar">恢复默认</button>' : '') +
              '</div>' +
            '</div>' +
            '<input type="file" id="avatar-file" accept="image/png,image/jpeg" hidden>' +
            '<div class="pf-list">' +
              '<div class="pf-row"><div class="pf-k">用户名</div><div class="pf-v">' + esc(u.username || '') + '</div><div class="pf-act"><button class="btn btn-soft btn-sm" data-action="edit-username">修改</button></div></div>' +
              '<div class="pf-row"><div class="pf-k">用户 ID</div><div class="pf-v"><span class="mono">' + esc(u.id || '') + '</span></div><div class="pf-act"><button class="btn btn-soft btn-sm" data-action="copy-uid">复制</button></div></div>' +
              '<div class="pf-row"><div class="pf-k">会员等级</div><div class="pf-v"><span class="plan-badge">' + esc(planLabel(u.plan)) + '</span><span class="pf-note">更多等级后续开放</span></div><div class="pf-act"></div></div>' +
            '</div>' +
          '</section>' +
          '<section class="set-card">' +
            '<h3>账号与安全</h3>' +
            '<div class="pf-list">' +
              '<div class="pf-row"><div class="pf-k">邮箱</div><div class="pf-v">' + esc(u.email || '—') + ' <span class="badge ok">已验证</span></div><div class="pf-act"><button class="btn btn-soft btn-sm" data-action="edit-email">更换邮箱</button></div></div>' +
              '<div class="pf-row"><div class="pf-k">登录密码</div><div class="pf-v">已设置<span class="pf-note">修改后其它设备会自动退出登录</span></div><div class="pf-act"><button class="btn btn-soft btn-sm" data-action="change-password">修改密码</button></div></div>' +
              '<div class="pf-row"><div class="pf-k">云同步</div><div class="pf-v"><span class="su-dot' + (badge.dot === 'ok' ? ' ok' : (badge.dot === 'warn' ? ' warn' : '')) + '" id="pf-sync-dot"></span><span id="pf-sync-text">' + esc(badge.text + (badge.sub ? ' · ' + badge.sub : '')) + '</span></div><div class="pf-act"><button class="btn btn-soft btn-sm" data-action="sync-now">立即同步</button></div></div>' +
              '<div class="pf-row pf-row-top"><div class="pf-k">登录设备</div><div class="pf-v"><div class="device-list" id="device-list">' + devicesHtml(profileDevices, devicesLoading) + '</div></div></div>' +
            '</div>' +
            '<div class="pf-danger">' +
              '<button class="btn btn-soft btn-sm" data-action="logout">退出登录</button>' +
              '<button class="btn btn-soft btn-sm danger" data-action="delete-account">注销账号</button>' +
            '</div>' +
          '</section>' +
        '</div>' +
      '</div>';
    loadDevices();
  }
  function devicesHtml(list, loading){
    if(loading) return '<div class="dev-empty">正在读取设备…</div>';
    if(!list || !list.length) return '<div class="dev-empty">暂无设备信息</div>';
    return list.map(d =>
      '<div class="dev-item"><div class="dev-info"><b>' + esc(d.name || 'Windows 设备') + (d.current ? ' <span class="badge">本机</span>' : '') + '</b>' +
      '<span>最近活动 ' + esc(fmtDateTime(d.lastSeenAt || d.createdAt || 0)) + '</span></div>' +
      (d.current ? '' : '<button class="btn btn-soft btn-sm" data-action="revoke-device" data-id="' + esc(d.id) + '">下线</button>') + '</div>'
    ).join('');
  }
  async function loadDevices(){
    if(!loggedIn() || !authInfo.sessionValid) { devicesLoading = false; profileDevices = []; const el = document.getElementById('device-list'); if(el) el.innerHTML = devicesHtml([], false); return; }
    devicesLoading = true;
    const box = document.getElementById('device-list');
    if(box) box.innerHTML = devicesHtml(null, true);
    let r = null;
    try { r = await api.listDevices(); } catch(e){ r = null; }
    devicesLoading = false;
    profileDevices = (r && r.ok && Array.isArray(r.devices)) ? r.devices : [];
    const el = document.getElementById('device-list');
    if(el) el.innerHTML = devicesHtml(profileDevices, false);
  }
  async function revokeDevice(id){
    if(!id) return;
    let r = null;
    try { r = await api.revokeDevice({ id }); } catch(e){ r = null; }
    if(r && r.ok){ toast('该设备已下线'); loadDevices(); }
    else infoDialog('操作失败：' + authErrorText(r));
  }
  function applyUserUpdate(user){
    if(!user) return;
    authInfo = Object.assign({}, authInfo || {}, { user: Object.assign({}, authUser(), user) });
    if(appSync) appSync.user = authInfo.user;
    renderSideUser(); renderUserMenu();
    if(ui && ui.page === 'profile') renderProfile();
  }
  function copyUid(){
    const id = authUser().id || '';
    if(!id) return;
    const done = () => toast('已复制用户 ID');
    try {
      if(navigator.clipboard && navigator.clipboard.writeText){ navigator.clipboard.writeText(id).then(done).catch(() => { fallback(); }); return; }
    } catch(e){}
    fallback();
    function fallback(){
      try {
        const ta = document.createElement('textarea'); ta.value = id; ta.style.position = 'fixed'; ta.style.opacity = '0';
        document.body.appendChild(ta); ta.select(); document.execCommand('copy'); document.body.removeChild(ta); done();
      } catch(e){ toast('复制失败，请手动选择复制'); }
    }
  }
  function simpleFieldModal(opt){
    const { overlay, close } = openOverlay(
      '<div class="overlay"><div class="modal" style="max-width:' + (opt.width || 400) + 'px">' +
        '<div class="modal-head"><h3>' + esc(opt.title) + '</h3><button class="x-btn" data-close>×</button></div>' +
        (opt.desc ? '<p class="dialog-text">' + opt.desc + '</p>' : '') +
        opt.fieldsHtml +
        '<div class="form-err" id="fm-err"></div>' +
        '<div class="modal-foot"><button class="btn btn-soft" data-close>' + esc(opt.cancelText || '取消') + '</button>' +
        '<button class="btn btn-primary" id="fm-ok">' + esc(opt.okText || '保存') + '</button></div>' +
      '</div></div>');
    const errEl = overlay.querySelector('#fm-err');
    const okBtn = overlay.querySelector('#fm-ok');
    const setErr = m => { errEl.textContent = m || ''; errEl.classList.toggle('show', !!m); };
    okBtn.addEventListener('click', async () => {
      setErr('');
      const vals = {};
      overlay.querySelectorAll('[data-fm]').forEach(el => { vals[el.dataset.fm] = el.value; });
      okBtn.disabled = true;
      const oldText = okBtn.textContent; okBtn.textContent = '提交中…';
      let r = null;
      try { r = await opt.submit(vals, m => { setErr(m); }); } catch(e){ r = { ok:false, error:String(e && e.message || e) }; }
      okBtn.disabled = false; okBtn.textContent = oldText;
      if(r && r.ok){ close(); if(opt.onOk) opt.onOk(r); return; }
      if(r && r.__inline){ return; }
      setErr(authErrorText(r));
    });
    overlay.querySelectorAll('[data-fm]').forEach((el, i) => {
      el.addEventListener('keydown', e => { if(e.key === 'Enter'){ e.preventDefault(); okBtn.click(); } });
      if(i === 0) setTimeout(() => { try { el.focus(); } catch(e){} }, 40);
    });
    keyHandler = e => { if(e.key === 'Escape') close(); };
    return { overlay, close };
  }
  function openUsernameDialog(){
    const u = authUser();
    simpleFieldModal({
      title: '修改用户名', desc: '用户名用于登录，也是别人看到的名字（3–20 位字母、数字或下划线）。',
      fieldsHtml:
        '<div class="field"><label>新用户名</label><input class="input" data-fm="username" maxlength="20" autocomplete="off" value="' + esc(u.username || '') + '"></div>' +
        '<div class="field"><label>当前密码（确认是本人操作）</label><input class="input" data-fm="password" type="password" autocomplete="current-password" maxlength="128" placeholder="输入当前密码"></div>',
      okText: '保存',
      submit: async (v, setErr) => {
        const name = (v.username || '').trim();
        const msg = A.usernameError(name);
        if(msg){ return { __inline: true, __err: setErr(msg) }; }
        if(!v.password){ return { __inline: true, __err: setErr('请输入当前密码') }; }
        const r = await authCall(() => api.changeUsername({ username: name, password: v.password }));
        if(!r || !r.ok) return r;
        return r;
      },
      onOk: r => {
        applyUserUpdate(r.user);
        if(r.user && r.user.username !== u.username) toast('用户名已修改为「' + r.user.username + '」');
        else toast('用户名已保存');
      }
    });
  }
  function openPasswordDialog(){
    simpleFieldModal({
      title: '修改密码', desc: '修改成功后，其它设备上的登录会自动下线，当前设备保持登录。',
      fieldsHtml:
        '<div class="field"><label>当前密码</label><input class="input" data-fm="old" type="password" autocomplete="current-password" maxlength="128" placeholder="输入当前密码"></div>' +
        '<div class="field"><label>新密码</label><input class="input" data-fm="new1" type="password" autocomplete="new-password" maxlength="128" placeholder="至少 8 位，含字母和数字"></div>' +
        '<div class="field"><label>确认新密码</label><input class="input" data-fm="new2" type="password" autocomplete="new-password" maxlength="128" placeholder="再输入一次新密码"></div>',
      okText: '修改密码',
      submit: async (v, setErr) => {
        if(!v.old) return { __inline: true, __err: setErr('请输入当前密码') };
        const msg = A.passwordError(v.new1 || '');
        if(msg) return { __inline: true, __err: setErr(msg) };
        if(v.new1 !== v.new2) return { __inline: true, __err: setErr('两次输入的新密码不一致') };
        return await authCall(() => api.changePassword({ oldPassword: v.old, newPassword: v.new1 }));
      },
      onOk: () => { toast('密码已修改，其它设备已退出登录'); loadDevices(); }
    });
  }
  function openEmailDialog(step, emailVal){
    step = step || 1;
    if(step === 1){
      simpleFieldModal({
        title: '更换邮箱', desc: '新邮箱用于登录、找回密码和接收通知，需要验证码确认。当前邮箱：' + esc(authUser().email || '—'),
        fieldsHtml: '<div class="field"><label>新邮箱</label><input class="input" data-fm="email" type="email" maxlength="254" autocomplete="email" placeholder="name@example.com"></div>',
        okText: '发送验证码',
        submit: async (v, setErr) => {
          const em = A.normEmail(v.email || '');
          const msg = A.emailError(em);
          if(!em || msg){ return { __inline: true, __err: setErr(msg || '请填写新邮箱') }; }
          const r = await authCall(() => api.emailCode({ email: em }));
          if(!r || !r.ok) return r;
          return Object.assign({}, r, { __step2: true, __email: em });
        },
        onOk: r => {
          if(r && r.__step2){ openEmailDialog(2, r.__email); toast('验证码已发送至新邮箱'); }
        }
      });
      return;
    }
    const cooldown = { active: true };
    const { overlay, close } = openOverlay(
      '<div class="overlay"><div class="modal" style="max-width:400px">' +
        '<div class="modal-head"><h3>验证新邮箱</h3><button class="x-btn" data-close>×</button></div>' +
        '<p class="dialog-text">验证码已发送到 <b>' + esc(emailVal) + '</b>，10 分钟内有效。</p>' +
        '<div class="field"><label>6 位验证码</label><div class="auth-code-row"><input class="input" id="ec-code" inputmode="numeric" maxlength="6" autocomplete="one-time-code" placeholder="6 位数字">' +
          '<button type="button" class="btn btn-soft auth-send-btn" id="ec-resend">重新发送</button></div></div>' +
        '<div class="form-err" id="ec-err"></div>' +
        '<div class="modal-foot"><button class="btn btn-soft" data-close>取消</button><button class="btn btn-primary" id="ec-ok">确认更换</button></div>' +
      '</div></div>');
    const codeEl = overlay.querySelector('#ec-code');
    const errEl = overlay.querySelector('#ec-err');
    const okBtn = overlay.querySelector('#ec-ok');
    const resendBtn = overlay.querySelector('#ec-resend');
    const setErr = m => { errEl.textContent = m || ''; errEl.classList.toggle('show', !!m); };
    let left = 60;
    resendBtn.disabled = true;
    const orig = resendBtn.textContent;
    const timer = setInterval(() => {
      left--;
      if(left <= 0 || !document.body.contains(resendBtn)){ clearInterval(timer); if(document.body.contains(resendBtn)){ resendBtn.disabled = false; resendBtn.textContent = orig; } return; }
      resendBtn.textContent = orig + '（' + left + 's）';
    }, 1000);
    const stopTimer = () => clearInterval(timer);
    resendBtn.addEventListener('click', async () => {
      resendBtn.disabled = true;
      const r = await authCall(() => api.emailCode({ email: emailVal }));
      if(r && r.ok){ toast('验证码已重新发送'); startAuthCooldown(resendBtn, 60); }
      else { resendBtn.disabled = false; setErr(authErrorText(r)); }
    });
    okBtn.addEventListener('click', async () => {
      setErr('');
      const code = codeEl.value.replace(/\D/g, '');
      if(!code || !/^\d{6}$/.test(code)){ setErr('请输入 6 位数字验证码'); return; }
      okBtn.disabled = true; const t0 = okBtn.textContent; okBtn.textContent = '提交中…';
      let r = null;
      try { r = await authCall(() => api.changeEmail({ email: emailVal, code })); } catch(e){ r = { ok:false, error:String(e && e.message || e) }; }
      okBtn.disabled = false; okBtn.textContent = t0;
      if(r && r.ok){
        stopTimer(); close();
        applyUserUpdate(r.user);
        toast('邮箱已更换为 ' + emailVal);
        return;
      }
      setErr(authErrorText(r));
    });
    codeEl.addEventListener('input', () => { codeEl.value = codeEl.value.replace(/\D/g, '').slice(0, 6); });
    codeEl.addEventListener('keydown', e => { if(e.key === 'Enter'){ e.preventDefault(); okBtn.click(); } });
    setTimeout(() => { try { codeEl.focus(); } catch(e){} }, 40);
    keyHandler = e => { if(e.key === 'Escape'){ stopTimer(); close(); } };
  }

  function fileToAvatarDataURL(file){
    return new Promise((resolve, reject) => {
      if(!/^image\/(png|jpeg)$/.test(file.type || '')){ reject(new Error('仅支持 PNG 或 JPG 图片')); return; }
      if(file.size > 8 * 1024 * 1024){ reject(new Error('图片不能超过 8MB')); return; }
      const fr = new FileReader();
      fr.onerror = () => reject(new Error('读取图片失败'));
      fr.onload = () => {
        const img = new Image();
        img.onerror = () => reject(new Error('图片无法解析，请换一张'));
        img.onload = () => {
          try {
            const S = 256;
            const cv = document.createElement('canvas'); cv.width = S; cv.height = S;
            const ctx = cv.getContext('2d');
            const side = Math.min(img.width, img.height);
            const sx = Math.floor((img.width - side) / 2), sy = Math.floor((img.height - side) / 2);
            ctx.drawImage(img, sx, sy, side, side, 0, 0, S, S);
            resolve(cv.toDataURL('image/png'));
          } catch(e){ reject(new Error('处理图片失败')); }
        };
        img.src = fr.result;
      };
      fr.readAsDataURL(file);
    });
  }
  async function uploadAvatarFromFile(file){
    if(!file) return;
    toast('正在处理头像…');
    let dataUrl = '';
    try { dataUrl = await fileToAvatarDataURL(file); }
    catch(e){ infoDialog(e && e.message ? e.message : '处理图片失败'); return; }
    let r = null;
    try { r = await authCall(() => api.uploadAvatar({ data: dataUrl })); } catch(e){ r = null; }
    if(r && r.ok){ applyUserUpdate(r.user); toast('头像已更新'); }
    else infoDialog('头像上传失败：' + authErrorText(r));
  }
  async function resetAvatar(){
    let r = null;
    try { r = await authCall(() => api.removeAvatar()); } catch(e){ r = null; }
    if(r && r.ok){ applyUserUpdate(r.user); toast('已恢复默认头像'); }
    else infoDialog('操作失败：' + authErrorText(r));
  }

  /* ================= 在线版：自动更新 ================= */
  function showBusyDialog(text){
    const root = document.getElementById('overlay-root');
    root.innerHTML = '<div class="overlay"><div class="modal busy-modal"><div class="spin"></div><p class="dialog-text" style="margin:0">' + esc(text) + '</p></div></div>';
    keyHandler = e => { e.preventDefault(); };
  }
  function closeBusyDialog(){
    const root = document.getElementById('overlay-root');
    const el = root.firstElementChild;
    if(el && el.querySelector('.busy-modal')){ root.innerHTML = ''; keyHandler = null; }
  }
  function showUpdateProgress(){
    const root = document.getElementById('overlay-root');
    root.innerHTML =
      '<div class="overlay"><div class="modal upd-modal" style="max-width:420px">' +
        '<div class="modal-head"><h3>正在更新 BoLog</h3></div>' +
        '<div class="upd-desc" id="upd-desc">正在检查版本…</div>' +
        '<div class="upd-bar"><div class="upd-fill" id="upd-fill"></div></div>' +
        '<div class="upd-meta"><span id="upd-phase">检查版本</span><span id="upd-pct"></span></div>' +
        '<div class="upd-size" id="upd-size"></div>' +
        '<div class="modal-foot upd-foot"><span class="upd-hint" id="upd-hint">下载完成后会自动校验并安装，期间请勿关闭 BoLog。</span></div>' +
      '</div></div>';
    keyHandler = e => { if(e.key === 'Escape') e.preventDefault(); };
    const $ = id => document.getElementById(id);
    const els = { desc:$('upd-desc'), fill:$('upd-fill'), phase:$('upd-phase'), pct:$('upd-pct'), size:$('upd-size'), hint:$('upd-hint') };
    const fmtMB = n => (Math.round(Number(n || 0) / 1048576 * 10) / 10).toFixed(1);
    return {
      apply(p){
        if(!p || !els.desc) return;
        const phase = p.phase || '';
        if(phase === 'checking' || phase === 'starting'){
          els.fill.classList.add('indet');
          els.fill.style.width = '';
          els.pct.textContent = '';
        } else {
          els.fill.classList.remove('indet');
          let pct = typeof p.percent === 'number' ? p.percent : 0;
          if(phase === 'verifying' || phase === 'installing' || phase === 'done') pct = 100;
          pct = Math.max(0, Math.min(100, pct));
          els.fill.style.width = pct + '%';
          els.pct.textContent = pct + '%';
        }
        if(p.message) els.desc.textContent = p.message;
        if(phase === 'checking'){ els.phase.textContent = '检查版本'; els.size.textContent = ''; }
        else if(phase === 'downloading'){
          els.phase.textContent = '下载中';
          els.size.textContent = p.total > 0 ? fmtMB(p.done) + ' MB / ' + fmtMB(p.total) + ' MB' : fmtMB(p.done) + ' MB';
        }
        else if(phase === 'verifying'){ els.phase.textContent = '校验更新包'; els.size.textContent = ''; }
        else if(phase === 'installing'){ els.phase.textContent = '准备安装'; els.size.textContent = ''; }
        else if(phase === 'starting'){ els.phase.textContent = '启动更新程序'; els.size.textContent = ''; }
      },
      final(text, hint){
        if(!els.desc) return;
        els.fill.classList.remove('indet');
        els.fill.style.width = '100%';
        els.pct.textContent = '100%';
        els.desc.textContent = text;
        els.phase.textContent = '安装中';
        els.size.textContent = '';
        if(hint) els.hint.textContent = hint;
      },
      fail(text){
        if(!els.desc) return;
        els.fill.classList.add('fail');
        els.fill.classList.remove('indet');
        els.desc.textContent = text;
        els.phase.textContent = '更新失败';
      },
      close(){
        const el = root.firstElementChild;
        if(el && el.querySelector('.upd-modal')){ root.innerHTML = ''; keyHandler = null; }
      }
    };
  }
  async function runInstallUpdate(){
    if(updateInstalling) return;
    updateInstalling = true;
    const modal = showUpdateProgress();
    let stopped = false;
    const poll = async () => {
      if(stopped) return;
      let p = null;
      try { p = await api.updateProgress(); } catch(e){ p = null; }
      if(stopped) return;
      modal.apply(p);
      pollTimer = setTimeout(poll, 160);
    };
    poll();
    let r = null;
    try { r = await api.installUpdate(); }
    catch(e){ r = { ok:false, error:String(e && e.message || e) }; }
    stopped = true;
    if(pollTimer){ clearTimeout(pollTimer); pollTimer = null; }
    updateInstalling = false;
    if(r && r.ok && r.dryRun){
      modal.close();
      infoDialog('更新包已下载并校验通过：' + (r.path || ''));
      return;
    }
    if(r && r.ok && r.restarting){
      modal.final('下载完成，正在安装新版本 v' + (r.version || '') + '…', 'BoLog 会自动关闭并重新打开，请稍候；若长时间未打开，可到 data/updates 目录手动运行安装包。');
      return;
    }
    const err = (r && r.error) || '未知错误';
    modal.fail('更新失败：' + err);
    setTimeout(() => { modal.close(); infoDialog('更新失败：' + err); }, 500);
  }

  function updateTimeLabel(){
    if(!updateState || !updateState.checkedAt) return '';
    const d = new Date(updateState.checkedAt);
    if(isNaN(d.getTime())) return '';
    return pad(d.getHours()) + ':' + pad(d.getMinutes());
  }
  function updateRowHtml(){
    const st = updateState || { status:'idle' };
    const checking = updateChecking || st.status === 'checking';
    let line = '启动时自动检查，有新版本会在左下角提示';
    let badge = '';
    let descCls = '';
    if(checking){
      line = '正在检查更新…';
    } else if(st.status === 'available'){
      line = '发现新版本 v' + st.latest + '（' + updateTimeLabel() + ' 检查）';
      badge = ' <span class="badge">有新版本</span>';
    } else if(st.status === 'latest'){
      line = '已是最新版本' + (updateTimeLabel() ? '（' + updateTimeLabel() + ' 检查）' : '');
    } else if(st.status === 'error'){
      line = '暂时连不上更新服务器' + (updateTimeLabel() ? '（' + updateTimeLabel() + ' 检查）' : '') + '，稍后再试';
      descCls = ' err';
    }
    const actions =
      (st.status === 'available' && !checking ? '<button class="btn btn-primary btn-sm" data-action="show-update">查看更新</button>' : '') +
      '<button class="btn btn-soft btn-sm" data-action="check-update"' + (checking ? ' disabled' : '') + '>' + (checking ? '检查中…' : '检查更新') + '</button>';
    return '<div class="set-row update-row" id="set-update-row" style="margin-top:8px;padding-bottom:0;border-bottom:none">' +
      '<div><div class="sr-t">软件更新' + badge + '</div>' +
      '<div class="sr-d' + descCls + '" id="set-update-state">当前版本 v' + esc(appVer()) + ' · ' + esc(line) + '</div></div>' +
      '<div class="update-actions">' + actions + '</div>' +
    '</div>';
  }
  function refreshUpdateUI(){
    applyChrome();
    const row = document.getElementById('set-update-row');
    if(row) row.outerHTML = updateRowHtml();
  }
  const UPDATE_NOTES_MAX = 8;
  const UPDATE_CHANGELOG_URL = 'https://bobobo.cyou/changelog.html';
  /** 把更新说明拆成逐条内容：支持换行、中文分号或英文分号分隔；去掉行首项目符号与行尾句号 */
  function updateNoteItems(notes){
    const raw = String(notes || '').replace(/\r/g, '').trim();
    if(!raw) return [];
    let parts;
    if(raw.indexOf('\n') >= 0) parts = raw.split('\n');
    else if(raw.indexOf('；') >= 0) parts = raw.split('；');
    else if(/;\s/.test(raw)) parts = raw.split(/;\s+/);
    else parts = [raw];
    return parts.map(x => String(x).replace(/^\s*(?:[-*•·]|\d+[.、)])\s*/, '').replace(/[。.;；\s]+$/, '').trim()).filter(Boolean);
  }
  function showUpdateDialog(info){
    const items = updateNoteItems(info.notes);
    const shown = items.slice(0, UPDATE_NOTES_MAX);
    const moreCount = items.length - shown.length;
    const size = info.size ? (Math.round(info.size / 1048576 * 10) / 10) + ' MB' : '';
    const notesHtml = shown.length
      ? '<div class="update-notes">' +
          '<div class="un-title">更新内容</div>' +
          '<ul class="un-list">' + shown.map(x => '<li>' + esc(x) + '</li>').join('') + '</ul>' +
          (moreCount > 0 ? '<button type="button" class="un-more" id="up-changelog">还有 ' + moreCount + ' 条，查看完整更新日志 →</button>' : '') +
        '</div>'
      : '';
    const {overlay, close} = openOverlay(
      '<div class="overlay"><div class="modal" style="max-width:420px">' +
        '<div class="modal-head"><h3>发现新版本 v' + esc(info.latest) + '</h3>' + (info.mandatory ? '' : '<button class="x-btn" data-close>×</button>') + '</div>' +
        '<p class="dialog-text">当前版本 v' + esc(appVer()) + (size ? ' · 新版本约 ' + size : '') + (info.mandatory ? ' · 此版本为必要更新' : '') + '</p>' +
        notesHtml +
        '<div class="modal-foot">' + (info.mandatory ? '' : '<button class="btn btn-soft" data-close>稍后</button>') +
          '<button class="btn btn-primary" id="up-ok">下载并更新</button></div>' +
      '</div></div>');
    const moreBtn = overlay.querySelector('#up-changelog');
    if(moreBtn) moreBtn.addEventListener('click', () => {
      try { api.openExternal({ url: UPDATE_CHANGELOG_URL }); } catch(_){}
    });
    overlay.querySelector('#up-ok').addEventListener('click', () => { close(); runInstallUpdate(); });
    if(info.mandatory){ keyHandler = e => { e.preventDefault(); }; }
    else keyHandler = e => { if(e.key === 'Escape') close(); if(e.key === 'Enter'){ e.preventDefault(); close(); runInstallUpdate(); } };
  }
  /** 检查更新：manual=true 时给出结果（有新版本弹更新说明，已是最新给提示）；
   *  自动检查只在发现新版本时于左下角展示提示，网络不通时静默记录，在设置「软件更新」一行显示提示。 */
  async function checkUpdate(manual){
    if(updateChecking){
      if(manual) toast('正在检查更新…');
      return;
    }
    if(!manual && (!state || !ui)) return;
    updateChecking = true;
    updateState.status = 'checking';
    refreshUpdateUI();
    let r = null;
    try { r = await api.checkUpdate(); }
    catch(e){ r = { ok:false, error:String(e && e.message || e) }; }
    updateChecking = false;
    const checkedAt = Date.now();
    if(!r || !r.ok){
      updateState = { status:'error', checkedAt, latest:'', notes:'', size:0, mandatory:false, minVersion:'', error:(r && r.error) || '无法连接更新服务器' };
      refreshUpdateUI();
      return;
    }
    if(!r.hasUpdate){
      updateState = { status:'latest', checkedAt, latest:r.latest || appVer(), notes:'', size:0, mandatory:false, minVersion:'', error:'' };
      refreshUpdateUI();
      if(manual) infoDialog('当前已是最新版本 v' + appVer());
      return;
    }
    updateState = { status:'available', checkedAt, latest:r.latest, notes:r.notes || '', size:r.size || 0, mandatory:!!r.mandatory, minVersion:r.minVersion || '', error:'' };
    updateState.checkedAt = checkedAt;
    refreshUpdateUI();
    // 自动检查不弹窗，只在左下角提示；手动点击检查更新时直接展示更新说明
    if(manual && !document.getElementById('overlay-root').children.length) showUpdateDialog(updateState);
  }

  /* ================= boot ================= */
  let appLoopsStarted = false;
  async function refreshProfileSilently(){
    if(!loggedIn() || !authInfo || !authInfo.sessionValid) return;
    let r = null;
    try { r = await api.me(); } catch(e){ r = null; }
    if(r && r.ok && r.user){
      authInfo.user = r.user;
      if(appSync) appSync.user = r.user;
      renderSideUser(); renderUserMenu();
      if(ui && ui.page === 'profile') renderProfile();
    }
  }
  async function enterApp(){
    let res = null;
    try { res = await api.load(); }
    catch(e){ res = { ok:false, error:String(e && e.message || e) }; }
    if(!res || !res.ok){
      if(WEB && res && res.code === 'RELOGIN'){
        authInfo = Object.assign({}, authInfo || {}, { ok: true, loggedIn: true, needLogin: true, sessionValid: false });
        renderWebGuestMain();
        openReloginGate();
        return;
      }
      mainEl.innerHTML = '<div class="page"><div class="empty-card">' + SPROUT + '<div>读取数据失败：' + esc((res && res.error) || '未知错误') + '</div>' +
        '<button class="btn btn-primary" id="boot-retry">重试</button></div></div>';
      const btn = mainEl.querySelector('#boot-retry');
      if(btn) btn.addEventListener('click', enterApp);
      return;
    }
    state = res.data;
    ensureStateShape();
    purgeExpiredLocal();
    if(healStaleBillState()) persist();
    ui = freshUi();
    try { appInfo = await api.info(); } catch(e){ appInfo = null; }
    try { const pr = await api.getPrefs(); if(pr && pr.ok) appPrefs = pr; } catch(e){ appPrefs = null; }
    try { const as = await api.getAuthState(); if(as && as.ok) authInfo = as; } catch(e){ authInfo = null; }
    try {
      const ss = await api.syncState();
      if(ss && ss.ok){ appSync = ss; lastSyncSeq = (typeof ss.dataSeq === 'number') ? ss.dataSeq : 0; }
    } catch(e){}
    applyChrome();
    render();
    let flash = '';
    try { flash = sessionStorage.getItem('bolog-flash') || ''; sessionStorage.removeItem('bolog-flash'); } catch(e){}
    if(flash) setTimeout(() => toast(flash), 350);
    if(res.notice) setTimeout(() => infoDialog(res.notice), 80);
    // 自动更新完成 / 失败后的首次启动提示
    const un = appInfo && appInfo.updateNotice ? String(appInfo.updateNotice) : '';
    if(un){
      const i = un.indexOf(':');
      const flag = i >= 0 ? un.slice(0, i) : un;
      const ver = i >= 0 ? un.slice(i + 1) : '';
      if(flag === 'ok') setTimeout(() => toast('已更新到 v' + (ver || appVer()) + '，欢迎回来'), 700);
      else if(flag === 'fail') setTimeout(() => infoDialog('自动更新没有完成，当前仍是旧版本 v' + appVer() + '。你可以到「设置 → 软件更新」重新检查，或手动运行 data/updates 里下载好的安装包。'), 400);
    }
    if(!appLoopsStarted){
      appLoopsStarted = true;
      setInterval(refreshToday, 30000);
      setInterval(reminderTick, 1000);
      setInterval(() => { if(!document.hidden) refreshSyncState(); }, 1500);
      document.addEventListener('visibilitychange', () => {
        if(!document.hidden){ refreshToday(); refreshSyncState(); if(loggedIn() && authInfo && authInfo.sessionValid) triggerSync(true); }
      });
      window.addEventListener('focus', () => {
        refreshToday(); refreshSyncState();
        if(loggedIn() && authInfo && authInfo.sessionValid && !document.hidden) triggerSync(true);
      });
    }
    setTimeout(reminderTick, 1200);
    if(updateTimer){ clearTimeout(updateTimer); updateTimer = null; }
    // 每次启动 / 进入应用都自动检查一次更新
    if(!WEB) updateTimer = setTimeout(() => { updateTimer = null; if(state && ui && !document.hidden) checkUpdate(false); }, 4000);
    // 已登录：后台刷新资料并立即同步一次（失败不影响本地使用，后台会自动重试）
    if(loggedIn() && authInfo && authInfo.sessionValid){
      setTimeout(() => { refreshProfileSilently(); triggerSync(true); }, 700);
    }
  }
  function renderWebGuestMain(){
    mainEl.innerHTML = '<div class="page"><div class="empty-card">' + SPROUT +
      '<div>登录后即可在手机上记录，数据自动保存到云端</div>' +
      '<button class="btn btn-primary" id="boot-login">登录 / 注册</button></div></div>';
    const b = mainEl.querySelector('#boot-login');
    if(b) b.addEventListener('click', () => openAuthGate('login', {}));
  }
  async function boot(){
    if(!authGateEl) return;
    try { appInfo = await api.info(); } catch(e){ appInfo = null; }
    try { const as = await api.getAuthState(); if(as && as.ok) authInfo = as; } catch(e){ authInfo = null; }
    applyChrome();
    if(WEB && !loggedIn()){ renderWebGuestMain(); openAuthGate('login', {}); return; }
    if(WEB && authInfo && authInfo.needLogin){ renderWebGuestMain(); openReloginGate(); return; }
    await enterApp();
  }
  boot();
})();
