/* BoLog v1.4 提醒纯逻辑（不碰 DOM，可在 Node 里单测）
 * - 周期账单：先定义「每月几号 / 每年几月几号付费」，nextDate 为下次应付日；记录续费后顺延
 * - 事件提醒：日期 + HH:mm（默认 00:00）、提前天数、提醒期、状态文案、角标与气泡文案
 * - 每日时间点提醒：到点且当天未记录
 */
(function(root, factory){
  if(typeof module === 'object' && module.exports){ module.exports = factory(); }
  else { root.BoReminders = factory(); }
})(typeof self !== 'undefined' ? self : this, function(){
  'use strict';
  const pad = n => String(n).padStart(2, '0');
  function parseDate(s){
    const a = String(s || '').split('-').map(Number);
    return {y:a[0], m:a[1], d:a[2]};
  }
  function fmtDate(y, m, d){ return y + '-' + pad(m) + '-' + pad(d); }
  /** 解析 HH:mm（24 小时制）→ {h, mi}；非法返回 null */
  function parseTime(s){
    const m = /^(\d{2}):(\d{2})$/.exec(String(s || ''));
    if(!m) return null;
    const h = Number(m[1]), mi = Number(m[2]);
    if(h > 23 || mi > 59) return null;
    return {h, mi};
  }
  /** 规范化时间 HH:mm；非法/空返回 '' */
  function normTime(s){
    const t = parseTime(s);
    return t ? pad(t.h) + ':' + pad(t.mi) : '';
  }
  function fmtTime(s){ return normTime(s); }
  /** 目标日期 + 可选时间 → 本地时间戳（毫秒） */
  function toMs(dateStr, timeStr){
    const p = parseDate(dateStr);
    const t = parseTime(timeStr) || {h:0, mi:0};
    return new Date(p.y, p.m - 1, p.d, t.h, t.mi, 0).getTime();
  }
  /** 提前 N 天提醒的起点：目标日 - N 天的同一时刻；没填时间按当天 00:00:00 */
  function reminderStartMs(target, beforeDays, timeStr){
    const p = parseDate(target);
    const t = parseTime(timeStr) || {h:0, mi:0};
    const n = (typeof beforeDays === 'number' && isFinite(beforeDays)) ? Math.floor(beforeDays) : 0;
    return new Date(p.y, p.m - 1, p.d - n, t.h, t.mi, 0).getTime();
  }
  function dstr(s){
    const p = parseDate(s);
    return new Date(p.y, p.m - 1, p.d);
  }
  function addDays(s, n){
    const d = dstr(s);
    d.setDate(d.getDate() + n);
    return fmtDate(d.getFullYear(), d.getMonth() + 1, d.getDate());
  }
  function daysBetween(from, to){
    const a = parseDate(from), b = parseDate(to);
    const ua = Date.UTC(a.y, a.m - 1, a.d);
    const ub = Date.UTC(b.y, b.m - 1, b.d);
    return Math.round((ub - ua) / 86400000);
  }

  /* ---------- 周期账单：按「每月几号 / 每年几月几号」排期 ---------- */
  function cycleLabel(cycle){
    return cycle === 'monthly' ? '每月' : cycle === 'yearly' ? '每年' : '';
  }
  function daysInMonth(y, m){ return new Date(y, m, 0).getDate(); }
  /** 某年某月的第 day 号；该月没有这一号时夹到月末（如 2 月 31 号 → 2 月 28/29 号） */
  function dateInMonthClamped(y, m, day){
    const d = Math.min(Math.max(1, Math.floor(Number(day) || 1)), daysInMonth(y, m));
    return fmtDate(y, m, d);
  }
  function normMonth(m){ return Math.min(12, Math.max(1, Math.floor(Number(m) || 1))); }
  function normDay(d){ return Math.min(31, Math.max(1, Math.floor(Number(d) || 1))); }
  /** 从 from 起（含当天）第一个「每月 day 号」 */
  function nextMonthlyOnOrAfter(day, from){
    const p = parseDate(from);
    const dd = normDay(day);
    let cand = dateInMonthClamped(p.y, p.m, dd);
    if(cand < from){
      const total = p.y * 12 + (p.m - 1) + 1;
      const y = Math.floor(total / 12), m = total - y * 12 + 1;
      cand = dateInMonthClamped(y, m, dd);
    }
    return cand;
  }
  /** 从 from 起（含当天）第一个「每年 month 月 day 号」 */
  function nextYearlyOnOrAfter(month, day, from){
    const p = parseDate(from);
    const mm = normMonth(month), dd = normDay(day);
    let cand = dateInMonthClamped(p.y, mm, dd);
    if(cand < from) cand = dateInMonthClamped(p.y + 1, mm, dd);
    return cand;
  }
  /** 按账单定义（cycle + day [+ month]）算 from 当天或之后的下一个付费日 */
  function nextBillDate(bill, from){
    if(!bill) return from;
    if(bill.cycle === 'yearly') return nextYearlyOnOrAfter(bill.month, bill.day, from);
    return nextMonthlyOnOrAfter(bill.day, from);
  }
  /** 今天记录了这笔续费后，下次应付日顺延到哪一天（已提前付未来账期时，从那个账期往后顺延） */
  function nextBillDateAfterPay(bill, today){
    const base = (bill && bill.nextDate && bill.nextDate > today) ? bill.nextDate : today;
    return nextBillDate(bill, addDays(base, 1));
  }
  /** 某一期的上一期应付日（如 2027-02-02 的上一期为 2027-01-02；小月按月末夹取） */
  function prevBillDueDate(bill, dateStr){
    if(!bill) return '';
    const p = parseDate(dateStr);
    if(bill.cycle === 'yearly') return dateInMonthClamped(p.y - 1, normMonth(bill.month), bill.day);
    const total = p.y * 12 + (p.m - 1) - 1;
    const y = Math.floor(total / 12), m = total - y * 12 + 1;
    return dateInMonthClamped(y, m, bill.day);
  }
  /** 删除一条续费流水后，账单的下次付费日应回退到的日期（支付状态重置）；无需回退时返回 ''
   *  优先取流水上记录的应付日 recurringDue；旧流水没有该字段时按付款日期所在账期回推 */
  function billDueAfterLogRemoved(bill, log, nextDate){
    if(!bill || !log || !log.recurringId || log.recurringId !== bill.id) return '';
    let due = '';
    if(typeof log.recurringDue === 'string' && /^\d{4}-\d{2}-\d{2}$/.test(log.recurringDue)){
      due = log.recurringDue;
    } else if(log.date){
      const cand = nextBillDate(bill, log.date);
      due = cand === nextDate ? prevBillDueDate(bill, cand) : cand;
    }
    if(!due || !(due < nextDate)) return '';
    return due;
  }
  function billScheduleLabel(bill){
    if(!bill) return '';
    if(bill.cycle === 'yearly') return '每年 ' + normMonth(bill.month) + ' 月 ' + normDay(bill.day) + ' 号';
    return '每月 ' + normDay(bill.day) + ' 号';
  }
  function effectiveBeforeDays(value, fallback){
    return (typeof value === 'number' && isFinite(value) && value >= 0) ? Math.floor(value) : fallback;
  }
  function statusOf(target, today, timeStr){
    const diff = daysBetween(today, target);
    if(diff > 0) return {days:diff, text:'还有 ' + diff + ' 天', tone:'future'};
    if(diff === 0){
      const ft = normTime(timeStr);
      return {days:0, text: ft ? '今天 ' + ft : '今天到期', tone:'today'};
    }
    return {days:-diff, text:'已过 ' + (-diff) + ' 天', tone:'overdue'};
  }
  /** 是否进入提醒期：传 nowMs 时按「提前 N 天的同一时刻」精确比较；不传时保持按日期比较 */
  function isInReminderPeriod(target, beforeDays, today, timeStr, nowMs){
    if(typeof nowMs === 'number' && isFinite(nowMs)){
      return nowMs >= reminderStartMs(target, beforeDays, timeStr);
    }
    return daysBetween(today, target) <= beforeDays;
  }
  function timeToMinutes(hhmm){
    const m = /^(\d{2}):(\d{2})$/.exec(String(hhmm || ''));
    if(!m) return null;
    const h = Number(m[1]), mi = Number(m[2]);
    if(h > 23 || mi > 59) return null;
    return h * 60 + mi;
  }
  function nowMinutesOf(date){
    const d = date || new Date();
    return d.getHours() * 60 + d.getMinutes();
  }
  function isDailyDue(item, hasLogToday, nowMinutes){
    if(!item || (item.type !== 'check' && item.type !== 'number')) return false;
    if(item.deletedAt || !item.active) return false;
    const t = timeToMinutes(item.remindTime);
    if(t === null) return false;
    return !hasLogToday && nowMinutes >= t;
  }

  function activeEvents(state){
    return (state.reminders || []).filter(r => r && !r.done);
  }
  function activeBills(state){
    return (state.recurring || []).filter(r => r && r.enabled);
  }
  function dailyItems(state){
    return (state.items || []).filter(it => it && !it.deletedAt && it.active && (it.type === 'check' || it.type === 'number') && !!it.remindTime);
  }
  function hasLogOn(state, itemId, date){
    return (state.logs || []).some(l => l && l.itemId === itemId && l.date === date);
  }

  /** 提醒总开关：事项提醒（事件 + 每日）与周期账单提醒，默认都开；在「设置 → 提醒」里统一设置 */
  function itemRemindOn(prefs){ return !(prefs && prefs.itemRemind === false); }
  function billRemindOn(prefs){ return !(prefs && prefs.billRemind === false); }

  /** 今天页「近期提醒」与提醒角标共用的到期集合：只包含事项提醒（事件 + 每日）；
   *  周期账单不在提醒菜单里（它的提醒是账单自身的功能，另行弹窗 / 系统通知）。 */
  function collectNearby(state, prefs, today, nowMinutes, nowMs){
    if(!itemRemindOn(prefs)) return [];
    const eventDefault = prefs && typeof prefs.eventDays === 'number' ? prefs.eventDays : 1;
    const list = [];
    activeEvents(state).forEach(r => {
      const bd = effectiveBeforeDays(r.remindBeforeDays, eventDefault);
      if(isInReminderPeriod(r.date, bd, today, r.time, nowMs)){
        list.push({kind:'event', id:r.id, date:r.date, time:r.time || '', title:r.title, status:statusOf(r.date, today, r.time), note:r.note || '', beforeDays:bd});
      }
    });
    dailyItems(state).forEach(it => {
      if(isDailyDue(it, hasLogOn(state, it.id, today), nowMinutes)){
        list.push({kind:'daily', id:it.id, time:it.remindTime, title:it.name, itemType:it.type});
      }
    });
    list.sort((a, b) => {
      const ga = a.kind === 'daily' ? 1 : 0, gb = b.kind === 'daily' ? 1 : 0;
      if(ga !== gb) return ga - gb;
      if(ga === 0){
        if(a.date !== b.date) return a.date < b.date ? -1 : 1;
        const at = a.time || '00:00', bt = b.time || '00:00';
        if(at !== bt) return at < bt ? -1 : 1;
        return String(a.title).localeCompare(String(b.title), 'zh-CN');
      }
      if(a.time !== b.time) return a.time < b.time ? -1 : 1;
      return String(a.title).localeCompare(String(b.title), 'zh-CN');
    });
    return list;
  }

  function badgeCount(state, prefs, today, nowMinutes, nowMs){
    return collectNearby(state, prefs, today, nowMinutes, nowMs).length;
  }

  /** 带时间的提醒：在提醒期内的每天，都要等到当天的那个时刻才弹（没到点不提前弹） */
  function popupReadyOnDay(today, timeStr, nowMs){
    if(typeof nowMs !== 'number' || !isFinite(nowMs)) return true;
    const ft = normTime(timeStr);
    if(!ft) return true;
    return nowMs >= toMs(today, ft);
  }
  /** 需要弹提醒 / 推送的条目：在提醒期内且当天未弹过（lastNotifiedDate / remindLastDate != today）。
   *  受「事项提醒」「周期账单提醒」两个总开关控制：关掉哪一类，哪一类就不弹不推。 */
  function collectPopupDue(state, prefs, today, nowMinutes, nowMs){
    const billDefault = prefs && typeof prefs.billDays === 'number' ? prefs.billDays : 7;
    const eventDefault = prefs && typeof prefs.eventDays === 'number' ? prefs.eventDays : 1;
    const due = [];
    const itemOn = itemRemindOn(prefs), billOn = billRemindOn(prefs);
    if(itemOn){
      activeEvents(state).forEach(r => {
        const bd = effectiveBeforeDays(r.remindBeforeDays, eventDefault);
        if(isInReminderPeriod(r.date, bd, today, r.time, nowMs) && popupReadyOnDay(today, r.time, nowMs) && r.lastNotifiedDate !== today){
          due.push({kind:'event', id:r.id, time:r.time || '', title:r.title, status:statusOf(r.date, today, r.time)});
        }
      });
    }
    if(billOn){
      activeBills(state).forEach(r => {
        const bd = effectiveBeforeDays(r.remindBeforeDays, billDefault);
        if(isInReminderPeriod(r.nextDate, bd, today, '', nowMs) && r.lastNotifiedDate !== today){
          due.push({kind:'bill', id:r.id, title:r.name, status:statusOf(r.nextDate, today)});
        }
      });
    }
    if(itemOn){
      dailyItems(state).forEach(it => {
        if(isDailyDue(it, hasLogOn(state, it.id, today), nowMinutes) && it.remindLastDate !== today){
          due.push({kind:'daily', id:it.id, title:it.name, time:it.remindTime});
        }
      });
    }
    return due;
  }

  function dueLine(d){
    if(d.kind === 'daily') return d.title + ' · 每日 ' + d.time;
    return d.title + ' · ' + d.status.text;
  }
  function buildPopupBody(due){
    if(!due || !due.length) return '';
    const lines = ['今天有 ' + due.length + ' 项待办'];
    due.slice(0, 3).forEach(d => lines.push('· ' + dueLine(d)));
    if(due.length > 3) lines.push('……还有 ' + (due.length - 3) + ' 项');
    return lines.join('\n');
  }

  /** 周期账单折合每月（仅参考、不计入流水）：月 ×1 + 年 ÷12，四舍五入到整数元 */
  function monthlyEquivalent(recurring){
    let sum = 0;
    (recurring || []).forEach(r => {
      if(!r || !r.enabled) return;
      const amt = Number(r.amount);
      if(!isFinite(amt) || amt <= 0) return;
      if(r.cycle === 'monthly') sum += amt;
      else if(r.cycle === 'yearly') sum += amt / 12;
    });
    return Math.round(sum);
  }

  return {
    pad, parseDate, fmtDate, dstr, addDays, daysBetween,
    parseTime, normTime, fmtTime, toMs, reminderStartMs,
    cycleLabel, daysInMonth, dateInMonthClamped, nextMonthlyOnOrAfter, nextYearlyOnOrAfter,
    nextBillDate, nextBillDateAfterPay, prevBillDueDate, billDueAfterLogRemoved, billScheduleLabel,
    effectiveBeforeDays, statusOf, isInReminderPeriod, timeToMinutes, nowMinutesOf,
    isDailyDue, activeEvents, activeBills, dailyItems, hasLogOn,
    itemRemindOn, billRemindOn,
    collectNearby, badgeCount, collectPopupDue, dueLine, buildPopupBody,
    monthlyEquivalent
  };
});
