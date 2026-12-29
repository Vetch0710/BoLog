(function(){
  'use strict';

  /* ================= utils ================= */
  const pad = n => String(n).padStart(2, '0');
  const WEEK = ['日','一','二','三','四','五','六'];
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
    state.logs = state.logs.filter(l => !dead.has(l.itemId));
    if(ui && ui.review && dead.has(ui.review.itemId)) ui.review.itemId = null;
    persist();
  }
  function esc(s){ return String(s == null ? '' : s).replace(/[&<>"']/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c])); }
  function fmtVal(n){ const v = Number(n); return String(Math.round(v*100)/100); }
  function money(n){ return '¥' + Number(n).toLocaleString('zh-CN', {minimumFractionDigits:2, maximumFractionDigits:2}); }
  function signedMoney(n){ return n < 0 ? '-' + money(-n) : money(n); }
  function genId(){ return crypto.randomUUID(); }

  const TYPES = {
    check: {label:'打卡', desc:'做了就点一下'},
    number:{label:'记数', desc:'记一个数字'},
    money: {label:'账本', desc:'一个账本，记收支'}
  };
  function typeColor(t){ return t === 'check' ? 'sage' : t === 'number' ? 'blue' : 'apricot'; }

  const ICON_CHECK = '<svg viewBox="0 0 24 24" width="21" height="21" fill="none" stroke="currentColor" stroke-width="2.8" stroke-linecap="round" stroke-linejoin="round"><path d="M5 12.5l4.5 4.5L19 7.5"/></svg>';
  const ICON_CAL = '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><rect x="3.5" y="5" width="17" height="15.5" rx="3"/><path d="M3.5 10h17M8 3v4M16 3v4"/></svg>';
  const SPROUT = '<svg class="sprout" width="34" height="34" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"><path d="M12 21v-8"/><path d="M12 13c0-4.2 3-7 8-7 0 4.2-3.4 7-8 7z"/><path d="M12 16.5c0-3-2.4-5-6-5 0 3 2.4 5 6 5z"/></svg>';

  /* ================= state ================= */
  const api = window.bolog;
  let state = null;
  let ui = null;
  let appInfo = null;
  let appPrefs = null;
  let appSync = null;
  let authInfo = null;
  let authUI = {mode:'login', email:'', invite:'', agree:false, ticket:'', busy:false, banner:'', bannerKind:'info', errors:{}};
  let syncTimer = null;
  let syncInFlight = false;
  let updateChecking = false;
  let updateTimer = null;

  function freshUi(){
    return {
      page: 'today',
      viewDate: TODAY,
      review: { itemId:null, range:'30', start:'', end:'', moneyKind:'expense', moneyTrend:null },
      byday: { mode:'day', date:null, start:'', end:'' },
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
        scheduleSync();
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
  function itemLabel(it){ return it && it.type === 'money' ? '账本' : (it ? it.name : ''); }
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
    else if(ui.page === 'review') renderReview();
    else if(ui.page === 'byday') renderByday();
    else if(ui.page === 'anniversaries') renderAnniversaries();
    else if(ui.page === 'items') renderItems();
    else if(ui.page === 'settings') renderSettings();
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
      cardsHtml = '<div class="empty-card">' + SPROUT + '<div>' + (liveCount ? '目前没有启用的事项，启用一个或新建一个吧' : '还没有事项，先添加一个吧') + '</div>' +
        '<div class="preset-row">' +
          '<button class="btn btn-soft btn-sm" data-action="quick-add" data-name="体重" data-type="number" data-unit="kg">＋ 体重（kg）</button>' +
          '<button class="btn btn-soft btn-sm" data-action="quick-add" data-name="锻炼" data-type="check">＋ 锻炼</button>' +
          (ledgerReady ? '' : '<button class="btn btn-soft btn-sm" data-action="quick-add" data-name="账本" data-type="money">＋ 账本</button>') +
        '</div>' +
        '<button class="btn btn-primary" data-action="open-add">＋ 自定义事项</button></div>';
    } else {
      cardsHtml = '<div class="item-grid">' + items.map(it => cardHtml(it, date)).join('') + '</div>';
    }

    const recHtml = dLogs.length
      ? '<div class="rec-list">' + dLogs.map(l => recRowHtml(l)).join('') + '</div>'
      : '<div class="empty-mini">' + (items.length ? '这一天还没有记录，点上面的卡片记一下吧' : '这一天还没有记录') + '</div>';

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
      '<button class="btn btn-apricot" data-action="open-money" data-id="' + it.id + '">＋ 记一笔</button>' +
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
      toast('已取消打卡');
    } else {
      const ts = nowTs();
      state.logs.push({id: genId(), itemId, date, value: 1, note: '', createdAt: ts, updatedAt: ts});
      ui.justChecked = itemId + '|' + date;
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
      persist(); close(); renderToday(); toast('已保存');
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
      persist(); close(); renderToday(); toast('已保存备注');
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
    const date = log ? log.date : ui.viewDate;
    const editing = !!log;
    let kind = editing ? log.kind : 'expense';
    let categoryId = editing ? log.categoryId : '';

    const {overlay, close} = openOverlay(
      '<div class="overlay"><div class="modal" style="max-width:446px">' +
        '<div class="modal-head"><h3>' + (editing ? '编辑记录' : '记一笔') + '</h3><button class="x-btn" data-close>×</button></div>' +
        '<div class="seg seg-lg" id="m-seg">' +
          '<button data-kind="expense">支出</button><button data-kind="income">收入</button>' +
        '</div>' +
        '<div class="amount-row"><span class="yen">¥</span><input id="m-amount" class="amount-input" inputmode="decimal" autocomplete="off" placeholder="0.00" value="' + (editing ? log.amount : '') + '"></div>' +
        '<div class="field"><label>分类</label><div class="chips" id="m-cats"></div>' +
          '<div class="hint" id="m-cat-hint">选个分类</div></div>' +
        '<div class="field"><label>备注（可选）</label><input id="m-note" class="input" maxlength="30" autocomplete="off" placeholder="写点什么…" value="' + (editing ? esc(log.note || '') : '') + '"></div>' +
        '<div class="m-date-note">记到 ' + md(date) + ' ' + wk(date) + '</div>' +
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
      catHint.textContent = '选个分类';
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
    amountEl.addEventListener('input', refresh);
    // 金额只让输入数字和一个小数点
    amountEl.addEventListener('input', () => {
      const v = amountEl.value;
      if(/[^\d.]/.test(v) || (v.match(/\./g) || []).length > 1){
        amountEl.value = v.replace(/[^\d.]/g, '').replace(/^(\d*\.\d*).*$/, '$1');
      }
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
        toast('已保存');
      } else {
        state.logs.push({id: genId(), itemId, date, kind, categoryId, amount: amt, note, createdAt: ts, updatedAt: ts});
        toast('已记一笔');
      }
      persist(); close(); render();
    }
    saveBtn.addEventListener('click', doSave);
    keyHandler = e => {
      if(e.key === 'Escape') close();
      if(e.key === 'Enter'){ e.preventDefault(); if(!saveBtn.disabled) doSave(); }
    };
  }

  /* ---------- 添加 / 新建事项 ---------- */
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
              if(ledgerMode === 'active') desc = '已有账本，直接记';
              else if(ledgerMode === 'deleted') desc = '已删除，可恢复';
              else if(ledgerMode === 'inactive') desc = '已停用，可恢复';
            }
            return '<button class="type-opt' + (tp === 'check' ? ' selected' : '') + '" data-type="' + tp + '"' + (blocked ? ' disabled title="只能有一个账本"' : '') + '>' +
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

    function effectiveName(){ return m.type === 'money' ? '账本' : nameInput.value.trim(); }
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
      inactiveEl.innerHTML = '<div class="inactive-box"><div class="inactive-title">已停用的事项 · 点一下可重新启用</div><div class="chips">' +
        list.map(i => '<button type="button" class="cat-chip' + (cur === itemLabel(i) ? ' active' : '') + '" data-revive="' + esc(i.id) + '">' + esc(itemLabel(i)) + '</button>').join('') +
        '</div></div>';
    }
    function renderExtra(){
      if(m.type === 'check') extra.innerHTML = '';
      else if(m.type === 'number'){
        extra.innerHTML =
          (recordToday ? '<div class="field"><label>' + (ui.viewDate === TODAY ? '今天' : md(ui.viewDate)) + '的值</label>' +
            '<input id="a-value" class="input" inputmode="decimal" autocomplete="off" placeholder="比如 72.5">' +
            '<div class="hint" id="a-value-hint">请输入数字</div></div>' : '') +
          '<div class="field"><label>单位（可选）</label><input id="a-unit" class="input" maxlength="4" autocomplete="off" placeholder="比如 kg、小时"></div>';
      } else {
        extra.innerHTML = '<div class="a-tip">账本只创建一次，名称固定为「账本」；建好后在「今天」点「记一笔」记每笔收支。</div>';
      }
    }
    function refresh(){
      const isMoney = m.type === 'money';
      nameField.style.display = isMoney ? 'none' : '';
      const st = matchState();
      current = st;
      const label = st.item ? itemLabel(st.item) : (isMoney ? '账本' : effectiveName());
      drawInactive();
      nameHint.textContent = ''; nameHint.classList.remove('show');
      stateNote.style.display = 'none'; stateNote.textContent = ''; stateNote.className = 'a-tip';
      let err = '';
      if(st.mode === 'blocked') err = isMoney ? '已有账本，直接点「记一笔」就行' : '同类型已有同名事项，不能重复创建';
      if(err){ nameHint.textContent = err; nameHint.classList.add('show'); }
      if(st.mode === 'restore'){
        const days = deleteRemainDays(st.item);
        const cnt = state.logs.filter(l => l.itemId === st.item.id).length;
        const typeTxt = st.item.type === 'money' ? '账本' : TYPES[st.item.type].label;
        stateNote.textContent = '同名' + typeTxt + '「' + label + '」在 30 天内被删除，还可恢复 ' + days + ' 天；保存会连同 ' + cnt + ' 条记录一起恢复。';
        stateNote.classList.add('warn');
        stateNote.style.display = 'block';
      } else if(st.mode === 'revive'){
        const typeTxt = st.item.type === 'money' ? '账本' : TYPES[st.item.type].label;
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
      if(st.mode === 'restore') submitBtn.textContent = isMoney ? '恢复账本' : '恢复事项';
      else if(st.mode === 'revive') submitBtn.textContent = isMoney ? '重新启用账本' : '重新启用';
      else if(isMoney) submitBtn.textContent = '创建账本';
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
      state.items.push(item);
      if(recordToday && m.type === 'check'){
        state.logs.push({id: genId(), itemId: id, date: ui.viewDate, value: 1, note: '', createdAt: ts, updatedAt: ts});
        toast('已添加「' + name + '」并打卡');
      } else if(recordToday && m.type === 'number'){
        const raw = overlay.querySelector('#a-value').value;
        state.logs.push({id: genId(), itemId: id, date: ui.viewDate, value: parseFloat(raw), note: '', createdAt: ts, updatedAt: ts});
        toast('已添加「' + name + '」并记录');
      } else if(m.type === 'money'){
        toast('账本已建好，点「记一笔」开始记账');
      } else {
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
    const {overlay, close} = openOverlay(
      '<div class="overlay"><div class="modal" style="max-width:420px">' +
        '<div class="modal-head"><h3>编辑事项</h3><button class="x-btn" data-close>×</button></div>' +
        '<div class="field"><label>名称</label><input id="ei-name" class="input" maxlength="16" autocomplete="off" value="' + esc(it.name) + '">' +
          '<div class="hint" id="ei-hint"></div></div>' +
        (it.type === 'number' ? '<div class="field"><label>单位（可选）</label><input id="ei-unit" class="input" maxlength="4" autocomplete="off" value="' + esc(it.unit || '') + '"></div>' : '') +
        '<div class="field" style="margin-bottom:0"><label>类型</label><div class="ei-type"><span class="type-tag ' + typeColor(it.type) + '">' + TYPES[it.type].label + '</span>' +
          '<span class="ei-note">类型创建后不可改</span></div></div>' +
        '<div class="modal-foot"><button class="btn btn-soft" data-close>取消</button><button class="btn btn-primary" id="ei-save">保存</button></div>' +
      '</div></div>');
    const nameEl = overlay.querySelector('#ei-name');
    const hint = overlay.querySelector('#ei-hint');
    const saveBtn = overlay.querySelector('#ei-save');
    nameEl.focus(); nameEl.select();
    function err(){
      const n = nameEl.value.trim();
      if(!n) return '给事项起个名字';
      const conflict = itemByName(n, it.type, it.id);
      if(conflict){
        if(isDeleted(conflict)) return '同类型同名事项已删除（30 天内可恢复），请换一个名字';
        return conflict.active ? '同类型已有同名启用中的事项' : '同类型同名事项已停用，请直接启用它';
      }
      return '';
    }
    function refresh(){
      const n = nameEl.value.trim();
      const e = err();
      hint.textContent = e;
      hint.classList.toggle('show', n !== '' && !!e);
      saveBtn.disabled = n === '' || !!e;
    }
    nameEl.addEventListener('input', refresh);
    refresh();
    function doSave(){
      if(saveBtn.disabled) return;
      it.name = nameEl.value.trim();
      if(it.type === 'number'){
        const u = overlay.querySelector('#ei-unit');
        it.unit = u ? u.value.trim().slice(0, 4) : '';
      }
      it.updatedAt = nowTs();
      persist(); close(); render(); toast('已保存');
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
        state.items = state.items.filter(x => x.id !== id);
        state.logs = state.logs.filter(l => l.itemId !== id);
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
    if(type === 'money') name = '账本';
    const existing = itemByName(name, type);
    if(existing){
      if(isDeleted(existing)){
        if(deleteRemainDays(existing) <= 0){ toast('已超过 30 天，请重新新建'); return; }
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
      toast(type === 'money' ? '账本已经有了，直接点「记一笔」就行' : '同类型已有同名事项');
      return;
    }
    const ts = nowTs();
    state.items.push({id: genId(), name, type, unit: type === 'number' ? unit.slice(0, 4) : '', active: true, order: nextItemOrder(), createdAt: ts, updatedAt: ts});
    persist(); render();
    toast(type === 'money' ? '已建好账本，点「记一笔」开始记账' : '已添加「' + name + '」，点一下就能记');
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

  function renderReview(){
    const items = liveItems().slice().sort(itemCmp);
    if(items.length === 0){
      mainEl.innerHTML =
        '<div class="page">' +
          '<header class="topbar"><div><h1>回顾</h1><p class="sub">选一件事，看看这段时间的样子</p></div></header>' +
          '<div class="empty-card">' + SPROUT + '<div>还没有事项，先去添加一个吧</div>' +
            '<button class="btn btn-primary" data-action="go-add-item">去添加事项</button></div>' +
        '</div>';
      return;
    }
    if(!ui.review.itemId || !items.find(i => i.id === ui.review.itemId)){
      const f = items.find(i => i.active) || items[0];
      ui.review.itemId = f.id;
    }
    const item = items.find(i => i.id === ui.review.itemId);
    const range = ui.review.range;
    const [start, end] = getRange();

    const groups = ['check','number','money'].map(tp => {
      const g = items.filter(i => i.type === tp);
      if(!g.length) return '';
      return '<optgroup label="' + TYPES[tp].label + '">' +
        g.map(i => '<option value="' + i.id + '"' + (i.id === item.id ? ' selected' : '') + '>' +
          esc(itemLabel(i)) + (i.active ? '' : '（已停用）') + '</option>').join('') +
        '</optgroup>';
    }).join('');

    const chips = [['7','近 7 天'],['30','近 30 天'],['month','本月'],['custom','自定义']].map(([k, l]) =>
      '<button class="chip' + (range === k ? ' active' : '') + '" data-action="set-range" data-range="' + k + '">' + l + '</button>').join('') +
      (range === 'custom'
        ? '<div class="custom-range"><input type="date" id="range-start" class="date-input" max="' + TODAY + '" value="' + (ui.review.start || start) + '"> 至 ' +
          '<input type="date" id="range-end" class="date-input" max="' + TODAY + '" value="' + (ui.review.end || end) + '"></div>'
        : '');

    let body;
    if(item.type === 'check') body = reviewCheckBody(item, start, end);
    else if(item.type === 'number') body = reviewNumberBody(item, start, end);
    else body = reviewMoneyBody(item, start, end);

    mainEl.innerHTML =
      '<div class="page">' +
        '<header class="topbar">' +
          '<div><h1>回顾</h1><p class="sub">选一件事，看看这段时间的样子</p></div>' +
          '<div class="select-wrap"><select id="review-item">' + groups + '</select></div>' +
        '</header>' +
        '<div class="chip-row">' + chips + '</div>' +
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
        '<header class="topbar"><div><h1>记录明细</h1><p class="sub">按日期查看每条记录，可按日期或事项清理</p></div></header>' +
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
      '<header class="topbar"><div><h1>记录明细</h1><p class="sub">按日期查看每条记录，可按日期或事项清理</p></div></header>' +
      bar + stats + overview + '<div class="byday-days">' + dayCards + '</div>' +
    '</div>';
  }

  function confirmDeleteLogs(title, text, removeFn){
    confirmDialog({
      title,
      text,
      okText: '删除记录',
      onOk: () => {
        const before = state.logs.length;
        state.logs = removeFn(state.logs);
        const n = before - state.logs.length;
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
      body = '<div class="empty-card">' + SPROUT + '<div>还没有记下日子，添加一个重要的日子吧</div>' +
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
          '<div class="hint" id="an-name-hint">给这个日子起个名字</div></div>' +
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

  /* ================= 我的事项 ================= */
  function renderItems(){
    const items = liveItems().slice().sort(itemCmp);
    const deleted = state.items.filter(i => isDeleted(i) && deleteRemainDays(i) > 0).sort((a,b) => b.deletedAt - a.deletedAt);
    let body;
    if(items.length === 0){
      body = '<div class="empty-card">' + SPROUT + '<div>还没有事项，点「新建事项」开始吧</div>' +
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
    renderSettings();
    if(okMsg) toast(okMsg);
    return true;
  }

  async function toggleAutoBackup(){
    const cur = !!(appPrefs && appPrefs.prefs && appPrefs.prefs.autoBackup && appPrefs.prefs.autoBackup.enabled);
    await savePrefsPatch({autoBackup:{enabled: !cur}}, !cur ? '已开启自动备份' : '已关闭自动备份');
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
    const pr = appPrefs || {};
    const pref = pr.prefs || {};
    const ab = pref.autoBackup || {enabled:false, dir:'', keep:7, lastAt:0};
    const trayDisabled = !!pref.trayDisabled;
    const autoStart = !!pr.autoStart;
    const abDir = ab.dir || pr.defaultBackupDir || '';
    const abKeep = ab.keep || 7;
    const lastBackup = ab.lastAt ? fmtDateTime(ab.lastAt) : '尚未备份';

    const authShown = authInfo || {};
    const syncShown = appSync || {};
    mainEl.innerHTML =
      '<div class="page">' +
        '<header class="topbar"><div><h1>设置</h1><p class="sub">' + (cloudOn() ? '账号、分类、备份、桌面与关于' : '分类、数据备份、桌面与关于') + '</p></div></header>' +
        '<div class="set-grid">' +
          (cloudOn() ?
          '<section class="set-card">' +
            '<h3>账号与云同步</h3>' +
            '<p class="desc">登录后自动把数据同步到云端（服务端明文存储，HTTPS 传输）；本机照常可用，离线也能记。</p>' +
            '<div class="set-row"><div><div class="sr-t">' + esc(authShown.email || '已登录') + '</div><div class="sr-d">' + esc(syncStatusText()) + ' · 云端版本 ' + esc(String(syncShown.revision || 0)) + '</div></div>' +
              '<div class="sync-actions"><button class="btn btn-soft btn-sm" data-action="sync-now">立即同步</button>' +
              '<button class="btn btn-soft btn-sm" data-action="logout">退出登录</button></div></div>' +
            '<div class="set-row"><div><div class="sr-t">隐私与协议</div><div class="sr-d">查看隐私政策、用户协议与账号注销说明</div></div>' +
              '<div class="sync-actions"><button class="btn btn-soft btn-sm" data-action="open-privacy">隐私政策</button>' +
              '<button class="btn btn-soft btn-sm" data-action="open-terms">用户协议</button></div></div>' +
            '<div class="set-row"><div><div class="sr-t">注销账号</div><div class="sr-d">永久删除云端数据、登录设备与账号，不可恢复</div></div>' +
              '<button class="btn btn-soft btn-sm danger" data-action="delete-account">注销账号</button></div>' +
          '</section>' :
          '<section class="set-card">' +
            '<h3>账号与云同步 <span class="badge">开发中</span></h3>' +
            '<p class="desc">当前为纯离线本地版，无需注册或登录，所有记录只保存在这台电脑上。</p>' +
            '<div class="set-row"><div><div class="sr-t">云同步与账号</div><div class="sr-d">邮箱注册、多设备云同步正在开发中，后续版本开放</div></div>' +
              '<button class="btn btn-soft btn-sm" data-action="cloud-dev">开发中</button></div>' +
          '</section>') +
          '<section class="set-card">' +
            '<h3>账本分类</h3>' +
            '<p class="desc">记一笔时出现的分类。可以新增，也可以把不用的隐藏——隐藏不影响历史记录和统计。</p>' +
            '<div class="cat-cols">' + catColHtml('expense', '支出') + catColHtml('income', '收入') + '</div>' +
          '</section>' +
          '<section class="set-card">' +
            '<h3>数据</h3>' +
            '<div class="set-row"><div><div class="sr-t">导出备份</div><div class="sr-d">把全部事项、记录、分类和日子导出为 JSON 文件</div></div>' +
              '<button class="btn btn-soft btn-sm" data-action="export-backup">导出备份</button></div>' +
            '<div class="set-row"><div><div class="sr-t">导入恢复</div><div class="sr-d">从备份文件恢复，会先校验并确认再覆盖当前数据</div></div>' +
              '<button class="btn btn-soft btn-sm" data-action="import-backup">选择备份文件</button></div>' +
            '<div class="set-row"><div><div class="sr-t">数据位置</div><div class="sr-d" title="' + esc(appInfo ? appInfo.dataFile : '') + '">' + esc(appInfo ? appInfo.dataDir : '—') + '</div></div>' +
              '<button class="btn btn-soft btn-sm" data-action="open-data-dir">打开文件夹</button></div>' +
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
            '<h3>桌面与启动</h3>' +
            '<div class="set-row"><div><div class="sr-t">关闭窗口时留在托盘</div><div class="sr-d">点右上角 × 不退出；在托盘图标右键菜单里选「退出 BoLog」才真正关闭并退出</div></div>' +
              '<div class="seg"><button class="' + (!trayDisabled ? 'active' : '') + '" data-action="toggle-tray" data-disable="0">开启</button>' +
                '<button class="' + (trayDisabled ? 'active' : '') + '" data-action="toggle-tray" data-disable="1">关闭</button></div></div>' +
            '<div class="set-row"><div><div class="sr-t">开机自启</div><div class="sr-d">登录 Windows 后自动打开 BoLog（当前用户启动项，不需要管理员）</div></div>' +
              '<div class="seg"><button class="' + (autoStart ? 'active' : '') + '" data-action="toggle-autostart" data-on="1">开启</button>' +
                '<button class="' + (!autoStart ? 'active' : '') + '" data-action="toggle-autostart" data-on="0">关闭</button></div></div>' +
          '</section>' +
          (cloudOn() ?
          '<section class="set-card">' +
            '<h3>关于</h3>' +
            '<div class="about-line"><img class="about-logo" src="logo.png" alt="BoLog 图标"><b>BoLog</b><span>v' + esc(appInfo ? appInfo.version : '1.2.0') + ' · 本地优先的每日日志</span></div>' +
            '<p class="desc" style="margin-top:6px">已登录账号 · 数据同步到云端，离线也能记录；云端明文存储，请保管好账号密码。</p>' +
            '<div class="set-row" style="margin-top:8px;padding-bottom:0;border-bottom:none"><div><div class="sr-t">软件更新</div><div class="sr-d">当前版本 v' + esc(appInfo ? appInfo.version : '1.2.0') + ' · 启动后自动检查，新版本会提示</div></div>' +
              '<button class="btn btn-soft btn-sm" data-action="check-update">检查更新</button></div>' +
          '</section>' :
          '<section class="set-card">' +
            '<h3>关于</h3>' +
            '<div class="about-line"><img class="about-logo" src="logo.png" alt="BoLog 图标"><b>BoLog</b><span>v' + esc(appInfo ? appInfo.version : '1.3.0') + ' · 纯本地每日日志</span></div>' +
            '<p class="desc" style="margin-top:6px">纯离线本地版 · 所有数据保存在本机，不上传任何记录。数据可用「导出备份」自由备份迁移。</p>' +
            '<div class="set-row" style="margin-top:8px;padding-bottom:0;border-bottom:none"><div><div class="sr-t">软件更新 <span class="badge">开发中</span></div><div class="sr-d">当前版本 v' + esc(appInfo ? appInfo.version : '1.3.0') + ' · 在线检查更新正在开发中</div></div>' +
              '<button class="btn btn-soft btn-sm" data-action="check-update">开发中</button></div>' +
          '</section>') +
        '</div>' +
      '</div>';

    if(ui._focusCat){
      const kind = ui._focusCat;
      ui._focusCat = null;
      const inp = mainEl.querySelector('.cat-input[data-kind="' + kind + '"]');
      if(inp) inp.focus();
    }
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
    renderSettings();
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
    persist(); renderSettings();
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
    const p = res.preview || {items:0, logs:0, categories:0, anniversaries:0, exportedAt:''};
    let when = '';
    if(p.exportedAt){
      const d = new Date(p.exportedAt);
      if(!isNaN(d.getTime())) when = '（导出于 ' + d.toLocaleString('zh-CN') + '）';
    }
    confirmDialog({
      title: '用备份覆盖当前数据？',
      text: '备份里有 ' + p.items + ' 个事项、' + p.logs + ' 条记录、' + p.categories + ' 个分类、' + (p.anniversaries || 0) + ' 个日子' + esc(when) + '。将覆盖当前全部数据，建议先导出当前数据。',
      okText: '覆盖导入',
      onOk: async () => {
        let rep = null;
        try { rep = await api.replaceData(res.data); }
        catch(e){ rep = {ok:false, error:String(e && e.message || e)}; }
        if(!rep || !rep.ok){ infoDialog('导入失败：' + ((rep && rep.error) || '未知错误')); return; }
        state = rep.data || res.data;
        ui.review.itemId = null;
        render();
        toast('导入成功');
        scheduleSync();
      }
    });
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
      case 'go-today': ui.viewDate = TODAY; renderToday(); break;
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
      case 'edit-item': openEditItemModal(id); break;
      case 'toggle-item': toggleItem(id); break;
      case 'move-item-up': moveItem(id, -1); break;
      case 'move-item-down': moveItem(id, 1); break;
      case 'delete-item': askDeleteItem(id); break;
      case 'restore-item': restoreItem(id); break;
      case 'purge-item': purgeItemForever(id); break;
      case 'set-range':
        ui.review.range = t.dataset.range;
        if(ui.review.range === 'custom'){
          if(!ui.review.start) ui.review.start = addDays(TODAY, -13);
          if(!ui.review.end) ui.review.end = TODAY;
        }
        renderReview();
        break;
      case 'review-mkind': ui.review.moneyKind = t.dataset.kind; renderReview(); break;
      case 'review-trend': ui.review.moneyTrend = t.dataset.grain; renderReview(); break;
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
      case 'sync-now': backgroundSync(true); break;
      case 'cloud-dev': infoDialog('云同步与账号功能正在开发中。当前版本为纯离线本地版，数据只保存在本机，不需要账号也能正常使用全部记录功能。'); break;
      case 'logout': logoutFlow(); break;
      case 'delete-account': deleteAccount(); break;
      case 'open-privacy': api.openExternal({url:'https://bobobo.cyou/privacy.html'}); break;
      case 'open-terms': api.openExternal({url:'https://bobobo.cyou/terms.html'}); break;
      case 'check-update': checkUpdate(true); break;
      case 'open-data-dir': openDataDir(); break;
      case 'toggle-cat': toggleCategory(t.dataset.cid); break;
      case 'add-cat': addCategory(t.dataset.kind); break;
      case 'toggle-auto-backup': toggleAutoBackup(); break;
      case 'pick-backup-dir': pickBackupDir(); break;
      case 'backup-now': backupNow(); break;
      case 'toggle-tray': savePrefsPatch({trayDisabled: t.dataset.disable === '1'}, t.dataset.disable === '1' ? '关闭窗口将直接退出' : '关闭窗口将留在托盘'); break;
      case 'toggle-autostart': savePrefsPatch({autoStart: t.dataset.on === '1'}, t.dataset.on === '1' ? '已开启开机自启' : '已关闭开机自启'); break;
    }
  });

  mainEl.addEventListener('change', e => {
    if(e.target.id === 'review-item'){ ui.review.itemId = e.target.value; renderReview(); }
    else if(e.target.id === 'range-start'){ ui.review.start = e.target.value; renderReview(); }
    else if(e.target.id === 'range-end'){ ui.review.end = e.target.value; renderReview(); }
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

  // 点击任意日期输入框：弹出面板（不用右侧图标、不用系统原生选择器）
  document.addEventListener('click', e => {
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

  /* ================= 在线版：登录门 ================= */
  const authGateEl = document.getElementById('auth-gate');
  const authEmailRe = /^[a-z0-9._%+-]+@[a-z0-9.-]+\.[a-z]{2,}$/i;

  // 各模式提交按钮文案：忙碌时只切换按钮状态，不重绘表单（保留已输入内容）
  const AUTH_BTN = {
    login: ['登录', '登录中…'],
    register: ['发送验证码', '发送中…'],
    verify: ['验证', '验证中…'],
    setpw: ['完成注册', '提交中…'],
    forgot: ['验证邮箱并发送验证码', '发送中…'],
    reset: ['重置密码', '提交中…']
  };

  function authVal(id){ const el = authGateEl.querySelector('#' + id); return el ? el.value : ''; }

  function pwChecks(pw){
    pw = pw || '';
    return [
      {key:'len', ok: pw.length >= 8, text:'至少 8 位'},
      {key:'upper', ok: /[A-Z]/.test(pw), text:'包含大写字母'},
      {key:'lower', ok: /[a-z]/.test(pw), text:'包含小写字母'}
    ];
  }
  function pwError(pw){
    if(!pw) return '';
    if(pw.length < 8) return '密码至少 8 位';
    if(!/[A-Z]/.test(pw)) return '密码需包含至少一个大写字母';
    if(!/[a-z]/.test(pw)) return '密码需包含至少一个小写字母';
    return '';
  }
  function pwRulesHtml(pw){
    const items = pwChecks(pw).map(c => '<li data-rule="' + c.key + '"' + (c.ok ? ' class="ok"' : '') + '><i></i>' + c.text + '</li>').join('');
    return '<ul class="pw-rules" id="pw-rules">' + items + '</ul>';
  }
  function authUpdateRules(pw){
    const ul = authGateEl.querySelector('#pw-rules');
    if(!ul) return;
    pwChecks(pw).forEach(c => { const li = ul.querySelector('[data-rule="' + c.key + '"]'); if(li) li.classList.toggle('ok', c.ok); });
  }

  function authSetErr(field, msg){
    authUI.errors = authUI.errors || {};
    authUI.errors[field] = msg || '';
    const el = authGateEl.querySelector('.auth-err[data-err="' + field + '"]');
    if(el){ el.textContent = msg || ''; el.classList.toggle('show', !!msg); }
    const inp = authGateEl.querySelector('[data-field="' + field + '"]');
    if(inp && inp.type !== 'checkbox') inp.classList.toggle('invalid', !!msg);
  }
  function authBanner(msg, kind){
    authUI.banner = msg || '';
    authUI.bannerKind = kind || 'info';
    const el = authGateEl.querySelector('#auth-msg');
    if(el){ el.className = 'auth-msg' + (msg ? ' ' + authUI.bannerKind : ''); el.textContent = msg || ''; }
  }
  function authSetBusy(busy){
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
    return '<input id="' + id + '" data-field="' + field + '" class="input' + (field === 'code' ? ' auth-code' : '') + (e ? ' invalid' : '') + '" type="' + type + '"' +
      (ac ? ' autocomplete="' + ac + '"' : '') + ' placeholder="' + ph + '"' + (extra || '') + '>';
  }

  function renderAuthGate(){
    const m = authUI;
    const errors = m.errors || {};
    let body = '';
    const banner = '<div class="auth-msg' + (m.banner ? ' ' + (m.bannerKind || 'info') : '') + '" id="auth-msg">' + esc(m.banner || '') + '</div>';
    const bt = AUTH_BTN[m.mode] || ['提交', '提交中…'];
    const submitAttrs = m.busy ? ' disabled' : '';
    const submitBtn = '<button class="btn btn-primary auth-submit" id="auth-submit" type="submit"' + submitAttrs + '>' + (m.busy ? bt[1] : bt[0]) + '</button>';
    const agreeErr = errors.agree || '';
    const agreeRow =
      '<div class="auth-agree"><input type="checkbox" id="auth-agree" data-field="agree"' + (m.agree ? ' checked' : '') + '>' +
      '<label for="auth-agree">我已阅读并同意</label>' +
      '<button type="button" class="auth-link" data-external="https://bobobo.cyou/terms.html">《用户协议》</button>与' +
      '<button type="button" class="auth-link" data-external="https://bobobo.cyou/privacy.html">《隐私政策》</button></div>' +
      '<div class="auth-err auth-err-agree' + (agreeErr ? ' show' : '') + '" data-err="agree">' + esc(agreeErr) + '</div>';

    if(m.mode === 'login'){
      body =
        '<div class="auth-title">登录 BoLog</div><div class="auth-sub">登录后自动同步到云端，换一台电脑也能接着记。</div>' + banner +
        '<form id="auth-form" autocomplete="off">' +
          authField('email', '邮箱', authInput('email', 'auth-email', 'email', 'name@example.com', 'username', ' value="' + esc(m.email || '') + '"')) +
          authField('password', '密码', authInput('password', 'auth-password', 'password', '输入密码', 'current-password')) +
          submitBtn +
        '</form>' +
        '<div class="auth-row"><button type="button" class="auth-link" data-auth-go="register">还没有账号？注册</button><button type="button" class="auth-link muted" data-auth-go="forgot">忘记密码？</button></div>';
    } else if(m.mode === 'register'){
      body =
        '<div class="auth-title">注册 BoLog</div><div class="auth-sub">第一步 · 填写邮箱，我们会发送 6 位验证码完成验证。</div>' + banner +
        '<form id="auth-form" autocomplete="off">' +
          authField('email', '邮箱', authInput('email', 'auth-email', 'email', 'name@example.com', 'email', ' value="' + esc(m.email || '') + '"')) +
          authField('invite', '邀请码（选填）', authInput('invite', 'auth-invite', 'text', '有邀请码就填', 'off', ' value="' + esc(m.invite || '') + '"')) +
          agreeRow +
          submitBtn +
        '</form>' +
        '<div class="auth-row"><button type="button" class="auth-link" data-auth-go="login">已有账号？去登录</button></div>';
    } else if(m.mode === 'verify'){
      body =
        '<div class="auth-title">注册 BoLog</div><div class="auth-sub">第二步 · 验证码已发送到 <b>' + esc(m.email || '') + '</b>，15 分钟内有效（没收到可以看一下垃圾箱）。</div>' + banner +
        '<form id="auth-form" autocomplete="off">' +
          authField('code', '6 位验证码', authInput('code', 'auth-code', 'text', '······', 'one-time-code', ' inputmode="numeric" maxlength="6"')) +
          submitBtn +
        '</form>' +
        '<div class="auth-row"><button type="button" class="auth-link" data-auth-action="resend">重新发送验证码</button><button type="button" class="auth-link muted" data-auth-go="register">更换邮箱</button></div>';
    } else if(m.mode === 'setpw'){
      body =
        '<div class="auth-title">注册 BoLog</div><div class="auth-sub">第三步 · 邮箱 <b>' + esc(m.email || '') + '</b> 已验证，请设置登录密码。</div>' + banner +
        '<form id="auth-form" autocomplete="off">' +
          authField('password', '设置密码', authInput('password', 'auth-password', 'password', '设置密码', 'new-password', ' maxlength="128"'), pwRulesHtml('')) +
          authField('password2', '确认密码', authInput('password2', 'auth-password2', 'password', '再输入一次', 'new-password', ' maxlength="128"')) +
          submitBtn +
        '</form>' +
        '<div class="auth-row"><button type="button" class="auth-link muted" data-auth-go="login">返回登录</button></div>';
    } else if(m.mode === 'forgot'){
      body =
        '<div class="auth-title">找回密码</div><div class="auth-sub">输入注册邮箱，我们会先确认邮箱已注册，再发送 6 位重置验证码。</div>' + banner +
        '<form id="auth-form" autocomplete="off">' +
          authField('email', '邮箱', authInput('email', 'auth-email', 'email', 'name@example.com', 'email', ' value="' + esc(m.email || '') + '"')) +
          submitBtn +
        '</form>' +
        '<div class="auth-row"><button type="button" class="auth-link muted" data-auth-go="login">返回登录</button></div>';
    } else if(m.mode === 'reset'){
      body =
        '<div class="auth-title">重置密码</div><div class="auth-sub">请输入验证码并设置新密码。</div>' + banner +
        '<form id="auth-form" autocomplete="off">' +
          authField('code', '6 位验证码', authInput('code', 'auth-code', 'text', '······', 'one-time-code', ' inputmode="numeric" maxlength="6"')) +
          authField('password', '新密码', authInput('password', 'auth-password', 'password', '设置新密码', 'new-password', ' maxlength="128"'), pwRulesHtml('')) +
          authField('password2', '确认新密码', authInput('password2', 'auth-password2', 'password', '再输入一次', 'new-password', ' maxlength="128"')) +
          submitBtn +
        '</form>' +
        '<div class="auth-row"><button type="button" class="auth-link" data-auth-action="resend-reset">重新发送验证码</button><button type="button" class="auth-link muted" data-auth-go="login">返回登录</button></div>';
    }
    authGateEl.innerHTML =
      '<div class="auth-card">' +
        '<div class="auth-brand"><div class="brand-mark"><img src="logo.png" alt="BoLog 图标"></div><div><div class="brand-name">BoLog</div><div class="brand-sub">每日日志</div></div></div>' +
        body +
        '<div class="auth-foot"><span>数据同步到云端 · 离线也能记录</span><span class="auth-links"><button type="button" class="auth-link muted" data-external="https://bobobo.cyou/privacy.html">隐私政策</button><button type="button" class="auth-link muted" data-external="https://bobobo.cyou/terms.html">用户协议</button></span></div>' +
      '</div>';
    if(!m.busy){
      let focusEl = authGateEl.querySelector('#auth-code');
      if(!focusEl){
        if((m.mode === 'login' || m.mode === 'forgot') && (m.email || '').trim()) focusEl = authGateEl.querySelector('#auth-password') || authGateEl.querySelector('#auth-email');
        else focusEl = authGateEl.querySelector('#auth-email') || authGateEl.querySelector('#auth-password');
      }
      if(focusEl) setTimeout(() => { try { focusEl.focus(); } catch(e){} }, 50);
    }
  }

  function showAuthGate(mode, patch){
    stopResendCooldown();
    document.body.classList.add('auth-locked');
    authGateEl.hidden = false;
    const keep = {
      email: authUI.email || '', invite: authUI.invite || '', agree: !!authUI.agree,
      ticket: authUI.ticket || '', busy: false, banner: '', bannerKind: 'info', errors: {}
    };
    const next = Object.assign(keep, patch || {}, {mode});
    if(!patch || !('ticket' in patch)){
      if(mode === 'login' || mode === 'register' || mode === 'forgot') next.ticket = '';
    }
    if(mode !== 'setpw' && mode !== 'verify') next.agree = !!next.agree;
    authUI = next;
    renderAuthGate();
  }

  function hideAuthGate(){
    authGateEl.hidden = true;
    authGateEl.innerHTML = '';
    document.body.classList.remove('auth-locked');
  }

  function lockToAuth(msg){
    if(!cloudOn()) return;
    state = null;
    ui = null;
    appSync = null;
    authInfo = null;
    if(syncTimer){ clearTimeout(syncTimer); syncTimer = null; }
    if(updateTimer){ clearTimeout(updateTimer); updateTimer = null; }
    syncInFlight = false;
    const root = document.getElementById('overlay-root');
    if(root){ root.innerHTML = ''; }
    keyHandler = null;
    authUI = {mode:'login', email:'', invite:'', agree:false, ticket:'', busy:false, banner:'', bannerKind:'info', errors:{}};
    showAuthGate('login', {banner: msg || '', bannerKind: 'info'});
  }

  function authErrorText(r){
    const code = r && r.code;
    const map = {
      NETWORK:'网络连接失败，请检查网络后重试',
      RATE_LIMIT:'操作太频繁，请稍后再试',
      MAIL_FAILED:'验证邮件发送失败，请稍后重试',
      SERVER_ERROR:'服务器开小差了，请稍后再试',
      DB_ERROR:'服务器开小差了，请稍后再试',
      BAD_REQUEST:'请求参数有误，请再试一次'
    };
    if(r && r.error) return r.error;
    return map[code] || '操作失败，请稍后再试';
  }
  async function authCall(fn){
    try { return await fn(); }
    catch(e){ return {ok:false, code:'NETWORK', error:'网络连接失败，请检查网络后重试'}; }
  }

  function authValidateField(field, force){
    const m = authUI;
    if(field === 'email'){
      const v = authVal('auth-email').trim();
      if(!v) authSetErr('email', force ? '请输入邮箱' : '');
      else if(!authEmailRe.test(v)) authSetErr('email', '邮箱格式不正确');
      else authSetErr('email', '');
    } else if(field === 'password'){
      const pw = authVal('auth-password');
      if(m.mode === 'setpw' || m.mode === 'reset'){
        authUpdateRules(pw);
        if(!pw) authSetErr('password', force ? '请输入密码' : '');
        else {
          const e = pwError(pw);
          authSetErr('password', (force || pw.length >= 6) ? e : '');
        }
        const pw2 = authVal('auth-password2');
        if(pw2) authSetErr('password2', pw2 === pw ? '' : '两次输入的密码不一致');
      } else {
        authSetErr('password', (!pw && force) ? '请输入密码' : '');
      }
    } else if(field === 'password2'){
      const pw = authVal('auth-password'), pw2 = authVal('auth-password2');
      if(!pw2) authSetErr('password2', force ? '请再次输入密码' : '');
      else authSetErr('password2', pw2 === pw ? '' : '两次输入的密码不一致');
    } else if(field === 'code'){
      const c = authVal('auth-code').replace(/\D/g, '');
      if(!c) authSetErr('code', force ? '请输入 6 位验证码' : '');
      else authSetErr('code', c.length === 6 ? '' : (force ? '请输入 6 位数字验证码' : ''));
    } else if(field === 'invite'){
      if(authVal('auth-invite').trim()) authSetErr('invite', '');
    } else if(field === 'agree'){
      const el = authGateEl.querySelector('#auth-agree');
      if(el && el.checked) authSetErr('agree', '');
    }
  }

  function authValidateAll(){
    const m = authUI;
    let ok = true, first = '';
    const fail = f => { if(ok) first = f; ok = false; };
    if(m.mode === 'login' || m.mode === 'register' || m.mode === 'forgot'){
      const email = authVal('auth-email').trim();
      if(!email){ authSetErr('email', '请输入邮箱'); fail('email'); }
      else if(!authEmailRe.test(email)){ authSetErr('email', '邮箱格式不正确'); fail('email'); }
      else authSetErr('email', '');
    }
    if(m.mode === 'login'){
      const pw = authVal('auth-password');
      if(!pw){ authSetErr('password', '请输入密码'); fail('password'); } else authSetErr('password', '');
    }
    if(m.mode === 'register'){
      const el = authGateEl.querySelector('#auth-agree');
      authUI.agree = !!(el && el.checked);
      if(!authUI.agree){ authSetErr('agree', '请先阅读并同意《用户协议》和《隐私政策》'); fail('agree'); } else authSetErr('agree', '');
    }
    if(m.mode === 'verify' || m.mode === 'reset'){
      const c = authVal('auth-code').replace(/\D/g, '');
      if(c.length !== 6){ authSetErr('code', c.length === 0 ? '请输入 6 位验证码' : '请输入 6 位数字验证码'); fail('code'); } else authSetErr('code', '');
    }
    if(m.mode === 'setpw' || m.mode === 'reset'){
      const pw = authVal('auth-password'), pw2 = authVal('auth-password2');
      authUpdateRules(pw);
      let pe = '';
      if(!pw){ pe = '请输入密码'; fail('password'); }
      else { pe = pwError(pw); if(pe) fail('password'); }
      authSetErr('password', pe);
      let pe2 = '';
      if(!pw2){ pe2 = '请再次输入密码'; fail('password2'); }
      else if(pw2 !== pw){ pe2 = '两次输入的密码不一致'; fail('password2'); }
      authSetErr('password2', pe2);
    }
    if(first){
      const map = {email:'auth-email', password:'auth-password', password2:'auth-password2', code:'auth-code', agree:'auth-agree'};
      const el = authGateEl.querySelector('#' + map[first]);
      if(el) setTimeout(() => { try { el.focus(); } catch(e){} }, 20);
    }
    return ok;
  }

  // 重发验证码后的前端冷却，避免连点造成重复提交（服务端另有每邮箱 6 次/小时限制）
  let resendTimer = null;
  function stopResendCooldown(){
    if(resendTimer){ clearInterval(resendTimer); resendTimer = null; }
  }
  function startResendCooldown(btn, seconds){
    if(!btn) return;
    stopResendCooldown();
    const orig = btn.textContent;
    let left = seconds;
    btn.disabled = true;
    btn.textContent = orig + '（' + left + 's）';
    resendTimer = setInterval(() => {
      left--;
      if(left <= 0 || !document.body.contains(btn)){
        stopResendCooldown();
        if(document.body.contains(btn)){ btn.disabled = false; btn.textContent = orig; }
        return;
      }
      btn.textContent = orig + '（' + left + 's）';
    }, 1000);
  }

  async function authResend(btn){
    if(authUI.busy) return;
    const email = (authUI.email || '').trim();
    if(!email){ authBanner('请先填写邮箱', 'err'); return; }
    authSetBusy(true); authBanner('');
    const r = await authCall(() => api.authResend({email}));
    authSetBusy(false);
    if(r && r.ok){
      authBanner((r.message || '验证码已重新发送，请查收邮箱'), 'ok');
      startResendCooldown(btn, 60);
      return;
    }
    authBanner(authErrorText(r), 'err');
  }

  async function authResendReset(btn){
    if(authUI.busy) return;
    const email = (authUI.email || '').trim();
    if(!email){ authBanner('请返回重新获取重置验证码', 'err'); return; }
    authSetBusy(true); authBanner('');
    const r = await authCall(() => api.authForgot({email}));
    authSetBusy(false);
    if(r && r.ok){
      authBanner((r.message || '如果该邮箱已注册，重置验证码已发送，请查收邮箱'), 'ok');
      startResendCooldown(btn, 60);
      return;
    }
    authBanner(authErrorText(r), 'err');
  }

  async function authSubmit(){
    if(authUI.busy) return;
    authBanner('');
    if(!authValidateAll()) return;
    const mode = authUI.mode;
    if(mode === 'login'){
      const email = authVal('auth-email').trim(), password = authVal('auth-password');
      authUI.email = email;
      authSetBusy(true);
      const r = await authCall(() => api.authLogin({email, password}));
      authSetBusy(false);
      if(r && r.ok){ await enterApp(); return; }
      if(r && r.code === 'INVALID_CREDENTIALS'){ authSetErr('password', r.error || '邮箱或密码不正确'); return; }
      if(r && r.code === 'INVALID_EMAIL'){ authSetErr('email', r.error || '邮箱格式不正确'); return; }
      authBanner(authErrorText(r), 'err');
      return;
    }
    if(mode === 'register'){
      const email = authVal('auth-email').trim(), invite = authVal('auth-invite').trim();
      const agreeEl = authGateEl.querySelector('#auth-agree'), agree = !!(agreeEl && agreeEl.checked);
      authUI.email = email; authUI.invite = invite; authUI.agree = agree;
      authSetBusy(true);
      const r = await authCall(() => api.authRegister({email, agree, invite}));
      authSetBusy(false);
      if(r && r.ok){ showAuthGate('verify', {email, invite, agree, banner: (r.message || '验证码已发送，请查收邮箱'), bannerKind:'ok'}); return; }
      if(r && r.code === 'EMAIL_TAKEN'){ authSetErr('email', r.error || '该邮箱已注册，请直接登录或找回密码'); return; }
      if(r && r.code === 'INVALID_EMAIL'){ authSetErr('email', r.error || '邮箱格式不正确'); return; }
      if(r && r.code === 'AGREE_REQUIRED'){ authSetErr('agree', r.error || '请先阅读并同意《用户协议》和《隐私政策》'); return; }
      if(r && r.code === 'INVITE_REQUIRED'){ authSetErr('invite', r.error || '注册需要邀请码'); return; }
      authBanner(authErrorText(r), 'err');
      return;
    }
    if(mode === 'verify'){
      const code = authVal('auth-code').replace(/\D/g, '');
      authSetBusy(true);
      const r = await authCall(() => api.authVerifyCode({email: authUI.email, code}));
      authSetBusy(false);
      if(r && r.ok && r.ticket){ showAuthGate('setpw', {ticket: r.ticket, banner:'邮箱验证成功，请设置登录密码', bannerKind:'ok'}); return; }
      if(r && /^CODE_|^INVALID_CODE$/.test(r.code || '')){ authSetErr('code', r.error || '验证码不正确或已过期，请重新获取'); return; }
      authBanner(authErrorText(r), 'err');
      return;
    }
    if(mode === 'setpw'){
      const pw = authVal('auth-password');
      authSetBusy(true);
      const r = await authCall(() => api.authComplete({ticket: authUI.ticket, password: pw}));
      authSetBusy(false);
      if(r && r.ok){ await enterApp(); return; }
      if(r && r.code === 'WEAK_PASSWORD'){ authSetErr('password', r.error || '密码不符合要求'); return; }
      if(r && r.code === 'TICKET_INVALID'){
        const rs = await authCall(() => api.authResend({email: authUI.email}));
        showAuthGate('verify', {email: authUI.email, banner:'验证已过期，' + ((rs && rs.ok) ? '已重新发送验证码，请重新验证' : '请重新获取验证码'), bannerKind:'err'});
        return;
      }
      if(r && r.code === 'EMAIL_TAKEN'){ showAuthGate('login', {email: authUI.email, banner:'该邮箱已注册，请直接登录', bannerKind:'info'}); return; }
      authBanner(authErrorText(r), 'err');
      return;
    }
    if(mode === 'forgot'){
      const email = authVal('auth-email').trim();
      authUI.email = email;
      authSetBusy(true);
      const r = await authCall(() => api.authForgot({email}));
      authSetBusy(false);
      if(r && r.ok){ showAuthGate('reset', {email, banner: (r.message || '如果该邮箱已注册，重置验证码已发送，请查收邮箱'), bannerKind:'ok'}); return; }
      if(r && r.code === 'INVALID_EMAIL'){ authSetErr('email', r.error || '邮箱格式不正确'); return; }
      authBanner(authErrorText(r), 'err');
      return;
    }
    if(mode === 'reset'){
      const email = (authUI.email || '').trim(), code = authVal('auth-code').replace(/\D/g, ''), pw = authVal('auth-password');
      if(!email){ showAuthGate('forgot', {banner:'请先填写邮箱获取重置验证码', bannerKind:'info'}); return; }
      authSetBusy(true);
      const r = await authCall(() => api.authReset({email, code, newPassword: pw}));
      authSetBusy(false);
      if(r && r.ok){ showAuthGate('login', {email, banner:'密码已重置，请用新密码登录', bannerKind:'ok'}); return; }
      if(r && r.code === 'WEAK_PASSWORD'){ authSetErr('password', r.error || '密码不符合要求'); return; }
      if(r && /^CODE_|^INVALID_CODE$/.test(r.code || '')){ authSetErr('code', r.error || '验证码不正确或已过期，请重新获取'); return; }
      authBanner(authErrorText(r), 'err');
      return;
    }
  }

  authGateEl.addEventListener('click', e => {
    const ext = e.target.closest('[data-external]');
    if(ext){ api.openExternal({url: ext.dataset.external}); return; }
    const go = e.target.closest('[data-auth-go]');
    if(go){
      const em = authGateEl.querySelector('#auth-email');
      if(em) authUI.email = em.value.trim();
      const iv = authGateEl.querySelector('#auth-invite');
      if(iv) authUI.invite = iv.value.trim();
      const ag = authGateEl.querySelector('#auth-agree');
      if(ag) authUI.agree = !!ag.checked;
      const target = go.dataset.authGo;
      showAuthGate(target, {banner:'', email: authUI.email, invite: authUI.invite, agree: authUI.agree});
      return;
    }
    const act = e.target.closest('[data-auth-action]');
    if(act){
      if(act.dataset.authAction === 'resend') authResend(act);
      else if(act.dataset.authAction === 'resend-reset') authResendReset(act);
    }
  });
  authGateEl.addEventListener('submit', e => {
    if(e.target && e.target.id === 'auth-form'){ e.preventDefault(); authSubmit(); }
  });
  authGateEl.addEventListener('input', e => {
    const t = e.target;
    if(!t || !t.dataset) return;
    if(t.id === 'auth-code'){ t.value = t.value.replace(/\D/g, '').slice(0, 6); }
    const f = t.dataset.field;
    if(!f) return;
    if(f === 'email') authUI.email = t.value;
    if(f === 'invite') authUI.invite = t.value;
    authValidateField(f, false);
  });
  authGateEl.addEventListener('change', e => {
    const t = e.target;
    if(!t || !t.dataset) return;
    if(t.id === 'auth-agree'){
      authUI.agree = !!t.checked;
      authValidateField('agree', false);
    } else if(t.dataset.field === 'password' || t.dataset.field === 'password2'){
      authValidateField(t.dataset.field, true);
    } else if(t.dataset.field === 'code'){
      authValidateField('code', true);
    }
  });
  authGateEl.addEventListener('focusout', e => {
    const t = e.target;
    if(!t || !t.dataset || !t.dataset.field) return;
    if(t.dataset.field === 'agree') return;
    authValidateField(t.dataset.field, true);
  });

  /* ================= 在线版：云同步 ================= */
  function cloudOn(){ return !!(appInfo && appInfo.cloudEnabled === true); }

  function applyChrome(){
    const sf = document.querySelector('.sidebar-foot');
    if(sf) sf.innerHTML = cloudOn()
      ? '<b>本地优先 · 云端同步</b>登录后自动同步，离线也能记录。'
      : '<b>纯本地存储</b>数据只保存在这台电脑，云同步开发中。';
  }

  function syncStatusText(){
    const st = appSync || {};
    if(!st.lastSyncAt) return '尚未同步';
    const d = new Date(st.lastSyncAt);
    if(isNaN(d.getTime())) return '尚未同步';
    return '上次同步 ' + (d.getMonth() + 1) + '月' + d.getDate() + '日 ' + pad(d.getHours()) + ':' + pad(d.getMinutes());
  }

  function scheduleSync(){
    if(!cloudOn()) return;
    if(!state || !ui) return;
    if(syncTimer) clearTimeout(syncTimer);
    syncTimer = setTimeout(() => { syncTimer = null; backgroundSync(false); }, 1500);
  }

  async function refreshSyncState(){
    if(!cloudOn()) return;
    try { const s = await api.syncState(); if(s && s.ok) appSync = s; } catch(e){}
  }

  function applySyncedData(data){
    if(!data) return;
    state = data;
    if(!Array.isArray(state.anniversaries)) state.anniversaries = [];
    if(ui){
      if(ui.review && ui.review.itemId && !state.items.some(i => i.id === ui.review.itemId)) ui.review.itemId = null;
      render();
    }
  }

  function askChoiceDialog(opt){
    return new Promise(resolve => {
      const root = document.getElementById('overlay-root');
      let settled = false;
      const done = v => {
        if(settled) return;
        settled = true;
        root.innerHTML = '';
        keyHandler = null;
        resolve(v);
      };
      root.innerHTML =
        '<div class="overlay"><div class="modal" style="max-width:400px">' +
          '<div class="modal-head"><h3>' + esc(opt.title) + '</h3></div>' +
          '<p class="dialog-text">' + opt.text + '</p>' +
          '<div class="modal-foot"><button class="btn btn-soft" id="ch-cancel">' + esc(opt.cancelText || '取消') + '</button>' +
          '<button class="btn ' + (opt.dangerOk ? 'btn-danger' : 'btn-primary') + '" id="ch-ok">' + esc(opt.okText || '确定') + '</button></div>' +
        '</div></div>';
      const overlay = root.firstElementChild;
      overlay.addEventListener('mousedown', e => { if(e.target === overlay) done(false); });
      overlay.querySelector('#ch-cancel').addEventListener('click', () => done(false));
      overlay.querySelector('#ch-ok').addEventListener('click', () => done(true));
      keyHandler = e => { if(e.key === 'Escape') done(false); if(e.key === 'Enter'){ e.preventDefault(); done(true); } };
    });
  }

  async function resolveSyncConflict(remoteSummary){
    const sm = remoteSummary || {};
    const summary = sm.items != null ? '云端已有 ' + sm.items + ' 个事项、' + sm.logs + ' 条记录。' : '云端已有一份数据。';
    const useCloud = await askChoiceDialog({
      title: '云端已有数据',
      text: summary + '<br>要用云端覆盖本机吗？<br><span class="hint-line">选「使用云端」：本机旧数据会另存为 data.bak.json；选「保留本机」：用本机数据覆盖云端（云端历史仍可追溯）。</span>',
      okText: '使用云端', cancelText: '保留本机', dangerOk: false
    });
    let r = null;
    try { r = await api.syncResolve({mode: useCloud ? 'cloud' : 'local'}); }
    catch(e){ r = {ok:false, error:String(e && e.message || e)}; }
    if(r && r.ok){
      await refreshSyncState();
      if(useCloud && r.data){ applySyncedData(r.data); }
      else if(!useCloud){ toast('已用本机数据覆盖云端'); }
      return true;
    }
    infoDialog('同步失败：' + ((r && r.error) || '未知错误'));
    return false;
  }

  async function backgroundSync(manual){
    if(!cloudOn()){ if(manual) toast('云同步正在开发中，当前数据仅保存在本机'); return; }
    if(!state || !ui) return;
    if(syncInFlight){ if(manual) toast('正在同步中…'); return; }
    syncInFlight = true;
    let r = null;
    try { r = await api.syncNow(); }
    catch(e){ r = {ok:false, code:'NETWORK', error:String(e && e.message || e)}; }
    syncInFlight = false;
    if(!r || !r.ok){
      if(r && (r.code === 'RELOGIN' || r.code === 'NO_AUTH')){ lockToAuth('登录已过期，请重新登录'); return; }
      if(r && r.code === 'FIRST_SYNC_CONFLICT'){
        await resolveSyncConflict(r.remoteSummary);
        return;
      }
      if(manual) infoDialog('同步失败：' + ((r && r.error) || '网络异常'));
      return;
    }
    if(r.conflicts && r.conflicts.length){
      toast('已自动合并：' + r.conflicts[0] + (r.conflicts.length > 1 ? '（共 ' + r.conflicts.length + ' 处）' : ''));
    }
    if(r.changed && r.data){ applySyncedData(r.data); }
    await refreshSyncState();
    if(manual){
      if(r.changed) toast(r.merged ? '已与云端合并' : '已同步');
      else if(r.deferred) toast('正在同步，请稍候再试');
      else toast('已是最新');
    }
    if(ui && ui.page === 'settings') renderSettings();
  }

  async function logoutFlow(){
    confirmDialog({
      title: '退出登录？',
      text: '退出后回到登录页；本机缓存数据会保留，重新登录后可继续同步。',
      okText: '退出登录',
      danger: true,
      onOk: async () => {
        try { await api.authLogout(); } catch(e){}
        lockToAuth('');
      }
    });
  }

  function askDeleteAccountDialog(){
    return new Promise(resolve => {
      const root = document.getElementById('overlay-root');
      let settled = false;
      const done = v => { if(settled) return; settled = true; root.innerHTML = ''; keyHandler = null; resolve(v); };
      root.innerHTML =
        '<div class="overlay"><div class="modal" style="max-width:390px">' +
          '<div class="modal-head"><h3>注销账号</h3><button class="x-btn" id="da-x">×</button></div>' +
          '<p class="dialog-text">将永久删除云端数据、登录设备和账号，无法恢复；本机缓存保留但无法再同步。请输入登录密码确认。</p>' +
          '<div class="field" style="margin-bottom:0"><label>密码</label><input id="da-password" class="input" type="password" autocomplete="current-password" placeholder="输入登录密码"></div>' +
          '<div class="modal-foot"><button class="btn btn-soft" id="da-cancel">取消</button><button class="btn btn-danger" id="da-ok">确认注销</button></div>' +
        '</div></div>';
      const ov = root.firstElementChild;
      ov.querySelector('#da-x').addEventListener('click', () => done(null));
      ov.querySelector('#da-cancel').addEventListener('click', () => done(null));
      ov.addEventListener('mousedown', e => { if(e.target === ov) done(null); });
      ov.querySelector('#da-ok').addEventListener('click', () => {
        const v = ov.querySelector('#da-password').value;
        if(!v){ toast('请输入登录密码'); return; }
        done(v);
      });
      keyHandler = e => { if(e.key === 'Escape') done(null); };
      setTimeout(() => { const el = ov.querySelector('#da-password'); if(el) el.focus(); }, 50);
    });
  }

  async function deleteAccount(){
    const pw = await askDeleteAccountDialog();
    if(!pw) return;
    const r = await authCall(() => api.accountDelete({password: pw}));
    if(r && r.ok){ lockToAuth('账号已注销'); return; }
    infoDialog('注销失败：' + authErrorText(r));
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
  async function runInstallUpdate(){
    showBusyDialog('正在下载新版本…');
    let r = null;
    try { r = await api.installUpdate(); }
    catch(e){ r = {ok:false, error:String(e && e.message || e)}; }
    if(r && r.ok && r.dryRun){ closeBusyDialog(); infoDialog('更新包已下载并校验通过：' + (r.path || '')); return; }
    if(r && r.ok && r.restarting){ showBusyDialog('正在重启并安装新版本…'); return; }
    closeBusyDialog();
    infoDialog('更新失败：' + ((r && r.error) || '未知错误'));
  }
  function showUpdateDialog(info){
    const notes = (info.notes || '').trim();
    const size = info.size ? (Math.round(info.size / 1048576 * 10) / 10) + ' MB' : '';
    const {overlay, close} = openOverlay(
      '<div class="overlay"><div class="modal" style="max-width:410px">' +
        '<div class="modal-head"><h3>发现新版本 v' + esc(info.latest) + '</h3>' + (info.mandatory ? '' : '<button class="x-btn" data-close>×</button>') + '</div>' +
        '<p class="dialog-text">当前版本 v' + esc(appInfo ? appInfo.version : '') + (size ? ' · 新版本约 ' + size : '') + (info.mandatory ? ' · 此版本为必要更新' : '') + '</p>' +
        (notes ? '<div class="update-notes">' + esc(notes) + '</div>' : '') +
        '<div class="modal-foot">' + (info.mandatory ? '' : '<button class="btn btn-soft" data-close>稍后</button>') +
          '<button class="btn btn-primary" id="up-ok">下载并更新</button></div>' +
      '</div></div>');
    overlay.querySelector('#up-ok').addEventListener('click', () => { close(); runInstallUpdate(); });
    if(info.mandatory){ keyHandler = e => { e.preventDefault(); }; }
    else keyHandler = e => { if(e.key === 'Escape') close(); if(e.key === 'Enter'){ e.preventDefault(); close(); runInstallUpdate(); } };
  }
  async function checkUpdate(manual){
    if(!cloudOn()){
      if(manual) infoDialog('在线更新正在开发中。当前为纯离线本地版 v' + ((appInfo && appInfo.version) || '1.3.0') + '，后续版本开放自动更新。');
      return;
    }
    if(updateChecking) return;
    if(!manual && (!state || !ui)) return;
    updateChecking = true;
    let r = null;
    try { r = await api.checkUpdate(); }
    catch(e){ r = {ok:false, error:String(e && e.message || e)}; }
    updateChecking = false;
    if(!r || !r.ok){ if(manual) infoDialog('检查更新失败：' + ((r && r.error) || '网络异常')); return; }
    if(!r.hasUpdate){ if(manual) infoDialog('当前已是最新版本 v' + ((appInfo && appInfo.version) || r.current || '')); return; }
    // 自动检查不打断正在进行的操作：已退回登录门或有弹窗打开时，等下次再提示
    if(!manual && (!state || !ui || document.getElementById('overlay-root').children.length)) return;
    showUpdateDialog(r);
  }

  /* ================= boot ================= */
  let appLoopsStarted = false;
  async function enterApp(){
    hideAuthGate();
    let res = null;
    try { res = await api.load(); }
    catch(e){ res = {ok:false, error:String(e && e.message || e)}; }
    if(!res || !res.ok){
      mainEl.innerHTML = '<div class="page"><div class="empty-card">' + SPROUT + '<div>读取数据失败：' + esc((res && res.error) || '未知错误') + '</div>' +
        '<button class="btn btn-primary" id="boot-retry">重试</button></div></div>';
      const btn = mainEl.querySelector('#boot-retry');
      if(btn) btn.addEventListener('click', enterApp);
      return;
    }
    state = res.data;
    if(!Array.isArray(state.anniversaries)) state.anniversaries = [];
    purgeExpiredLocal();
    ui = freshUi();
    try { appInfo = await api.info(); } catch(e){ appInfo = null; }
    applyChrome();
    try { const pr = await api.getPrefs(); if(pr && pr.ok) appPrefs = pr; } catch(e){ appPrefs = null; }
    if(cloudOn()){
      try { const as = await api.getAuthState(); if(as && as.ok) authInfo = as; } catch(e){}
    } else {
      authInfo = null; appSync = null;
    }
    let syncNote = '';
    if(cloudOn()){
      try {
        const sr = await api.syncNow();
        if(sr && sr.ok){
          if(sr.changed && sr.data){ state = sr.data; if(!Array.isArray(state.anniversaries)) state.anniversaries = []; }
          if(sr.conflicts && sr.conflicts.length) syncNote = '已自动合并：' + sr.conflicts[0];
        } else if(sr && sr.code === 'FIRST_SYNC_CONFLICT'){
          await resolveSyncConflict(sr.remoteSummary);
        } else if(sr && (sr.code === 'RELOGIN' || sr.code === 'NO_AUTH')){
          lockToAuth('登录已过期，请重新登录');
          return;
        }
      } catch(e){}
      await refreshSyncState();
    }
    render();
    if(res.notice) setTimeout(() => infoDialog(res.notice), 80);
    if(syncNote) setTimeout(() => toast(syncNote), 220);
    if(!appLoopsStarted){
      appLoopsStarted = true;
      setInterval(refreshToday, 30000);
      if(cloudOn()){
        document.addEventListener('visibilitychange', () => { if(!document.hidden){ refreshToday(); backgroundSync(false); } });
        window.addEventListener('focus', () => { refreshToday(); backgroundSync(false); });
        setInterval(() => { if(state && ui && !document.hidden) backgroundSync(false); }, 15000);
      }
    }
    if(updateTimer){ clearTimeout(updateTimer); updateTimer = null; }
    if(cloudOn()){
      updateTimer = setTimeout(() => { updateTimer = null; if(state && ui && !document.hidden) checkUpdate(false); }, 5000);
    }
  }
  async function boot(){
    if(!authGateEl) return;
    try { appInfo = await api.info(); } catch(e){ appInfo = null; }
    applyChrome();
    if(!cloudOn()){
      await enterApp();
      return;
    }
    let st = null;
    try { st = await api.getAuthState(); } catch(e){ st = null; }
    if(st && st.ok && st.loggedIn){
      authInfo = st;
      await enterApp();
      return;
    }
    showAuthGate('login');
  }
  boot();
})();
